// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package signgo

import (
	"archive/tar"
	"archive/zip"
	"cmp"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type contextWriter struct {
	ctx context.Context
	dst io.Writer
}

func (w contextWriter) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	return w.dst.Write(p)
}

func eachZipEntry(r *zip.ReadCloser, f func(*zip.File) error) error {
	for _, file := range r.File {
		// Disallow absolute path, "..", etc.
		if !filepath.IsLocal(file.Name) || strings.Contains(file.Name, `\`) {
			return fmt.Errorf("zip contains non-local path: %s", file.Name)
		}
		if err := f(file); err != nil {
			return err
		}
	}
	return nil
}

func eachTarEntry(r *tar.Reader, f func(*tar.Header, io.Reader) error) error {
	for {
		header, err := r.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		// Disallow absolute path, "..", etc.
		if !filepath.IsLocal(header.Name) || strings.Contains(header.Name, `\`) {
			return fmt.Errorf("tar contains non-local path: %s", header.Name)
		}
		if err := f(header, r); err != nil {
			return err
		}
	}
}

func withFileOpen(path string, f func(*os.File) error) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	return cmp.Or(f(file), file.Close())
}

func withZipOpen(path string, f func(*zip.ReadCloser) error) error {
	r, err := zip.OpenReader(path)
	if err != nil {
		return err
	}
	return cmp.Or(f(r), r.Close())
}

func withTarGzOpen(path string, f func(*tar.Reader) error) error {
	return withFileOpen(path, func(file *os.File) error {
		gz, err := gzip.NewReader(file)
		if err != nil {
			return err
		}
		return cmp.Or(f(tar.NewReader(gz)), gz.Close())
	})
}

func withFileCreate(path string, f func(*os.File) error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return err
	}
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	return cmp.Or(f(file), file.Close())
}

func withZipCreate(path string, f func(*zip.Writer) error) error {
	return withFileCreate(path, func(file *os.File) error {
		w := zip.NewWriter(file)
		return cmp.Or(f(w), w.Close())
	})
}

func withTarGzCreate(path string, f func(*tar.Writer) error) error {
	return withFileCreate(path, func(file *os.File) error {
		gzw, err := gzip.NewWriterLevel(file, gzip.BestCompression)
		if err != nil {
			return err
		}
		tw := tar.NewWriter(gzw)
		return cmp.Or(f(tw), tw.Close(), gzw.Close())
	})
}

func copyFile(dst, src string) error {
	return withFileOpen(src, func(r *os.File) error {
		return withFileCreate(dst, func(w *os.File) error {
			_, err := io.Copy(w, r)
			return err
		})
	})
}

func copyFromFile(w io.Writer, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	_, err = io.Copy(w, f)
	return cmp.Or(err, f.Close())
}

func copyGlobFilesToDir(dir string, globs ...string) error {
	for _, glob := range globs {
		files, err := filepath.Glob(glob)
		if err != nil {
			return err
		}
		for _, f := range files {
			info, err := os.Stat(f)
			if err != nil {
				return err
			}
			if info.IsDir() {
				continue
			}
			if err := copyFile(filepath.Join(dir, filepath.Base(f)), f); err != nil {
				return err
			}
		}
	}
	return nil
}
