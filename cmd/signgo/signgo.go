// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package main

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const description = `
Sign release archives using MicroBuild and the caller's signing policy.
Windows binaries are signed and macOS binaries are hardened and notarized before repacking.
Detached signatures, Authenticode catalogs, and SHA-256 files cover the final archive.
Real signing requires MakeCat. On Windows, search WindowsSdkDir, PATH, then the standard Windows Kits installation.
Test signing omits catalogs if MakeCat is missing.
`

//go:embed Sign.csproj
var signingProject []byte

type options struct {
	filesGlob, outputRoot, signType, policyFile string
	timeout                                     time.Duration
}

func (o *options) bindFlags(f *flag.FlagSet) {
	f.StringVar(&o.policyFile, "policy", "", "Required path to the signing policy JSON file. Real signing uses NuGet.config from the same directory if present.")
	f.StringVar(&o.filesGlob, "files", "", "Required glob of input archives to sign.")
	f.StringVar(&o.outputRoot, "o", "", "Required output root: finished files go in signed/ and diagnostics in diag/.")
	f.StringVar(&o.signType, "sign-type", "test", "Signing mode: test (simulate without MicroBuild) or real.")
	f.DurationVar(&o.timeout, "timeout", 0, "Timeout for signing operations; zero means no timeout.")
}

func main() {
	var opts options
	opts.bindFlags(flag.CommandLine)
	help := flag.Bool("h", false, "Print this help message.")

	flag.Usage = func() {
		fmt.Fprintln(flag.CommandLine.Output(), "Usage: signgo -policy <file> -files <glob> -o <artifact-root> [flags]")
		flag.PrintDefaults()
		fmt.Fprintf(flag.CommandLine.Output(), "%s\n", description)
	}

	flag.Parse()
	if *help {
		flag.Usage()
		return
	}

	if flag.NArg() != 0 {
		log.Fatalf("unexpected positional arguments: %q", flag.Args())
	}
	if err := run(context.Background(), opts); err != nil {
		log.Printf("error: %v", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, opts options) (err error) {
	if opts.policyFile == "" {
		return errors.New("-policy is required")
	}
	if opts.filesGlob == "" {
		return errors.New("-files is required")
	}
	if opts.outputRoot == "" {
		return errors.New("-o is required")
	}
	if opts.signType != "test" && opts.signType != "real" {
		return fmt.Errorf("unknown -sign-type %q: want test or real", opts.signType)
	}
	if opts.timeout < 0 {
		return errors.New("-timeout must not be negative")
	}
	if opts.timeout != 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, opts.timeout)
		defer cancel()
	}
	p, err := loadPolicy(opts.policyFile)
	if err != nil {
		return fmt.Errorf("loading signing policy: %w", err)
	}
	tempDir, err := newSigningTempDir(opts.outputRoot)
	if err != nil {
		return err
	}
	defer func() {
		diagDir := filepath.Join(opts.outputRoot, "diag")
		log.Printf("Consolidating diagnostic files in %q", diagDir)
		diagErr := consolidateDiagnosticFiles(diagDir, tempDir)
		err = errors.Join(err, diagErr, os.RemoveAll(tempDir))
	}()
	if opts.signType == "real" {
		if err := os.WriteFile(filepath.Join(tempDir, "Sign.csproj"), signingProject, 0o600); err != nil {
			return err
		}
	}

	archives, err := opts.findArchives(ctx, tempDir, p)
	if err != nil {
		return err
	}

	log.Println("Signing individual files extracted from archives")

	individualFilesToSign, err := flatMapSlice(archives, func(a *archive) ([]*fileToSign, error) {
		return a.prepareEntriesToSign(ctx)
	})
	if err != nil {
		return err
	}

	if err := opts.sign(ctx, tempDir, "1-Individual", individualFilesToSign); err != nil {
		return err
	}

	log.Println("Notarizing macOS individual files")

	individualFilesToNotarize, err := flatMapSlice(archives, func(a *archive) ([]*fileToSign, error) {
		return a.prepareIndividualNotarize(ctx)
	})
	if err != nil {
		return err
	}

	if err := opts.sign(ctx, tempDir, "2-Notarize-Individual", individualFilesToNotarize); err != nil {
		return err
	}

	for _, a := range archives {
		if err := a.repackSignedEntries(ctx); err != nil {
			return err
		}
	}

	log.Println("Creating signature files")

	lookupMakeCat := sync.OnceValues(findMakeCat)
	signatureFiles, err := flatMapSlice(archives, func(a *archive) ([]*fileToSign, error) {
		return a.prepareArchiveSignatures(ctx, opts.signType, lookupMakeCat)
	})
	if err != nil {
		return err
	}

	if err := opts.sign(ctx, tempDir, "4-Sigs", signatureFiles); err != nil {
		return err
	}

	log.Println("Copying finished files to destination")
	signedDir := filepath.Join(opts.outputRoot, "signed")
	log.Printf("Destination directory: %q", signedDir)

	for _, a := range archives {
		if err := a.copyToDestination(ctx, signedDir); err != nil {
			return err
		}
	}

	log.Println("Generating checksum files")

	for _, a := range archives {
		if err := writeChecksumFile(filepath.Join(signedDir, a.name)); err != nil {
			return err
		}
	}

	return nil
}

func newSigningTempDir(outputRoot string) (string, error) {
	if err := os.MkdirAll(outputRoot, 0o777); err != nil {
		return "", err
	}
	resolve := func(dir string) (string, error) {
		abs, err := filepath.Abs(dir)
		if err != nil {
			return "", err
		}
		return filepath.EvalSymlinks(abs)
	}
	out, err := resolve(outputRoot)
	if err != nil {
		return "", err
	}
	tmp, err := resolve(os.TempDir())
	if err != nil {
		return "", err
	}
	// Unsigned intermediates must not be staged for publishing, even if TMP is redirected.
	if rel, err := filepath.Rel(out, tmp); err == nil && filepath.IsLocal(rel) {
		return "", fmt.Errorf("system temporary directory %q must be outside output root %q", tmp, out)
	}
	return os.MkdirTemp(tmp, "go-infra-signgo-")
}

func (o *options) findArchives(ctx context.Context, tempDir string, p *policy) ([]*archive, error) {
	files, err := filepath.Glob(o.filesGlob)
	if err != nil {
		return nil, fmt.Errorf("failed to glob files: %v", err)
	}

	archives := make([]*archive, 0, len(files))

	// Check for duplicate filenames. At the end of signing, we will put all the results in the
	// same directory (even if the sources came from different directories), so catching this
	// early saves time.
	//
	// Use lowercase because we sign on a Windows machine with a case-insensitive filesystem.
	outputNames := make(map[string]string)

	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// Ignore checksum files: we always generate new ones.
		if strings.HasSuffix(f, ".sha256") {
			continue
		}

		name := filepath.Base(f)
		for _, suffix := range []string{"", ".sig", ".sha256", ".cat"} {
			key := strings.ToLower(name + suffix)
			if other, ok := outputNames[key]; ok {
				return nil, fmt.Errorf("archives %q and %q produce the same output %q", other, f, key)
			}
			outputNames[key] = f
		}

		a, err := newArchive(f, tempDir, p)
		if err != nil {
			return nil, fmt.Errorf("failed to process %q: %w", f, err)
		}
		archives = append(archives, a)
	}

	if len(archives) == 0 {
		return nil, fmt.Errorf("no archives found to sign matching glob %q", o.filesGlob)
	}

	return archives, nil
}

func (o *options) sign(ctx context.Context, tempDir, step string, files []*fileToSign) error {
	if len(files) == 0 {
		log.Printf("No files to sign for step %q", step)
		return nil
	}

	props, err := signingProps(files)
	if err != nil {
		return err
	}
	log.Printf("Signing with props file content:\n%s\n", props)
	if o.signType == "test" {
		log.Printf("Testing signing: skipping MicroBuild tooling.")
		for _, f := range files {
			if step == "4-Sigs" && strings.HasSuffix(f.fullPath, ".sig") {
				log.Printf("Replacing file with placeholder content to reduce size and simulate signature: %q", f.fullPath)
				// Get a checksum to make the file content unique. Otherwise,
				// publishing rejects the repeated file content.
				checksum, err := fileSHA256(f.fullPath)
				if err != nil {
					return fmt.Errorf("failed to read file %q: %v", f.fullPath, err)
				}
				if err := os.WriteFile(
					f.fullPath,
					fmt.Appendf(nil, "This is a placeholder test signature file. Original content checksum: %v\n", checksum),
					0o666,
				); err != nil {
					return fmt.Errorf("failed to write test signature file %q: %v", f.fullPath, err)
				}
			}
		}
		return nil
	}

	propsFilePath := filepath.Join(tempDir, "Sign"+step+".props")
	if err := os.WriteFile(propsFilePath, props, 0o666); err != nil {
		return err
	}

	cmd := exec.CommandContext(
		ctx,
		"dotnet", "build", filepath.Join(tempDir, "Sign.csproj"),
		"/p:SignFilesDir="+tempDir,
		"/p:FilesToSignPropsFile="+propsFilePath,
		"/t:AfterBuild",
		"/p:SignType="+o.signType,
		"/bl:"+filepath.Join(tempDir, "Sign"+step+".binlog"),
		"/v:n",
	)
	// Let the embedded project find an optional NuGet.config beside the policy.
	cmd.Dir = filepath.Dir(o.policyFile)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	log.Printf("Running: %v", cmd)
	return cmd.Run()
}

type fileToSign struct {
	fullPath     string
	authenticode string
	macAppName   string
}

// MSBuild interprets item lists and expressions after XML attribute decoding.
var msbuildEscape = strings.NewReplacer(
	"%", "%25", "$", "%24", "@", "%40", "'", "%27", ";", "%3B",
	"?", "%3F", "*", "%2A", "(", "%28", ")", "%29",
)

func signingProps(files []*fileToSign) ([]byte, error) {
	type item struct {
		Include      string `xml:"Include,attr"`
		Authenticode string `xml:"Authenticode,attr"`
		MacAppName   string `xml:"MacAppName,attr,omitempty"`
	}
	project := struct {
		XMLName xml.Name `xml:"Project"`
		Files   []item   `xml:"ItemGroup>FilesToSign"`
	}{}
	for _, f := range files {
		project.Files = append(project.Files, item{
			Include:      msbuildEscape.Replace(f.fullPath),
			Authenticode: msbuildEscape.Replace(f.authenticode),
			MacAppName:   msbuildEscape.Replace(f.macAppName),
		})
	}
	return xml.MarshalIndent(project, "", "  ")
}

func fileSHA256(path string) (string, error) {
	h := sha256.New()
	if err := copyFromFile(h, path); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func writeChecksumFile(path string) error {
	sum, err := fileSHA256(path)
	if err != nil {
		return err
	}
	// Use a basename so sha256sum -c works next to the downloaded archive.
	return os.WriteFile(path+".sha256", fmt.Appendf(nil, "%s  %s\n", sum, filepath.Base(path)), 0o666)
}

// flatMapSlice sequentially maps each element of es to a slice using f and flattens the resulting
// slices. If any call to f returns an error, the error is returned immediately.
func flatMapSlice[E, R any](es []E, f func(E) ([]R, error)) ([]R, error) {
	var results []R
	for _, e := range es {
		rs, err := f(e)
		if err != nil {
			return nil, err
		}
		results = append(results, rs...)
	}
	return results, nil
}
