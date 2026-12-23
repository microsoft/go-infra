// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package signgo

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFindMakeCatWindowsSDK(t *testing.T) {
	bin := isolateMakeCatSearch(t)
	sdk := t.TempDir()
	t.Setenv("WindowsSdkDir", sdk)
	if isWow64Process2.Find() == nil {
		// Native host detection must not depend on the emulated process environment.
		t.Setenv("PROCESSOR_ARCHITEW6432", "not-a-machine")
	}
	arch, err := nativeSDKArch()
	if err != nil || arch == "" {
		t.Fatalf("native SDK architecture: %q, %v", arch, err)
	}
	wantTool := func(want string) {
		t.Helper()
		if got, err := findMakeCat(); err != nil || got != want {
			t.Fatalf("findMakeCat() = %q, %v; want %q", got, err, want)
		}
	}

	wantTool(writeTestMakeCat(t, filepath.Join(os.Getenv("ProgramFiles(x86)"), "Windows Kits", "10", "bin", "10.0.99.0", arch)))
	wantTool(writeTestMakeCat(t, bin))

	otherArch := "x64"
	if otherArch == arch {
		otherArch = "arm64"
	}
	writeTestMakeCat(t, filepath.Join(sdk, "bin", "10.0.9.0", arch))
	newest := writeTestMakeCat(t, filepath.Join(sdk, "bin", "10.0.10.0", arch))
	writeTestMakeCat(t, filepath.Join(sdk, "bin", "10.0.11.0", otherArch))
	writeTestMakeCat(t, filepath.Join(sdk, "bin", "10.0.preview", arch))
	wantTool(newest)
}
