package main

import (
	"testing"

	"gopkg.in/yaml.v3"
)

func TestDockerPilotWorkflowSettings(t *testing.T) {
	cases := map[string]map[string]any{
		"blinklabs-io/bursa": {
			"pre-build-script": ".github/scripts/test-image-manifests.sh",
			"max-parallel":     1,
		},
		"blinklabs-io/dingo-operator": {
			"pre-build-script": nil,
			"max-parallel":     nil,
		},
	}
	tmpl, err := newWorkflowTemplate(t)
	if err != nil {
		t.Fatal(err)
	}
	for _, repo := range loadRealConfig(t).Repositories {
		wantInputs, ok := cases[repo.Name]
		if !ok {
			continue
		}
		delete(cases, repo.Name)
		t.Run(repo.Name, func(t *testing.T) {
			wf := findWorkflow(t, repo.Workflows, "ci-docker.yml")
			rendered, err := renderWorkflow(tmpl, wf)
			if err != nil {
				t.Fatal(err)
			}
			var output struct {
				Jobs map[string]struct {
					With map[string]any `yaml:"with"`
				} `yaml:"jobs"`
			}
			if err := yaml.Unmarshal(rendered, &output); err != nil {
				t.Fatal(err)
			}
			wantInputs["architectures"] = `["amd64","arm64"]`
			wantInputs["check-dockerfile"] = true
			wantInputs["image-name"] = repo.Name
			with := output.Jobs["orchestrate"].With
			for name, want := range wantInputs {
				if got, present := with[name]; got != want || present != (want != nil) {
					t.Errorf("ci-docker.yml input %q = %#v (present: %t), want %#v (present: %t)",
						name, got, present, want, want != nil)
				}
			}
		})
	}
	if len(cases) != 0 {
		t.Errorf("missing Docker pilot repositories: %v", cases)
	}
}
