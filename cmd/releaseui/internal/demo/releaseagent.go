// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package demo

import (
	"context"
	"errors"
	"fmt"
	"go/version"
	"strings"
	"time"
	"unicode"

	"github.com/microsoft/go-infra/goversion"
	"github.com/microsoft/go-infra/releaseui/contract"
	"github.com/microsoft/go-infra/releaseui/coordinator"
	"github.com/microsoft/go-infra/releaseui/releaseinput"
	"github.com/microsoft/go-infra/releaseui/snapshot"
)

const releaseAgentDemoName = "Demo: Go release workflow"

type releaseAgentProcess struct{}

func (releaseAgentProcess) Definition() contract.ProcessDefinition {
	return contract.ProcessDefinition{
		Identity: contract.Identity{
			Name:        releaseAgentDemoName,
			Description: "Simulate releasing one or more Go versions using a hypothetical release-agent workflow with many interdependent steps.",
		},
		ID: "demo-fake-go-process",
	}
}

func (releaseAgentProcess) Preflight(ctx context.Context) (warning error, blocking error) {
	return nil, ctx.Err()
}

func (releaseAgentProcess) InputForm(s *releaseinput.Set) any {
	var versions string
	s.StringVar(&versions, releaseinput.FieldOptions{
		Label: "Go versions", Description: "Separate multiple versions with commas.", Placeholder: "1.21.3-5, 1.20.10-1",
	})
	return &versions
}

func (releaseAgentProcess) Prepare(_ context.Context, form any) (*contract.StateSnapshot, error) {
	text := form.(*string)
	var input releaseAgentInput
	if strings.TrimSpace(*text) != "" {
		for value := range strings.SplitSeq(*text, ",") {
			input.Versions = append(input.Versions, strings.TrimSpace(value))
		}
	}
	if err := input.validate(); err != nil {
		return nil, releaseinput.NewInvalidInputError(text, err.Error())
	}
	return releaseAgentRun{input: input}.TakeSnapshot()
}

func (p releaseAgentProcess) Validate(saved *contract.StateSnapshot) error {
	_, err := p.Load(saved)
	return err
}

func (releaseAgentProcess) Load(saved *contract.StateSnapshot) (contract.Run, error) {
	input, _, err := snapshot.Decode[releaseAgentInput, struct{}](saved)
	if err != nil {
		return nil, err
	}
	if err := input.validate(); err != nil {
		return nil, err
	}
	return releaseAgentRun{input: input}, nil
}

type releaseAgentInput struct {
	Versions []string `json:"versions"`
}

func (input releaseAgentInput) validate() error {
	if len(input.Versions) == 0 {
		return errors.New("enter at least one Go version")
	}
	seen := make(map[string]struct{})
	for i, value := range input.Versions {
		if value == "" {
			return fmt.Errorf("go version %d is empty", i+1)
		}
		base, _, _ := strings.Cut(value, "-")
		// goversion normalizes Microsoft revisions and notes, but does not validate the Go version.
		// Validate the part before "-" using go/version specifically.
		if !version.IsValid("go"+base) || strings.HasSuffix(value, "-") || strings.ContainsFunc(value, unicode.IsSpace) {
			return fmt.Errorf("%q is not a Go version like 1.21.3-5", value)
		}
		normalized := goversion.New(value).Full()
		if _, ok := seen[normalized]; ok {
			return fmt.Errorf("go version %q is listed more than once", normalized)
		}
		seen[normalized] = struct{}{}
	}
	return nil
}

type releaseAgentRun struct {
	input releaseAgentInput
}

func (r releaseAgentRun) TakeSnapshot() (*contract.StateSnapshot, error) {
	return snapshot.Encode(r.input, struct{}{})
}

func (releaseAgentRun) TakeView() *contract.RunView {
	return &contract.RunView{Test: true, Summary: "Simulated Go release"}
}

func (releaseAgentRun) Plan() *contract.Plan {
	return &contract.Plan{
		Subtitle:             releaseAgentDemoName,
		ExecutionButtonLabel: "Run simulation",
	}
}

func (r releaseAgentRun) Build() ([]*coordinator.Step, error) {
	add := func(name string, after ...*coordinator.Step) *coordinator.Step {
		return coordinator.All(after...).Then(name, stepTimeout, waitForSimulatedStep)
	}

	issue := add("Create release day issue")
	var published, external []*coordinator.Step
	for _, version := range r.input.Versions {
		step := func(name string, after ...*coordinator.Step) *coordinator.Step {
			return add(name+" ("+version+")", after...)
		}
		upstream := step("Get upstream commit", issue)
		pr := step("Create sync PR", upstream)
		merge := step("Wait for PR merge", pr)
		mirror := step("Wait for Azure DevOps mirror", merge)

		official := step("Trigger official build", mirror)
		officialDone := step("Wait for official build", official)
		innerloop := step("Trigger innerloop build", mirror)
		innerloopDone := step("Wait for innerloop build", innerloop)
		ready := step("Artifacts ready to publish", officialDone, innerloopDone)

		metadata := step("Download asset metadata", officialDone)
		artifacts := step("Download artifacts", officialDone)
		tag := step("Create GitHub tag", ready)
		release := step("Create GitHub release", tag, metadata, artifacts)
		links := step("Update aka.ms links", ready, metadata)
		dockerfiles := step("Update Dockerfiles", ready, metadata)
		published = append(published, step("Release and go-images PR complete", release, links, dockerfiles))

		azureLinux := step("Trigger Azure Linux PR creation", ready)
		external = append(external, step("External publish complete", azureLinux))
	}

	versionsDone := add("All releases and go-images PRs complete", published...)
	imageCommit := add("Get go-images commit", versionsDone)
	imageBuild := add("Trigger go-images build", imageCommit)
	imagePublished := add("Wait for go-images publication", imageBuild)
	imageChecked := add("Check published image version", imagePublished)
	blog := add("Create blog post Markdown", versionsDone, imageChecked)
	return add("Complete", append(external, imageChecked, blog)...).TransitiveDependencies()
}

func waitForSimulatedStep(ctx context.Context, _ coordinator.StepControl) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(650 * time.Millisecond):
		return ctx.Err()
	}
}
