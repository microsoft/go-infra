// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

// Package releaseinput provides the model for defining release UI inputs and utilities for setting
// up input bindings.
package releaseinput

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"github.com/microsoft/go-infra/releaseui/internal/webview"
)

// FieldOptions contains the display text for one bound input field.
type FieldOptions struct {
	// Label names the field. Required.
	Label string

	// Description explains the value expected from the operator.
	Description string

	// Placeholder is example text shown by an empty field.
	Placeholder string
}

// Set contains the inputs presented to the release runner and their Go field bindings.
type Set struct {
	bindings []inputBinding
	err      error
}

// Validate reports errors in the input declarations without parsing user input.
func (s *Set) Validate() error {
	return s.err
}

// PositiveIntVar binds target to a positive integer field.
func (s *Set) PositiveIntVar(target *int, options FieldOptions) {
	s.bind(target, "number", options, func(value string) error {
		number, err := strconv.ParseUint(value, 10, 64)
		if err != nil || number == 0 || uint64(int(number)) != number {
			return fmt.Errorf("input %q must be a positive integer", options.Label)
		}
		*target = int(number)
		return nil
	})
}

// StringVar binds target to a text field and trims surrounding whitespace.
func (s *Set) StringVar(target *string, options FieldOptions) {
	s.bind(target, "text", options, func(value string) error {
		*target = value
		return nil
	})
}

func (s *Set) bind(target any, fieldType string, options FieldOptions, set func(string) error) {
	if s.err != nil {
		return
	}
	if strings.TrimSpace(options.Label) == "" {
		s.err = fmt.Errorf("input %d has an empty label", len(s.bindings)+1)
		return
	}
	if reflect.ValueOf(target).IsNil() {
		s.err = fmt.Errorf("input %q has a nil target", options.Label)
		return
	}
	id := fmt.Sprintf("input%d", len(s.bindings)+1)
	s.bindings = append(s.bindings, inputBinding{
		target: target,
		definition: webview.Input{
			ID: id, Type: fieldType, Label: options.Label,
			Description: options.Description, Placeholder: options.Placeholder,
		},
		set: func(raw json.RawMessage) error {
			var value string
			if err := json.Unmarshal(raw, &value); err != nil {
				return fmt.Errorf("input %q must be a string", options.Label)
			}
			return set(strings.TrimSpace(value))
		},
	})
}

// Inputs returns the UI definitions for the bound fields.
func (s *Set) Inputs() []webview.Input {
	inputs := make([]webview.Input, len(s.bindings))
	for index, binding := range s.bindings {
		inputs[index] = binding.definition
	}
	return inputs
}

// FieldID returns the ID bound to target, or an empty string if target is not a registered pointer.
func (s *Set) FieldID(target any) string {
	if target == nil || reflect.TypeOf(target).Kind() != reflect.Pointer {
		return ""
	}
	for _, binding := range s.bindings {
		if binding.target == target {
			return binding.definition.ID
		}
	}
	return ""
}

// Parse binds one JSON object to the registered Go fields.
func (s *Set) Parse(data json.RawMessage) error {
	if s.err != nil {
		return s.err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	var encoded map[string]json.RawMessage
	if err := decoder.Decode(&encoded); err != nil {
		return fmt.Errorf("decode process inputs: %w", err)
	}
	if encoded == nil {
		return errors.New("process inputs must be a JSON object")
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("process inputs must contain exactly one JSON value")
	}
	for _, binding := range s.bindings {
		raw, ok := encoded[binding.definition.ID]
		if !ok {
			return fmt.Errorf("input %q is required", binding.definition.Label)
		}
		if err := binding.set(raw); err != nil {
			return err
		}
		delete(encoded, binding.definition.ID)
	}
	if len(encoded) > 0 {
		unknown := make([]string, 0, len(encoded))
		for id := range encoded {
			unknown = append(unknown, id)
		}
		sort.Strings(unknown)
		return fmt.Errorf("unknown process input %q", unknown[0])
	}
	return nil
}

type inputBinding struct {
	definition webview.Input
	target     any
	set        func(json.RawMessage) error
}
