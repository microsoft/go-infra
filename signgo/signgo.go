// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

// Package signgo signs release archives and their contents with MicroBuild Signing.
package signgo

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/xml"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

//go:embed Sign.csproj
var signingProject []byte

// Mode selects how to sign the archives.
type Mode string

const (
	// Test simulates signing without MicroBuild and writes placeholder signatures.
	Test Mode = "test"
	// Real invokes MicroBuild and requires the Windows SDK's MakeCat tool.
	Real Mode = "real"
)

// Options configures one signing run.
type Options struct {
	// FilesGlob is a required [filepath.Glob] pattern for the input archives.
	// Sign skips .sha256 files and computes checksums from the output archives.
	FilesGlob string
	// OutputRoot is a required directory for signed/ and diag/ outputs.
	OutputRoot string
	// Policy specifies the required signing profiles and archive rules.
	Policy Policy
	// Mode defaults to [Test].
	Mode Mode
	// NuGetConfigDir is the working directory for dotnet, which uses NuGet.config
	// there if present. If empty, dotnet runs in the caller's working directory.
	NuGetConfigDir string
}

// Sign signs selected entries, repacks the archives, and writes the final archives,
// detached signatures, catalogs, and checksums to signed/ under opts.OutputRoot.
// Test signing omits catalogs if MakeCat is unavailable. Sign collects diagnostics
// in diag/ even if signing fails. It does not clear previous outputs.
func Sign(ctx context.Context, opts Options) (err error) {
	if opts.FilesGlob == "" {
		return errors.New("FilesGlob is required")
	}
	if opts.OutputRoot == "" {
		return errors.New("OutputRoot is required")
	}
	if opts.Mode == "" {
		opts.Mode = Test
	}
	if opts.Mode != Test && opts.Mode != Real {
		return fmt.Errorf("unknown signing mode %q: want test or real", opts.Mode)
	}
	if err := opts.Policy.validate(); err != nil {
		return fmt.Errorf("invalid signing policy: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	tempDir, err := newSigningTempDir(opts.OutputRoot)
	if err != nil {
		return err
	}
	defer func() {
		diagDir := filepath.Join(opts.OutputRoot, "diag")
		log.Printf("Consolidating diagnostic files in %q", diagDir)
		diagErr := consolidateDiagnosticFiles(diagDir, tempDir)
		err = errors.Join(err, diagErr, os.RemoveAll(tempDir))
		// A canceled external tool can report an exit status instead of ctx.Err().
		if ctxErr := ctx.Err(); ctxErr != nil && !errors.Is(err, ctxErr) {
			err = errors.Join(err, ctxErr)
		}
	}()
	if opts.Mode == Real {
		if err := os.WriteFile(filepath.Join(tempDir, "Sign.csproj"), signingProject, 0o600); err != nil {
			return err
		}
	}

	archives, err := opts.findArchives(ctx, tempDir)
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
		return a.prepareArchiveSignatures(ctx, opts.Mode, lookupMakeCat)
	})
	if err != nil {
		return err
	}

	if err := opts.sign(ctx, tempDir, "4-Sigs", signatureFiles); err != nil {
		return err
	}

	log.Println("Copying finished files to destination")
	signedDir := filepath.Join(opts.OutputRoot, "signed")
	log.Printf("Destination directory: %q", signedDir)

	for _, a := range archives {
		if err := a.copyToDestination(ctx, signedDir); err != nil {
			return err
		}
	}

	log.Println("Generating checksum files")

	for _, a := range archives {
		if err := writeChecksumFile(ctx, filepath.Join(signedDir, a.name)); err != nil {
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

func (o *Options) findArchives(ctx context.Context, tempDir string) ([]*archive, error) {
	files, err := filepath.Glob(o.FilesGlob)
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

		a, err := newArchive(f, tempDir, &o.Policy)
		if err != nil {
			return nil, fmt.Errorf("failed to process %q: %w", f, err)
		}
		archives = append(archives, a)
	}

	if len(archives) == 0 {
		return nil, fmt.Errorf("no archives found to sign matching glob %q", o.FilesGlob)
	}

	return archives, nil
}

func (o *Options) sign(ctx context.Context, tempDir, step string, files []*fileToSign) error {
	if len(files) == 0 {
		log.Printf("No files to sign for step %q", step)
		return nil
	}

	props, err := signingProps(files)
	if err != nil {
		return err
	}
	log.Printf("Signing with props file content:\n%s\n", props)
	if o.Mode == Test {
		log.Printf("Testing signing: skipping MicroBuild tooling.")
		for _, f := range files {
			if step == "4-Sigs" && strings.HasSuffix(f.fullPath, ".sig") {
				log.Printf("Replacing file with placeholder content to reduce size and simulate signature: %q", f.fullPath)
				// Get a checksum to make the file content unique. Otherwise,
				// publishing rejects the repeated file content.
				checksum, err := fileSHA256(ctx, f.fullPath)
				if err != nil {
					return fmt.Errorf("failed to read file %q: %w", f.fullPath, err)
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
		"/p:SignType="+string(o.Mode),
		"/bl:"+filepath.Join(tempDir, "Sign"+step+".binlog"),
		"/v:n",
	)
	cmd.Dir = o.NuGetConfigDir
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

func fileSHA256(ctx context.Context, path string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	h := sha256.New()
	if err := copyFromFile(contextWriter{ctx, h}, path); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func writeChecksumFile(ctx context.Context, path string) error {
	sum, err := fileSHA256(ctx, path)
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
