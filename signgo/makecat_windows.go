// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package signgo

import (
	"cmp"
	"debug/pe"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

// findMakeCat returns the absolute path to makecat.exe. It follows
// [Aspire's lookup order]: WindowsSdkDir, PATH, then the standard Windows Kits
// installation. Within each SDK root it selects the newest version containing
// MakeCat for the host architecture. If MakeCat is missing, the error matches
// [exec.ErrNotFound].
//
// [Aspire's lookup order]: https://github.com/microsoft/aspire/blob/047cb82d1545846d34faa4543ecbd80ef43595e3/eng/generate-catalog.ps1#L119-L146
func findMakeCat() (string, error) {
	if path, err := makeCatInSDK(os.Getenv("WindowsSdkDir")); path != "" || err != nil {
		return path, err
	}
	path, err := makeCatOnPath()
	if !errors.Is(err, exec.ErrNotFound) {
		return path, err
	}
	if dir := cmp.Or(os.Getenv("ProgramFiles(x86)"), os.Getenv("ProgramFiles")); dir != "" {
		if path, sdkErr := makeCatInSDK(filepath.Join(dir, "Windows Kits", "10")); path != "" || sdkErr != nil {
			return path, sdkErr
		}
	}
	return "", fmt.Errorf("install the Windows SDK or set WindowsSdkDir to its root: %w", err)
}

func makeCatInSDK(root string) (string, error) {
	if root == "" {
		return "", nil
	}
	arch, err := nativeSDKArch()
	if err != nil || arch == "" {
		return "", err
	}
	return newestSDKMakeCat(filepath.Join(root, "bin"), arch)
}

var isWow64Process2 = syscall.NewLazyDLL("kernel32.dll").NewProc("IsWow64Process2")

// nativeSDKArch returns the SDK directory name for the host, not the emulated process.
// An unrecognized machine has no matching SDK directory.
func nativeSDKArch() (string, error) {
	if err := isWow64Process2.Find(); errors.Is(err, syscall.ERROR_PROC_NOT_FOUND) {
		// Older Windows versions don't provide IsWow64Process2.
		arch := strings.ToLower(cmp.Or(os.Getenv("PROCESSOR_ARCHITEW6432"), runtime.GOARCH))
		return map[string]string{"amd64": "x64", "386": "x86", "arm64": "arm64"}[arch], nil
	} else if err != nil {
		return "", err
	}
	process, err := syscall.GetCurrentProcess()
	if err != nil {
		return "", os.NewSyscallError("GetCurrentProcess", err)
	}
	var processMachine, nativeMachine uint16
	ok, _, callErr := isWow64Process2.Call(uintptr(process), uintptr(unsafe.Pointer(&processMachine)), uintptr(unsafe.Pointer(&nativeMachine)))
	if ok == 0 {
		return "", os.NewSyscallError("IsWow64Process2", callErr)
	}
	return map[uint16]string{
		pe.IMAGE_FILE_MACHINE_AMD64: "x64",
		pe.IMAGE_FILE_MACHINE_I386:  "x86",
		pe.IMAGE_FILE_MACHINE_ARM64: "arm64",
	}[nativeMachine], nil
}
