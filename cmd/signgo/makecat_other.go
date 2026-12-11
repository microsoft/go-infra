// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

//go:build !windows

package main

// findMakeCat returns the absolute path to makecat.exe on PATH.
func findMakeCat() (string, error) {
	return makeCatOnPath()
}
