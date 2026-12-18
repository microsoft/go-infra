// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package signgo

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const makeCatName = "makecat.exe"

func makeCatOnPath() (string, error) {
	path, err := exec.LookPath(makeCatName)
	if err != nil {
		return "", err
	}
	return filepath.Abs(path)
}

// newestSDKMakeCat returns the first matching tool in descending SDK version order.
func newestSDKMakeCat(bin, arch string) (string, error) {
	entries, err := os.ReadDir(bin)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	type sdkDir struct {
		name    string
		version [4]uint64
	}
	var dirs []sdkDir
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if v, ok := sdkVersion(entry.Name()); ok {
			dirs = append(dirs, sdkDir{entry.Name(), v})
		}
	}
	slices.SortStableFunc(dirs, func(a, b sdkDir) int {
		return slices.Compare(b.version[:], a.version[:])
	})
	for _, dir := range dirs {
		candidate := filepath.Join(bin, dir.name, arch, makeCatName)
		info, err := os.Stat(candidate)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if info.Mode().IsRegular() {
			return filepath.Abs(candidate)
		}
	}
	return "", nil
}

func sdkVersion(name string) (v [4]uint64, ok bool) {
	parts := strings.Split(name, ".")
	if len(parts) < 2 || len(parts) > len(v) {
		return v, false
	}
	for i, part := range parts {
		n, err := strconv.ParseUint(part, 10, 32)
		if err != nil {
			return v, false
		}
		v[i] = n
	}
	return v, true
}
