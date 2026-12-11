// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package main

import (
	"archive/tar"
	"archive/zip"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func isolateMakeCatSearch(t *testing.T) string {
	t.Helper()
	t.Setenv("WindowsSdkDir", "")
	t.Setenv("ProgramFiles(x86)", t.TempDir())
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	return bin
}

func writeTestMakeCat(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, makeCatName)
	if err := os.WriteFile(path, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestFindMakeCat(t *testing.T) {
	bin := isolateMakeCatSearch(t)
	if runtime.GOOS != "windows" {
		sdk := t.TempDir()
		t.Setenv("WindowsSdkDir", sdk)
		writeTestMakeCat(t, filepath.Join(sdk, "bin", "10.0.10.0", "arm64"))
	}
	if _, err := findMakeCat(); !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("lookup with empty PATH: %v", err)
	}
	want := writeTestMakeCat(t, bin)
	if got, err := findMakeCat(); err != nil || got != want {
		t.Fatalf("findMakeCat() = %q, %v; want %q", got, err, want)
	}
}

func TestNewestSDKMakeCatSkipsBrokenOlderSDK(t *testing.T) {
	bin := t.TempDir()
	old := filepath.Join(bin, "10.0.100.0", "x64")
	if err := os.MkdirAll(old, 0o755); err != nil {
		t.Fatal(err)
	}
	// A symlink loop makes Stat fail even for an administrator.
	if err := os.Symlink(makeCatName, filepath.Join(old, makeCatName)); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("requires Windows symlink support: %v", err)
		}
		t.Fatal(err)
	}
	if _, err := newestSDKMakeCat(bin, "x64"); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected a lookup error from the only SDK, got %v", err)
	}
	want := writeTestMakeCat(t, filepath.Join(bin, "10.0.200.0", "x64"))
	if got, err := newestSDKMakeCat(bin, "x64"); err != nil || got != want {
		t.Fatalf("lookup with a working newer SDK = %q, %v; want %q", got, err, want)
	}
}

func TestArchiveCatalogToolErrors(t *testing.T) {
	p, err := loadPolicy(goPolicyFixture)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, signType string
		brokenTool     bool
		wantErr        bool
	}{
		{name: "missing during test signing", signType: "test"},
		{name: "missing during real signing", signType: "real", wantErr: true},
		{name: "installed but broken", signType: "test", brokenTool: true, wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bin := isolateMakeCatSearch(t)
			if tt.brokenTool {
				if err := os.WriteFile(filepath.Join(bin, "makecat.exe"), []byte("not an executable"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(t.TempDir(), "go.test.src.tar.gz")
			if err := os.WriteFile(path, []byte("archive"), 0o666); err != nil {
				t.Fatal(err)
			}
			a, err := newArchive(path, t.TempDir(), p)
			if err != nil {
				t.Fatal(err)
			}
			files, err := a.prepareArchiveSignatures(t.Context(), tt.signType, findMakeCat)
			if info, statErr := os.Stat(filepath.Join(a.workDir, "archive.cdf")); statErr != nil || info.Size() == 0 {
				t.Fatalf("expected a catalog definition even without a working MakeCat: %v", statErr)
			}
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected a MakeCat error")
				}
				if !tt.brokenTool && !errors.Is(err, exec.ErrNotFound) {
					t.Fatalf("expected a missing MakeCat error, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(files) != 1 || files[0].fullPath != a.sigPath() || a.catalogPath != "" {
				t.Fatalf("expected only the PGP signing request, got %v", files)
			}
		})
	}
}

func requireMakeCat(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "windows" {
		t.Skip("requires the Windows SDK")
	}
	if _, err := findMakeCat(); errors.Is(err, exec.ErrNotFound) {
		t.Skip(err)
	} else if err != nil {
		t.Fatal(err)
	}
}

func TestArchiveCatalog(t *testing.T) {
	requireMakeCat(t)
	p, err := loadPolicy(goPolicyFixture)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, signType string
	}{
		{"go.test.windows-arm64.zip", "real"},
		{"go.test.linux-amd64.tar.gz", "real"},
		{"go.test.darwin-arm64.tar.gz", "real"},
		{"go.test.src.tar.gz", "real"},
		{"go.testsign.windows-arm64.zip", "test"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			name := tt.name
			dest, temp := t.TempDir(), t.TempDir()
			o := options{signType: tt.signType}
			a, err := newArchive(filepath.Join(t.TempDir(), name), temp, p)
			if err != nil {
				t.Fatal(err)
			}
			prepareTestArchive(t, a)
			files, err := a.prepareArchiveSignatures(t.Context(), o.signType, findMakeCat)
			if err != nil || len(files) != 2 || files[0].fullPath != a.sigPath() {
				t.Fatalf("preparing archive signatures: %v, %v", files, err)
			}
			if f := files[1]; filepath.Base(f.fullPath) != name+".cat" || f.authenticode != "Microsoft400" {
				t.Fatalf("unexpected catalog signing request: %+v", f)
			}
			if tt.signType == "test" {
				if err := o.sign(t.Context(), temp, "4-Sigs", files); err != nil {
					t.Fatal(err)
				}
			}
			if err := a.copyToDestination(t.Context(), dest); err != nil {
				t.Fatal(err)
			}
			catalog := filepath.Join(dest, name+".cat")
			if a.repackedPath == "" {
				// For Linux and source the input is the final archive. Change a byte in
				// the input so it can serve as the negative control, like a pre-repack ZIP.
				data, err := os.ReadFile(a.path)
				if err != nil {
					t.Fatal(err)
				}
				data[0] ^= 1
				if err := os.WriteFile(a.path, data, 0o666); err != nil {
					t.Fatal(err)
				}
			}
			const check = `$ErrorActionPreference = 'Stop'
$published = Test-FileCatalog -Path $env:TEST_ARCHIVE -CatalogFilePath $env:TEST_CATALOG -Detailed
$other = Test-FileCatalog -Path $env:OTHER_ARCHIVE -CatalogFilePath $env:TEST_CATALOG -Detailed
"$($published.Status) $($published.HashAlgorithm) $($published.CatalogItems.Keys) $($other.Status)"`
			cmd := exec.CommandContext(t.Context(), "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", check)
			cmd.Dir = dest
			cmd.Env = append(cmd.Environ(), "PSModulePath=", "TEST_ARCHIVE="+name, "OTHER_ARCHIVE="+a.path, "TEST_CATALOG="+catalog)
			out, err := cmd.CombinedOutput()
			if err != nil || strings.TrimSpace(string(out)) != "Valid SHA256 "+name+" ValidationFailed" {
				t.Fatalf("checking the published archive against its catalog: %s (%v)", out, err)
			}
		})
	}
}

func prepareTestArchive(t *testing.T, a *archive) {
	t.Helper()
	writeZip := func(path, entry, contents string) error {
		return withZipCreate(path, func(zw *zip.Writer) error {
			w, err := zw.Create(entry)
			if err != nil {
				return err
			}
			_, err = io.WriteString(w, contents)
			return err
		})
	}
	const original = "original executable"
	windows := strings.HasSuffix(a.name, ".zip")
	mac := strings.Contains(a.name, ".darwin-")
	if windows {
		if err := writeZip(a.path, "go/bin/go.exe", original); err != nil {
			t.Fatal(err)
		}
	} else if err := withTarGzCreate(a.path, func(tw *tar.Writer) error {
		err := tw.WriteHeader(&tar.Header{Name: "go/bin/go", Mode: 0o755, Size: int64(len(original))})
		if err != nil {
			return err
		}
		_, err = io.WriteString(tw, original)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !windows && !mac {
		return
	}
	entries, err := a.prepareEntriesToSign(t.Context())
	if err != nil || len(entries) != 1 {
		t.Fatalf("preparing executable: %v, %v", entries, err)
	}
	const replacement = "replacement executable"
	if mac {
		if err := writeZip(entries[0].fullPath, "go", replacement); err != nil {
			t.Fatal(err)
		}
		if _, err := a.prepareIndividualNotarize(t.Context()); err != nil {
			t.Fatal(err)
		}
	} else if err := os.WriteFile(entries[0].fullPath, []byte(replacement), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := a.repackSignedEntries(t.Context()); err != nil {
		t.Fatal(err)
	}
}
