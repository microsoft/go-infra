// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package signgo

import (
	"errors"
	"fmt"
	"path"
	"strings"
)

// Policy defines a project's MicroBuild signing profiles and archive rules.
// WindowsProfile and PGPProfile must be nonempty, even for [ArchiveOnly]
// rules. Use the profile names authorized for your project.
type Policy struct {
	// WindowsProfile signs catalogs for all archives and selected Windows binaries.
	WindowsProfile string
	// PGPProfile signs the final archives.
	PGPProfile string
	// MacHardenProfile and MacAppName are required only for [MacOSTarGz] rules.
	MacHardenProfile string
	MacAppName       string
	// Archives selects how to process each archive's contents. The first
	// matching rule wins. In [Real] mode every resulting archive gets both
	// a detached PGP signature and an Authenticode-signed catalog.
	Archives []ArchiveRule
}

// ArchiveRule selects archives and the files to sign inside them.
type ArchiveRule struct {
	// Match is a [path.Match] pattern for the archive's base name.
	Match string
	Kind  ArchiveKind
	// Entries are [path.Match] patterns for files in the archive. Patterns
	// without a slash match base names at any depth; others match full paths.
	// Use [path.Join] to build patterns. For [WindowsZIP] and [MacOSTarGz],
	// at least one regular file in each archive must match. Selected macOS
	// files must have unique base names (ignoring case) because they are
	// submitted together in a flat ZIP.
	Entries []string
}

// ArchiveKind determines how archive contents are processed before signing.
type ArchiveKind string

const (
	// WindowsZIP signs selected files in a ZIP archive.
	WindowsZIP ArchiveKind = "windows-zip"
	// MacOSTarGz hardens and notarizes selected binaries in a gzipped tar archive.
	MacOSTarGz ArchiveKind = "macos-tar-gz"
	// ArchiveOnly signs the archive without inspecting or repacking it.
	ArchiveOnly ArchiveKind = "archive"
)

func (p *Policy) validate() error {
	if p.PGPProfile == "" || len(p.Archives) == 0 {
		return errors.New("PGPProfile and at least one archive rule are required")
	}
	if p.WindowsProfile == "" {
		return errors.New("catalog signing requires WindowsProfile")
	}
	for _, r := range p.Archives {
		if r.Match == "" || strings.Contains(r.Match, "/") {
			return fmt.Errorf("archive match %q must be a filename pattern", r.Match)
		}
		for _, pattern := range append([]string{r.Match}, r.Entries...) {
			if _, err := path.Match(pattern, ""); err != nil || pattern == "" {
				return fmt.Errorf("invalid glob %q in archive rule %q", pattern, r.Match)
			}
		}
		switch r.Kind {
		case WindowsZIP, MacOSTarGz:
			if len(r.Entries) == 0 {
				return fmt.Errorf("%q requires entry patterns", r.Match)
			}
			if r.Kind == MacOSTarGz {
				if p.MacAppName == "" {
					return fmt.Errorf("%q requires MacAppName", r.Match)
				}
				if p.MacHardenProfile == "" {
					return fmt.Errorf("%q requires MacHardenProfile", r.Match)
				}
			}
		case ArchiveOnly:
			if len(r.Entries) != 0 {
				return fmt.Errorf("%q: archive-only rule cannot sign entries", r.Match)
			}
		default:
			return fmt.Errorf("%q: unknown archive kind %q", r.Match, r.Kind)
		}
	}
	return nil
}

func (p *Policy) ruleFor(name string) (ArchiveRule, error) {
	for _, r := range p.Archives {
		if ok, _ := path.Match(r.Match, name); ok { // Glob validated by Sign.
			return r, nil
		}
	}
	return ArchiveRule{}, fmt.Errorf("no signing rule for archive %q", name)
}

func (r ArchiveRule) signsEntry(name string) bool {
	for _, pattern := range r.Entries {
		target := name
		if !strings.Contains(pattern, "/") {
			target = path.Base(name)
		}
		if ok, _ := path.Match(pattern, target); ok {
			return true
		}
	}
	return false
}

func (r ArchiveRule) checkMatches(count int) error {
	if count == 0 {
		return fmt.Errorf("no regular files matched entry patterns %q", r.Entries)
	}
	return nil
}
