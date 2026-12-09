// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/microsoft/go-infra/goldentest"
)

func TestGenerateRetryInstructions(t *testing.T) {
	tests := []struct {
		name string
		args retryTemplateArgs
	}{
		{"empty", retryTemplateArgs{}},
		{"empty-checkboxes", retryTemplateArgs{Checkboxes: true}},
		{"empty-preapproval", retryTemplateArgs{Preapproval: true}},

		{"go1", retryTemplateArgs{LastNonNilEnv: mustNewEnvArg("poll1MicrosoftGoPRNumber=42")}},
		{"go1-capitalized", retryTemplateArgs{LastNonNilEnv: mustNewEnvArg("POLL1MICROSOFTGOPRNUMBER=42")}},
		{"go2", retryTemplateArgs{LastNonNilEnv: mustNewEnvArg("poll2MicrosoftGoCommitHash=2004985")}},
		{"go3", retryTemplateArgs{LastNonNilEnv: mustNewEnvArg("poll3MicrosoftGoBuildID=2004985")}},
		{"go4", retryTemplateArgs{LastNonNilEnv: mustNewEnvArg("poll4MicrosoftGoImagesPRNumber=8")}},

		{"images1", retryTemplateArgs{LastNonNilEnv: mustNewEnvArg("poll1MicrosoftGoImagesCommitHash=42abcdef")}},
		{"images2", retryTemplateArgs{LastNonNilEnv: mustNewEnvArg("poll2MicrosoftGoImagesBuildID=1987093")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := generateContent(tt.args)
			if err != nil {
				t.Errorf("generateContent() error = %v", err)
				return
			}
			goldentest.Check(t, tt.name+".golden.md", got)
		})
	}
}

func TestRetryInstructionsResumePoint(t *testing.T) {
	const initialParameters = `{"poll2MicrosoftGoCommitHash":"POLL2MICROSOFTGOCOMMITHASH=abc123","poll4MicrosoftGoImagesPRNumber":"NIL"}`
	for _, tt := range []struct {
		name string
		env  []string
		want string
	}{
		{
			name: "setup failed before validation",
			want: "poll2MicrosoftGoCommitHash=abc123",
		},
		{
			name: "use recorded progress and skip mixed-case nil",
			env: []string{
				"POLL2MICROSOFTGOCOMMITHASH=abc123",
				"POLL3MICROSOFTGOBUILDID=2004985",
				"POLL4MICROSOFTGOIMAGESPRNUMBER=NiL",
			},
			want: "POLL3MICROSOFTGOBUILDID=2004985",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			arg, err := lastRetryArg(tt.env, initialParameters)
			if err != nil {
				t.Fatal(err)
			}
			content, err := generateContent(retryTemplateArgs{LastNonNilEnv: arg})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(content, "**"+tt.want+"**") {
				t.Errorf("retry instructions did not show %q:\n%s", tt.want, content)
			}
		})
	}
}

func TestValidateRetryParameters(t *testing.T) {
	tests := []struct {
		name       string
		parameters string
		wantOutput string
		wantError  string
	}{
		{
			name:       "labeled and plain values",
			parameters: `{"poll1MicrosoftGoPRNumber":"POLL1MICROSOFTGOPRNUMBER=42","poll2MicrosoftGoCommitHash":"abc123","poll3MicrosoftGoBuildID":"nil"}`,
			wantOutput: "##vso[task.setvariable variable=poll1MicrosoftGoPRNumber]42\n" +
				"##vso[task.setvariable variable=poll2MicrosoftGoCommitHash]abc123\n" +
				"##vso[task.setvariable variable=poll3MicrosoftGoBuildID]nil\n",
		},
		{
			name:       "wrong field with the same index",
			parameters: `{"poll2MicrosoftGoCommitHash":"POLL2MICROSOFTGOIMAGESBUILDID=1987093","poll4MicrosoftGoImagesPRNumber":"8"}`,
			wantError:  `retry value for "POLL2MICROSOFTGOIMAGESBUILDID" was pasted into "poll2MicrosoftGoCommitHash"`,
		},
		{
			name:       "label without a usable value",
			parameters: `{"poll2MicrosoftGoImagesBuildID":"POLL2MICROSOFTGOIMAGESBUILDID=nil"}`,
			wantError:  `retry field "poll2MicrosoftGoImagesBuildID" has no retry value after the label`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(retryParametersEnv, tt.parameters)
			output, err := captureCommandOutput(t, func() error {
				return handleValidateRetryParameters(func() error { return nil })
			})
			if tt.wantError == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || err.Error() != tt.wantError {
				t.Fatalf("error = %v, want %q", err, tt.wantError)
			}
			lines := strings.Split(output, "\n")
			want := strings.Split(tt.wantOutput, "\n")
			slices.Sort(lines)
			slices.Sort(want)
			if !slices.Equal(lines, want) {
				t.Errorf("output = %q, want %q", output, tt.wantOutput)
			}
		})
	}
}

func mustNewEnvArg(env string) *envArg {
	arg, err := newEnvArg(env)
	if err != nil {
		panic(err)
	}
	if arg == nil {
		panic("no envArg for " + env)
	}
	return arg
}
