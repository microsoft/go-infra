// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

//go:build !windows

package signgo

// findMakeCat returns the absolute path to makecat.exe on PATH.
func findMakeCat() (string, error) {
	return makeCatOnPath()
}
