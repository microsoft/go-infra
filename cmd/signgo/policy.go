// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
)

type policy struct {
	WindowsProfile   string        `json:"windowsProfile"`
	PGPProfile       string        `json:"pgpProfile"`
	MacHardenProfile string        `json:"macHardenProfile"`
	MacAppName       string        `json:"macAppName"`
	Archives         []archiveRule `json:"archives"`
}

type archiveRule struct {
	Match   string   `json:"match"`
	Kind    string   `json:"kind"`
	Entries []string `json:"entries"`
}

const (
	windowsZip = "windows-zip"
	macOSTarGz = "macos-tar-gz"
	opaque     = "archive"
)

func loadPolicy(filename string) (*policy, error) {
	f, err := os.Open(filename)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var p policy
	d := json.NewDecoder(f)
	d.DisallowUnknownFields()
	if err := d.Decode(&p); err != nil {
		return nil, err
	}
	if err := d.Decode(new(json.RawMessage)); err != io.EOF {
		return nil, errors.New("unexpected data after signing policy")
	}
	if p.PGPProfile == "" || len(p.Archives) == 0 {
		return nil, errors.New("signing policy requires pgpProfile and at least one archive rule")
	}
	if p.WindowsProfile == "" {
		return nil, errors.New("catalog signing requires windowsProfile")
	}
	for _, r := range p.Archives {
		if r.Match == "" || strings.Contains(r.Match, "/") {
			return nil, fmt.Errorf("archive match %q must be a filename pattern", r.Match)
		}
		for _, pattern := range append([]string{r.Match}, r.Entries...) {
			if _, err := path.Match(pattern, ""); err != nil || pattern == "" {
				return nil, fmt.Errorf("invalid glob %q in archive rule %q", pattern, r.Match)
			}
		}
		switch r.Kind {
		case windowsZip, macOSTarGz:
			if len(r.Entries) == 0 {
				return nil, fmt.Errorf("%q requires entry patterns", r.Match)
			}
			if r.Kind == macOSTarGz {
				if p.MacAppName == "" {
					return nil, fmt.Errorf("%q requires macAppName", r.Match)
				}
				if p.MacHardenProfile == "" {
					return nil, fmt.Errorf("%q requires macHardenProfile", r.Match)
				}
			}
		case opaque:
			if len(r.Entries) != 0 {
				return nil, fmt.Errorf("%q: archive-only rule cannot sign entries", r.Match)
			}
		default:
			return nil, fmt.Errorf("%q: unknown archive kind %q", r.Match, r.Kind)
		}
	}
	return &p, nil
}

func (p *policy) ruleFor(name string) (archiveRule, error) {
	for _, r := range p.Archives {
		if ok, _ := path.Match(r.Match, name); ok { // Glob validated by loadPolicy.
			return r, nil
		}
	}
	return archiveRule{}, fmt.Errorf("no signing rule for archive %q", name)
}

func (r archiveRule) signsEntry(name string) bool {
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
