// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

var goPolicyFixture = filepath.Join("testdata", "go-policy.json")

func testOptions(t *testing.T) options {
	t.Helper()
	var o options
	o.bindFlags(flag.NewFlagSet("signgo", flag.ContinueOnError))
	o.filesGlob = filepath.Join(t.TempDir(), "*")
	o.outputRoot = t.TempDir()
	return o
}

func setSystemTemp(t *testing.T, dir string) {
	t.Helper()
	for _, key := range []string{"TMPDIR", "TMP", "TEMP", "SystemTemp"} {
		t.Setenv(key, dir)
	}
}

func TestSigningWithoutMakeCat(t *testing.T) {
	isolateMakeCatSearch(t)
	temp := t.TempDir()
	setSystemTemp(t, temp)
	writeTestFile(t, filepath.Join(temp, "unrelated"), "keep")
	o := testOptions(t)
	o.policyFile = goPolicyFixture
	const name, contents = "go1.26.9-1.src.tar.gz", "unchanged archive"
	in := filepath.Join(filepath.Dir(o.filesGlob), name)
	writeTestFile(t, in, contents)
	writeTestFile(t, in+".sha256", "stale checksum")
	if err := run(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	dest := os.DirFS(filepath.Join(o.outputRoot, "signed"))
	names, err := fs.Glob(dest, "*")
	if err != nil || !slices.Equal(names, []string{name, name + ".sha256", name + ".sig"}) {
		t.Fatalf("release output: %v, %v", names, err)
	}
	sum := sha256.Sum256([]byte(contents))
	for file, want := range map[string]string{
		name:             contents,
		name + ".sig":    fmt.Sprintf("This is a placeholder test signature file. Original content checksum: %x\n", sum),
		name + ".sha256": fmt.Sprintf("%x  %s\n", sum, name),
	} {
		got, err := fs.ReadFile(dest, file)
		if err != nil || string(got) != want {
			t.Errorf("%s: got %q (%v), want %q", file, got, err, want)
		}
	}
	checkCleanup := func(outputRoot string) {
		t.Helper()
		if cdf := readWorkDiagnostic(t, outputRoot, "archive.cdf"); !bytes.Contains(cdf, []byte(name)) {
			t.Errorf("missing archive name in diagnostic CDF: %s", cdf)
		}
		entries, err := os.ReadDir(temp)
		if err != nil || len(entries) != 1 || entries[0].Name() != "unrelated" {
			t.Fatalf("unexpected system temp contents after signing: %v, %v", entries, err)
		}
	}
	checkCleanup(o.outputRoot)

	o.outputRoot = t.TempDir()
	o.signType = "real"
	if err := run(t.Context(), o); !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("real signing without MakeCat: %v", err)
	}
	checkCleanup(o.outputRoot)
}

func TestTempDirInsideOutputRoot(t *testing.T) {
	root := t.TempDir()
	setSystemTemp(t, root)
	if _, err := newSigningTempDir(root); err == nil || !strings.Contains(err.Error(), "outside output root") {
		t.Fatalf("expected overlapping output and temporary directories to be rejected: %v", err)
	}
}

func readWorkDiagnostic(t *testing.T, root, name string) []byte {
	t.Helper()
	var data []byte
	err := withTarGzOpen(filepath.Join(root, "diag", "sign-work-archives.nonproduction.tar.gz"), func(tr *tar.Reader) error {
		return eachTarEntry(tr, func(h *tar.Header, r io.Reader) error {
			if !strings.HasSuffix(h.Name, "/"+name) {
				return nil
			}
			if data != nil {
				return fmt.Errorf("duplicate diagnostic: %s", h.Name)
			}
			var err error
			data, err = io.ReadAll(r)
			return err
		})
	})
	if err != nil || data == nil {
		t.Fatalf("reading diagnostic %q: %v", name, err)
	}
	return data
}

func requireDotnetSDK(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("dotnet"); errors.Is(err, exec.ErrNotFound) {
		t.Skip("requires a .NET SDK, not MicroBuild")
	} else if err != nil {
		t.Fatal(err)
	}
	if sdks, err := exec.CommandContext(t.Context(), "dotnet", "--list-sdks").Output(); err != nil {
		t.Fatal(err)
	} else if len(strings.TrimSpace(string(sdks))) == 0 {
		t.Skip("no .NET SDK installed")
	}
	t.Setenv("DOTNET_CLI_TELEMETRY_OPTOUT", "1")
	t.Setenv("DOTNET_CLI_HOME", t.TempDir())
	t.Setenv("DOTNET_GENERATE_ASPNET_CERTIFICATE", "false")
	t.Setenv("MSBUILDDISABLENODEREUSE", "1")
	t.Setenv("NUGET_PACKAGES", t.TempDir())
}

func writeTestSigningFeed(t *testing.T, dir string) {
	t.Helper()
	writeTestFile(t, filepath.Join(dir, "NuGet.config"), `<configuration>
  <packageSources><clear /><add key="local" value="feed" /></packageSources>
</configuration>`)
	if err := withZipCreate(filepath.Join(dir, "feed", "Microsoft.VisualStudioEng.MicroBuild.Core.1.0.0.nupkg"), func(w *zip.Writer) error {
		return w.AddFS(os.DirFS(filepath.Join("testdata", "microbuild")))
	}); err != nil {
		t.Fatal(err)
	}
}

func TestEmbeddedProjectRestoreSources(t *testing.T) {
	requireDotnetSDK(t)
	dir := t.TempDir()
	project := filepath.Join(dir, "Sign.csproj")
	writeTestFile(t, project, string(signingProject))
	writeTestSigningFeed(t, dir)
	policyDir := filepath.Join(dir, "policy")
	if err := os.Mkdir(policyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	restore := func() ([]byte, error) {
		cmd := exec.CommandContext(t.Context(), "dotnet", "restore", project, "--force", "--packages", t.TempDir())
		cmd.Dir = policyDir
		return cmd.CombinedOutput()
	}
	if out, err := restore(); err != nil {
		t.Fatalf("restore using inherited feed: %v:\n%s", err, out)
	}
	writeTestFile(t, filepath.Join(policyDir, "NuGet.config"), `<configuration><packageSources><clear /></packageSources></configuration>`)
	if out, err := restore(); err == nil || !bytes.Contains(out, []byte("Microsoft.VisualStudioEng.MicroBuild.Core")) {
		t.Fatalf("expected the policy-side config to exclude the inherited feed, got %v:\n%s", err, out)
	}
}

func TestEmbeddedProjectRequiresSigningPlugin(t *testing.T) {
	requireDotnetSDK(t)
	dir := t.TempDir()
	project := filepath.Join(dir, "Sign.csproj")
	writeTestFile(t, project, string(signingProject))
	// Run the signing target without restoring any package that could supply a plugin.
	cmd := exec.CommandContext(t.Context(), "dotnet", "msbuild", project, "/t:AfterBuild", "/p:SignFilesDir="+dir)
	cmd.Dir = t.TempDir()
	if out, err := cmd.CombinedOutput(); err == nil || !bytes.Contains(out, []byte("MicroBuild signing plugin is not installed")) {
		t.Fatalf("expected a missing signing plugin error, got %v:\n%s", err, out)
	}
}

func TestEmbeddedProjectSigning(t *testing.T) {
	requireMakeCat(t)
	requireDotnetSDK(t)
	o := testOptions(t)
	o.signType = "real"
	policyDir := t.TempDir()
	o.policyFile = filepath.Join(policyDir, "widget.json")
	writeTestFile(t, o.policyFile, `{
		"windowsProfile":"WidgetWindows", "pgpProfile":"WidgetPGP",
		"macHardenProfile":"WidgetMacHarden", "macAppName":"Widget & Co",
		"archives":[
			{"match":"*-win.zip","kind":"windows-zip","entries":["*.dll"]},
			{"match":"*-mac.tgz","kind":"macos-tar-gz","entries":["widget/libexec/*"]}
		]
	}`)
	writeTestSigningFeed(t, policyDir)

	input := filepath.Dir(o.filesGlob)
	const win, mac = "widget-win.zip", "widget-mac.tgz"
	const dll = "plugins/nested/widget & helper;1.dll"
	if err := withZipCreate(filepath.Join(input, win), func(w *zip.Writer) error {
		return w.AddFS(fstest.MapFS{
			dll:              {Data: []byte("unsigned")},
			"bin/widget.exe": {Data: []byte("leave alone")},
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := withTarGzCreate(filepath.Join(input, mac), func(w *tar.Writer) error {
		if err := w.AddFS(fstest.MapFS{
			"widget/libexec/compiler": {Data: []byte("compiler"), Mode: 0o755},
			"widget/share/data":       {Data: []byte("leave alone")},
		}); err != nil {
			return err
		}
		return w.WriteHeader(&tar.Header{Name: "widget/current", Typeflag: tar.TypeSymlink, Linkname: "libexec/compiler"})
	}); err != nil {
		t.Fatal(err)
	}

	if err := run(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(o.outputRoot, "diag", "obj", "project.assets.json")); err != nil {
		t.Fatalf("missing restore diagnostics from the embedded project: %v", err)
	}
	if entries, err := fs.Glob(os.DirFS(policyDir), "*"); err != nil || !slices.Equal(entries, []string{"NuGet.config", "feed", "widget.json"}) {
		t.Fatalf("unexpected files in caller's policy directory: %v, %v", entries, err)
	}
	signedDir := filepath.Join(o.outputRoot, "signed")
	dest := os.DirFS(signedDir)
	for _, name := range []string{win, mac} {
		sig, err := fs.ReadFile(dest, name+".sig")
		if err != nil || strings.TrimSpace(string(sig)) != "WidgetPGP" {
			t.Errorf("%s signature: %q, %v", name, sig, err)
		}
		catalog, err := fs.ReadFile(dest, name+".cat")
		if err != nil || strings.TrimSpace(string(catalog)) != "WidgetWindows" {
			t.Errorf("%s catalog: %q, %v", name, catalog, err)
		}
		data, err := fs.ReadFile(dest, name)
		if err != nil {
			t.Fatal(err)
		}
		sum, err := fs.ReadFile(dest, name+".sha256")
		if err != nil || string(sum) != fmt.Sprintf("%x  %s\n", sha256.Sum256(data), name) {
			t.Errorf("%s checksum is not for the published archive: %q, %v", name, sum, err)
		}
	}
	if err := withZipOpen(filepath.Join(signedDir, win), func(r *zip.ReadCloser) error {
		for file, want := range map[string]string{dll: "WidgetWindows", "bin/widget.exe": "leave alone"} {
			data, err := fs.ReadFile(r, file)
			if err != nil || strings.TrimSpace(string(data)) != want {
				t.Errorf("%s: got %q (%v), want %q", file, data, err, want)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	data := readWorkDiagnostic(t, o.outputRoot, mac+".FilesToNotarize.zip")
	bundle, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if len(bundle.File) != 1 || bundle.File[0].Name != "compiler" {
		t.Error("notarization bundle must contain only the selected compiler")
	}
	for file, want := range map[string]string{"harden.log": "WidgetMacHarden", "notary.log": "Widget & Co"} {
		got, err := os.ReadFile(filepath.Join(o.outputRoot, "diag", file))
		if err != nil || strings.TrimSpace(string(got)) != want {
			t.Errorf("%s: got %q (%v), want %q", file, got, err, want)
		}
	}
	if err := withTarGzOpen(filepath.Join(signedDir, mac), func(r *tar.Reader) error {
		for {
			h, err := r.Next()
			if err != nil {
				return err
			}
			if h.Name == "widget/current" {
				if h.Typeflag != tar.TypeSymlink || h.Linkname != "libexec/compiler" {
					t.Errorf("symlink not preserved: %+v", h)
				}
				return nil
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
}

func TestMacHardenProfileRequirement(t *testing.T) {
	file := filepath.Join(t.TempDir(), "policy.json")
	const profiles = `{"windowsProfile":"W","pgpProfile":"P",`
	writeTestFile(t, file, profiles+`"macAppName":"App","archives":[{"match":"*.tgz","kind":"macos-tar-gz","entries":["bin/*"]}]}`)
	if _, err := loadPolicy(file); err == nil || !strings.Contains(err.Error(), "requires macHardenProfile") {
		t.Fatalf("macOS policy without a hardening profile: %v", err)
	}
	writeTestFile(t, file, profiles+`"archives":[{"match":"*.zip","kind":"windows-zip","entries":["*.exe"]},{"match":"*.tgz","kind":"archive"}]}`)
	if _, err := loadPolicy(file); err != nil {
		t.Fatalf("non-macOS policy without a hardening profile: %v", err)
	}
}

func TestRequiredPathFlags(t *testing.T) {
	policy, err := filepath.Abs(goPolicyFixture)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		missing string
		args    []string
	}{
		{"-policy", []string{"-files", "*.zip", "-o", "out"}},
		{"-files", []string{"-policy", policy, "-o", "out"}},
		{"-o", []string{"-policy", policy, "-files", "*.zip", "-sign-type", "real"}},
	} {
		t.Run(tc.missing, func(t *testing.T) {
			t.Chdir(t.TempDir())
			var o options
			flags := flag.NewFlagSet("signgo", flag.ContinueOnError)
			o.bindFlags(flags)
			if err := flags.Parse(tc.args); err != nil {
				t.Fatal(err)
			}
			want := tc.missing + " is required"
			if err := run(t.Context(), o); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("got %v, want %q", err, want)
			}
			if entries, err := os.ReadDir("."); err != nil || len(entries) != 0 {
				t.Fatalf("working directory should be empty; got %v, %v", entries, err)
			}
		})
	}
}

func TestRejectInvalidSigningInputs(t *testing.T) {
	o := testOptions(t)
	o.policyFile = goPolicyFixture
	o.signType = "production"
	if err := run(t.Context(), o); err == nil || !strings.Contains(err.Error(), "-sign-type") {
		t.Fatalf("invalid signing mode: %v", err)
	}
	o.signType = "test"
	writeTestFile(t, filepath.Join(filepath.Dir(o.filesGlob), "unexpected.zip"), "unknown archive")
	if err := run(t.Context(), o); err == nil || !strings.Contains(err.Error(), "no signing rule") {
		t.Fatalf("unexpected input in Go policy: %v", err)
	}
	o.policyFile = filepath.Join(t.TempDir(), "policy.json")
	for _, tc := range []struct{ rule, want string }{
		{`{"match":"*","kind":"archive","entires":["*.dll"]}`, "unknown field"},
		{`{"match":"*","kind":"windows-zip","entries":["bad*["]}`, "invalid glob"},
		{`{"match":"*","kind":"macos-tar-gz","entries":["bin/*"]}`, "requires macAppName"},
	} {
		writeTestFile(t, o.policyFile, `{"windowsProfile":"W","pgpProfile":"P","archives":[`+tc.rule+`]}`)
		if err := run(t.Context(), o); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("rule %s: got %v, want %q", tc.rule, err, tc.want)
		}
	}
}

func writeTestFile(t *testing.T, path, value string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(value), 0o666); err != nil {
		t.Fatal(err)
	}
}
