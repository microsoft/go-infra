// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package signgo

import (
	"archive/tar"
	"archive/zip"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type archive struct {
	path string
	name string

	policy *Policy
	rule   ArchiveRule

	// workDir is a work dir absolute path that is only used for processing this archive.
	workDir string

	// repackedPath is a repackaged archive with signed content. Assigned upon completion.
	// Windows and macOS archives get repacked.
	repackedPath string
	// catalogPath is populated when MakeCat generates a catalog for the archive.
	catalogPath string
}

const signingWorkingDirPrefix = "sign-work-"

func newArchive(p, tempDir string, policy *Policy) (*archive, error) {
	name := filepath.Base(p)
	rule, err := policy.ruleFor(name)
	if err != nil {
		return nil, err
	}
	workDir, err := os.MkdirTemp(tempDir, signingWorkingDirPrefix+name)
	if err != nil {
		return nil, fmt.Errorf("failed to create work directory: %v", err)
	}
	workDir, err = filepath.Abs(workDir)
	if err != nil {
		return nil, err
	}
	return &archive{path: p, name: name, workDir: workDir, policy: policy, rule: rule}, nil
}

// latestPath returns the path of the file that has the most signing steps applied to it. This
// allows for some generalization across platforms in later steps.
func (a *archive) latestPath() string {
	if a.repackedPath != "" {
		return a.repackedPath
	}
	return a.path
}

func (a *archive) sigPath() string {
	return filepath.Join(a.workDir, a.name+".sig")
}

func (a *archive) macHardenPackPath() string {
	return filepath.Join(a.workDir, a.name+".ToHardenBundle.zip")
}

func (a *archive) macIndividualNotarizePackPath() string {
	return filepath.Join(a.workDir, a.name+".FilesToNotarize.zip")
}

func (a *archive) extractedPath(name string) string {
	return filepath.Join(a.workDir, "extract", filepath.FromSlash(name))
}

// prepareEntriesToSign extracts files from the archive that need to be signed and returns a list
// of their extracted locations and details about how they should be signed.
func (a *archive) prepareEntriesToSign(ctx context.Context) ([]*fileToSign, error) {
	fail := func(err error) ([]*fileToSign, error) {
		return nil, fmt.Errorf("failed to extract file from %q: %w", a.path, err)
	}

	var results []*fileToSign

	switch a.rule.Kind {
	case WindowsZIP:
		log.Printf("Extracting files to sign from %q", a.path)
		zr, err := zip.OpenReader(a.path)
		if err != nil {
			return fail(err)
		}
		defer zr.Close()

		extracted := make(map[string]bool)
		if err := eachZipEntry(zr, func(f *zip.File) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if !f.Mode().IsRegular() || !a.rule.signsEntry(f.Name) {
				return nil
			}
			dst := a.extractedPath(f.Name)
			key := strings.ToLower(dst)
			if extracted[key] {
				return fmt.Errorf("duplicate extraction path for %q", f.Name)
			}
			extracted[key] = true
			if err := withFileCreate(dst, func(fWriter *os.File) error {
				fReader, err := f.Open()
				if err != nil {
					return err
				}
				_, err = io.Copy(contextWriter{ctx, fWriter}, fReader)
				return cmp.Or(err, fReader.Close())
			}); err != nil {
				return err
			}
			results = append(results, &fileToSign{fullPath: dst, authenticode: a.policy.WindowsProfile})
			return nil
		}); err != nil {
			return fail(err)
		}
		if err := a.rule.checkMatches(len(results)); err != nil {
			return fail(err)
		}
	case MacOSTarGz:
		// Store macOS files to sign in a zip. Zipping is needed for this platform specifically,
		// and the "Zip=true" feature mentioned in the doc only works when signing on a macOS
		// runtime, so we need to do it ourselves.
		// https://dev.azure.com/devdiv/DevDiv/_wiki/wikis/DevDiv.wiki/19841/Additional-Requirements-for-Signing-or-Notarizing-Mac-Files
		fts := &fileToSign{
			fullPath:     a.macHardenPackPath(),
			authenticode: a.policy.MacHardenProfile,
		}
		log.Printf("Creating macOS file hardening bundle at %q", fts.fullPath)
		if err := withZipCreate(fts.fullPath, func(zw *zip.Writer) error {
			return a.extractMacOSEntriesToZip(ctx, zw)
		}); err != nil {
			return fail(err)
		}
		results = append(results, fts)
	}

	return results, nil
}

func (a *archive) prepareIndividualNotarize(ctx context.Context) ([]*fileToSign, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if a.rule.Kind != MacOSTarGz {
		return nil, nil
	}

	// Simply send the hardened zip back to the signing service for notarization.
	// Copy it first so that we can still access the hardened, pre-notarized files for diagnosis.
	if err := copyFile(a.macIndividualNotarizePackPath(), a.macHardenPackPath()); err != nil {
		return nil, err
	}

	return []*fileToSign{
		{
			fullPath:     a.macIndividualNotarizePackPath(),
			authenticode: "8020", // Can't specify MacNotarize or MacAppName is not detected.
			macAppName:   a.policy.MacAppName,
		},
	}, nil
}

func (a *archive) extractMacOSEntriesToZip(ctx context.Context, zw *zip.Writer) error {
	// Open tar.gz macOS archive to put files into the zip.
	writtenNames := make(map[string]struct{})
	if err := withTarGzOpen(a.path, func(tr *tar.Reader) error {
		return eachTarEntry(tr, func(header *tar.Header, r io.Reader) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if header.Typeflag != tar.TypeReg || !a.rule.signsEntry(header.Name) {
				return nil
			}
			base := filepath.Base(header.Name)
			key := strings.ToLower(base)
			if _, ok := writtenNames[key]; ok {
				return fmt.Errorf("duplicate file name in macOS signing bundle: %q", base)
			}
			writtenNames[key] = struct{}{}

			w, err := zw.CreateHeader(&zip.FileHeader{Name: base})
			if err != nil {
				return err
			}
			_, err = io.Copy(contextWriter{ctx, w}, r)
			return err
		})
	}); err != nil {
		return err
	}
	return a.rule.checkMatches(len(writtenNames))
}

func (a *archive) repackSignedEntries(ctx context.Context) error {
	targetPath := filepath.Join(a.workDir, a.name+".WithSignedContent")
	switch a.rule.Kind {
	case WindowsZIP:
		log.Printf("Repacking signed content to %q", targetPath)
		if err := withZipOpen(a.path, func(zr *zip.ReadCloser) error {
			return withZipCreate(targetPath, func(zw *zip.Writer) error {
				return eachZipEntry(zr, func(f *zip.File) error {
					if err := ctx.Err(); err != nil {
						return err
					}
					return a.writeZipRepackEntry(f, zw)
				})
			})
		}); err != nil {
			return err
		}
		a.repackedPath = targetPath
	case MacOSTarGz:
		log.Printf("Repacking hardened content to %q", targetPath)
		// Open the original tar.gz for header info and to read unchanged files from.
		if err := withTarGzOpen(a.path, func(originalTR *tar.Reader) error {
			// Create the new tar.gz that we're assembling.
			return withTarGzCreate(targetPath, func(outTW *tar.Writer) error {
				// Open the zip payload we got back from the signing service.
				return withZipOpen(a.macIndividualNotarizePackPath(), func(zrc *zip.ReadCloser) error {
					// Iterate through the original tar.gz file to populate the target.
					return eachTarEntry(originalTR, func(hdr *tar.Header, originalR io.Reader) error {
						if err := ctx.Err(); err != nil {
							return err
						}
						return a.writeTarRepackEntry(hdr, originalR, &zrc.Reader, outTW)
					})
				})
			})
		}); err != nil {
			return err
		}
		a.repackedPath = targetPath
	}
	return nil
}

// writeZipRepackEntry looks at one entry in the original zip and creates a corresponding entry in
// the output zip. Reads signed entry content from the signed file on disk. If the file hasn't been
// signed, the content is read from the original zip.
func (a *archive) writeZipRepackEntry(original *zip.File, out *zip.Writer) error {
	header := original.FileHeader
	w, err := out.CreateHeader(&header)
	if err != nil {
		return err
	}
	if original.Mode().IsRegular() && a.rule.signsEntry(original.Name) {
		log.Printf("Replacing with signed version: %q", original.Name)
		return copyFromFile(w, a.extractedPath(original.Name))
	}
	r, err := original.Open()
	if err != nil {
		return err
	}
	_, err = io.Copy(w, r)
	return cmp.Or(err, r.Close())
}

// writeTarRepackEntry looks at one entry in the original tar.gz and creates a corresponding entry
// in the output tar.gz. Reads signed/hardened entry content from signedPack. Otherwise, the entry
// content is copied from the original.
func (a *archive) writeTarRepackEntry(hdr *tar.Header, original io.Reader, signedPack *zip.Reader, out *tar.Writer) error {
	// Always start with header info from the original tar.gz even if we're going to replace the
	// file content. This means we don't need to worry about lost metadata due to the zip
	// round-trip.
	newHeader := *hdr
	isFile := hdr.Typeflag == tar.TypeReg
	if isFile && a.rule.signsEntry(hdr.Name) {
		log.Printf("Replacing with signed version: %q", hdr.Name)
		replacementFile, err := signedPack.Open(filepath.Base(hdr.Name))
		if err != nil {
			return err
		}
		defer replacementFile.Close()
		// Get the file size to prepare to copy.
		stat, err := replacementFile.Stat()
		if err != nil {
			return err
		}
		newHeader.Size = stat.Size()
		original = replacementFile
	}
	if err := out.WriteHeader(&newHeader); err != nil {
		return fmt.Errorf(
			"failed to write header for %q: %v",
			newHeader.Name, err)
	}
	if isFile {
		_, err := io.Copy(out, original)
		if err != nil {
			return fmt.Errorf("failed to write %q: %v", newHeader.Name, err)
		}
	}
	// Call Flush to make sure our write was correct. We don't technically need to call Flush here
	// because the next WriteHeader will confirm that we e.g. wrote the correct number of bytes.
	// However, calling Flush ourselves lets us emit an error that mentions the bad filename
	// (rather than the next, unrelated filename).
	if err := out.Flush(); err != nil {
		return fmt.Errorf("failed to flush %q: %v", newHeader.Name, err)
	}
	return nil
}

func (a *archive) prepareArchiveSignatures(ctx context.Context, mode Mode, lookupMakeCat func() (string, error)) ([]*fileToSign, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Copy the archive file to have .sig suffix, e.g. "tar.gz" to "tar.gz.sig". The signing
	// process sends the "tar.gz.sig" file to get a signature, then replaces the "tar.gz.sig"
	// file's content in-place with the result. We need to preemptively make a renamed copy of the
	// file so we end up with both the original file and sig on the machine.
	log.Printf("Copying file for signature generation: %q -> %q", a.latestPath(), a.sigPath())
	if err := copyFile(a.sigPath(), a.latestPath()); err != nil {
		return nil, err
	}
	files := []*fileToSign{
		{
			fullPath:     a.sigPath(),
			authenticode: a.policy.PGPProfile,
		},
	}
	catalogPath, err := a.createWindowsCatalog(ctx, lookupMakeCat)
	if err != nil {
		if mode == Test && errors.Is(err, exec.ErrNotFound) {
			log.Printf("Skipping catalog for %q: Windows SDK MakeCat not found; see %s/archive.cdf in the diagnostics archive", a.name, filepath.Base(a.workDir))
			return files, nil
		}
		return nil, err
	}
	a.catalogPath = catalogPath
	return append(files, &fileToSign{
		fullPath:     catalogPath,
		authenticode: a.policy.WindowsProfile,
	}), nil
}

func (a *archive) createWindowsCatalog(ctx context.Context, lookupMakeCat func() (string, error)) (string, error) {
	// Until MicroBuild signs it, the .sig input is a copy of the final archive in workDir.
	// Use a hash tag for SignTool and a FilePath attribute for Test-FileCatalog.
	cdf := fmt.Sprintf(`[CatalogHeader]
Name=%[1]s.cat
CatalogVersion=2
HashAlgorithms=SHA256

[CatalogFiles]
<HASH>archive=%[2]s
<HASH>archiveATTR1=0x10010001:FilePath:%[1]s
`, a.name, filepath.Base(a.sigPath()))
	if err := os.WriteFile(filepath.Join(a.workDir, "archive.cdf"), []byte(cdf), 0o666); err != nil {
		return "", err
	}
	tool, err := lookupMakeCat()
	if err != nil {
		return "", fmt.Errorf("locating Windows SDK MakeCat for %q: %w", a.name, err)
	}
	log.Printf("Creating catalog for %q with %q", a.name, tool)
	cmd := exec.CommandContext(ctx, tool, "-r", "archive.cdf")
	cmd.Dir = a.workDir
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("creating catalog for %q with Windows SDK MakeCat: %w\n%s", a.name, err, out)
	}
	return filepath.Join(a.workDir, a.name+".cat"), nil
}

func (a *archive) copyToDestination(ctx context.Context, dest string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	output := filepath.Join(dest, a.name)
	if info, err := os.Stat(output); err == nil {
		source, err := os.Stat(a.path)
		if err != nil {
			return err
		}
		if os.SameFile(info, source) {
			return fmt.Errorf("output %q would overwrite the input archive", output)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	log.Printf("Copying finished files to destination: %q", a.latestPath())
	if err := copyFile(output, a.latestPath()); err != nil {
		return err
	}
	if err := copyFile(filepath.Join(dest, a.name+".sig"), a.sigPath()); err != nil {
		return err
	}
	if a.catalogPath != "" {
		return copyFile(filepath.Join(dest, a.name+".cat"), a.catalogPath)
	}
	return nil
}

func consolidateDiagnosticFiles(diagDir, tempDir string) error {
	// Do as much as possible, accumulating errors to report to the user.
	var err error
	// Signing process logs.
	err = errors.Join(err, copyGlobFilesToDir(
		diagDir,
		filepath.Join(tempDir, "*.log"),
		filepath.Join(tempDir, "*.binlog"),
		filepath.Join(tempDir, "*.props"),
	))
	// .NET diag data, for package versions etc.
	err = errors.Join(err, copyGlobFilesToDir(
		filepath.Join(diagDir, "obj"),
		filepath.Join(tempDir, "obj", "*"),
	))

	// Signing working dirs. These contain the files actually sent to sign. Make
	// it clear that they're not production-ready files through the filename.
	err = errors.Join(err, withTarGzCreate(
		filepath.Join(diagDir, "sign-work-archives.nonproduction.tar.gz"),
		func(tw *tar.Writer) error {
			return fs.WalkDir(os.DirFS(tempDir), ".", func(name string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				// At the top level, only walk into working dirs.
				if name != "." && !strings.Contains(name, "/") {
					if d.IsDir() && !strings.HasPrefix(name, signingWorkingDirPrefix) {
						return fs.SkipDir
					}
					return nil
				}
				if !d.Type().IsRegular() {
					return nil
				}
				df, err := d.Info()
				if err != nil {
					return err
				}
				err = tw.WriteHeader(&tar.Header{
					Name: name,
					Size: df.Size(),
					Mode: 0o644,
				})
				if err != nil {
					return err
				}
				return copyFromFile(tw, filepath.Join(tempDir, filepath.FromSlash(name)))
			})
		},
	))
	return err
}
