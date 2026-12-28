// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/microsoft/go-infra/azdo"
	"github.com/microsoft/go-infra/subcmd"
)

const retryParametersEnv = "RELEASE_RETRY_PARAMETERS"

func init() {
	subcommands = append(subcommands, subcmd.Option{
		Name:    "validate-retry-parameters",
		Summary: "Check retry field labels and set the Azure DevOps polling variables.",
		Description: `
Sets 'poll*' Azure DevOps variables from the JSON in RELEASE_RETRY_PARAMETERS,
using the JSON keys as variable names.

Values without '=' pass through unchanged.

If the JSON value contains '=', the part before the first '=' must match the
JSON key, ignoring case. The command uses the part after the first '=' as the
variable value. That part must not be empty or equal to 'nil' (ignoring case).

If any entry fails these checks, the command returns an error without setting
any variables.
`,
		Handle: handleValidateRetryParameters,
	})
}

func handleValidateRetryParameters(p subcmd.ParseFunc) error {
	if err := p(); err != nil {
		return err
	}

	parameters, err := parseRetryParameters(os.Getenv(retryParametersEnv))
	if err != nil {
		return err
	}
	for name, value := range parameters {
		azdo.LogCmdSetVariable(name, value)
	}
	return nil
}

func parseRetryParameters(jsonParameters string) (map[string]string, error) {
	var parameters map[string]string
	if err := json.Unmarshal([]byte(jsonParameters), &parameters); err != nil {
		return nil, fmt.Errorf("decode retry parameters: %w", err)
	}

	for name, input := range parameters {
		label, value, labeled := strings.Cut(input, "=")
		if !labeled {
			continue
		}
		if !strings.EqualFold(label, name) {
			return nil, fmt.Errorf("retry value for %q was pasted into %q", label, name)
		}
		if value == "" || strings.EqualFold(value, "nil") {
			return nil, fmt.Errorf("retry field %q has no retry value after the label", name)
		}
		parameters[name] = value
	}
	return parameters, nil
}
