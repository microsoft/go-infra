// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package main

import (
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/microsoft/go-infra/azdo"
	"github.com/microsoft/go-infra/subcmd"
)

func init() {
	subcommands = append(subcommands, subcmd.Option{
		Name:    "add-retry-instructions",
		Summary: "Create a Markdown doc with retry instructions and add it to the AzDO build.",
		Description: `

This command creates a temporary Markdown file and attaches it to the current Azure DevOps run
with the 'task.uploadsummary' logging command. It scans the agent environment for polling
variables and uses the highest-numbered one with a value other than 'nil' as the retry point.

If no polling variables are present, the command reads RELEASE_RETRY_PARAMETERS instead. The
release job passes the original retry fields and values there as JSON, so the retry point is
available even if an earlier step fails before the job sets the polling variables. For a copied
value such as 'poll3MicrosoftGoBuildID=123', the command checks that the name before '=' matches
the field it was pasted into and uses the value after '='.

The temp markdown file is not cleaned up, to allow AzDO time to process the logging command.
`,
		Handle: handleAddRetryInstructions,
	})
}

type retryTemplateArgs struct {
	Checkboxes    bool
	Preapproval   bool
	LastNonNilEnv *envArg
}

//go:embed templates/retry.template.md
var retryTemplate string

func handleAddRetryInstructions(p subcmd.ParseFunc) error {
	var args retryTemplateArgs
	flag.BoolVar(&args.Checkboxes, "checkboxes", false, "Alert the dev to release checkboxes that may also need tweaking.")
	flag.BoolVar(&args.Preapproval, "preapproval", false, "Alert the dev to a 'pre-approval' checkbox they should check.")

	if err := p(); err != nil {
		return err
	}

	last, retryErr := lastRetryArg(os.Environ(), os.Getenv(retryParametersEnv))
	args.LastNonNilEnv = last

	content, err := generateContent(args)
	if retryErr != nil {
		log.Printf("Invalid retry parameters: %v\n", retryErr)
		content = fmt.Sprintf(
			"Invalid retry parameters:\n\n%s\n\n"+
				"Choose **Run new** in the intended pipeline and put retry values in the fields named by their labels. Reset incorrectly populated fields to `nil` before running again.\n",
			template.HTMLEscapeString(retryErr.Error()))
	} else if err != nil {
		log.Printf("Failed to evaluate template to produce instructions: %v\n", err)
		content = fmt.Sprintf(
			"Instruction text generation failed!\n\n"+
				"Args: %#v\n\n"+
				"Error: %v\n\n"+
				"[The instructions template.](https://github.com/microsoft/go-infra/tree/main/cmd/releasego/templates)\n",
			args,
			err)
	}

	fmt.Printf("Saving generated markdown text to file:\n===\n%v===\n", content)

	temp, err := os.CreateTemp(os.TempDir(), "retry-instructions-*.md")
	if err != nil {
		return err
	}
	defer temp.Close()

	if _, err := io.WriteString(temp, content); err != nil {
		return err
	}

	tempPath, err := filepath.Abs(temp.Name())
	if err != nil {
		return err
	}
	azdo.LogCmdUploadSummary(tempPath)

	return nil
}

// lastRetryArg selects the highest-numbered polling variable whose value is not "nil".
// If the environment has no polling variables, it validates the original retry fields
// from RELEASE_RETRY_PARAMETERS and selects the retry point from those instead.
func lastRetryArg(env []string, initialParameters string) (*envArg, error) {
	last, hasPollingVars, err := lastPollArg(env)
	if err != nil {
		return nil, err
	}
	if hasPollingVars || initialParameters == "" {
		return last, nil
	}

	parameters, err := parseRetryParameters(initialParameters)
	if err != nil {
		return nil, err
	}
	initial := make([]string, 0, len(parameters))
	for name, value := range parameters {
		initial = append(initial, name+"="+value)
	}
	last, _, err = lastPollArg(initial)
	return last, err
}

func lastPollArg(env []string) (*envArg, bool, error) {
	var last *envArg
	hasPollingVars := false
	for _, entry := range env {
		a, err := newEnvArg(entry)
		if err != nil {
			return nil, false, err
		}
		if a == nil {
			continue
		}
		hasPollingVars = true
		if strings.EqualFold(a.Value, "nil") {
			continue
		}
		if last == nil || last.Index < a.Index {
			last = a
		}
	}
	return last, hasPollingVars, nil
}

// Match env vars like "poll1buildId=123" with the number and value in groups. If there are
// multiple "=", treat the leftmost one as the separator. Ignore case.
var reg = regexp.MustCompile(`(?i)^poll(\d+)([^=]+)=(.*)$`)

type envArg struct {
	Value        string
	Name         string
	Index        int
	LabeledValue string
}

func newEnvArg(envVar string) (*envArg, error) {
	matches := reg.FindStringSubmatch(envVar)
	if len(matches) > 0 {
		fmt.Printf("Found polling env var %q. Matches: %#v\n", envVar, matches)
		num, err := strconv.Atoi(matches[1])
		if err != nil {
			return nil, fmt.Errorf("match 1 is not an int: %w", err)
		}
		return &envArg{
			Value:        matches[3],
			Name:         matches[2],
			Index:        num,
			LabeledValue: envVar,
		}, nil
	}
	return nil, nil
}

func generateContent(args retryTemplateArgs) (string, error) {
	// The AzDO Markdown renderer being used in this particular context (the Extensions page)
	// displays numbered lists as a bulleted list, and doesn't indent the code block after the first
	// step. Create our own numbering text instead.
	n := 0
	funcs := template.FuncMap{
		"nextListEntry": func() string {
			n++
			return strconv.Itoa(n) + " - "
		},
		// AzDO capitalizes env vars, which makes them less readable, but the template has to
		// compare against them to determine which instructions to show. Let the template use the
		// readable mixed-case string by providing a case-insensitive "ieq" comparison func that
		// behaves like "eq".
		"ieq": func(args ...string) (bool, error) {
			if len(args) < 2 {
				return false, errors.New("missing argument for comparison")
			}
			left := args[0]
			for _, right := range args[1:] {
				if strings.EqualFold(left, right) {
					return true, nil
				}
			}
			return false, nil
		},
	}

	t, err := template.New("retry.template.md").Funcs(funcs).Parse(retryTemplate)
	if err != nil {
		return "", err
	}

	var b strings.Builder
	if err := t.Execute(&b, args); err != nil {
		return "", err
	}

	return b.String(), nil
}
