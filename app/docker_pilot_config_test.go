package main

import (
	"slices"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestDockerCIWorkflowDefaults(t *testing.T) {
	tmpl, err := newWorkflowTemplate(t)
	if err != nil {
		t.Fatal(err)
	}
	for _, repo := range loadRealConfig(t).Repositories {
		for _, wf := range repo.Workflows {
			if wf.DestinationFile != "ci-docker.yml" {
				continue
			}
			t.Run(repo.Name, func(t *testing.T) {
				rendered, err := renderWorkflow(tmpl, wf)
				if err != nil {
					t.Fatal(err)
				}
				var output struct {
					Triggers map[string]struct {
						Paths []string `yaml:"paths"`
					} `yaml:"on"`
					Jobs map[string]struct {
						With map[string]any `yaml:"with"`
					} `yaml:"jobs"`
				}
				if err := yaml.Unmarshal(rendered, &output); err != nil {
					t.Fatal(err)
				}
				pullRequest, present := output.Triggers["pull_request"]
				if !present {
					t.Fatal("ci-docker.yml must run on pull requests")
				}
				var wantValidation any = true
				switch repo.Name {
				case "blinklabs-io/bluefin":
					wantValidation = nil
				case "blinklabs-io/docker-cardano-db-sync", "blinklabs-io/docker-cardano-wallet":
					wantValidation = false
				}
				validation, configured := output.Jobs["orchestrate"].With["check-dockerfile"]
				if validation != wantValidation || configured != (wantValidation != nil) {
					t.Errorf("ci-docker.yml check-dockerfile = %#v (present: %t), want %#v",
						validation, configured, wantValidation)
				}
				with := output.Jobs["orchestrate"].With
				if script, ok := with["smoke-test-script"].(string); ok && pullRequest.Paths != nil && !slices.Contains(pullRequest.Paths, script) {
					t.Errorf("Docker CI must run when %s changes", script)
				}
				if pullRequest.Paths == nil {
					return
				}
				for _, path := range []string{"Dockerfile", ".dockerignore", ".github/workflows/ci-docker.yml"} {
					if !slices.Contains(pullRequest.Paths, path) {
						t.Errorf("ci-docker.yml does not run when %s changes", path)
					}
				}
			})
		}
	}
}

func TestDockerPilotWorkflowSettings(t *testing.T) {
	cases := map[string]map[string]any{
		"blinklabs-io/go-scls": {
			"smoke-test-script": ".github/scripts/test-image.sh",
			"scan-image":        nil,
		},
		"blinklabs-io/handshake-node": {
			"smoke-test-script": ".github/scripts/test-image.sh",
			"scan-image":        true,
			"build-args":        "VERSION=${{ github.ref_type == 'tag' && github.ref_name || '' }}\nCOMMIT_HASH=${{ github.sha }}",
		},
		"blinklabs-io/handshake-prometheus-exporter": {
			"smoke-test-script": nil,
			"scan-image":        nil,
		},
		"blinklabs-io/adder": {},
		"blinklabs-io/bursa": {
			"architectures":    `["amd64","arm64"]`,
			"pre-build-script": ".github/scripts/test-image-manifests.sh",
			"max-parallel":     1,
		},
		"blinklabs-io/dingo-operator": {
			"architectures":    `["amd64","arm64"]`,
			"pre-build-script": nil,
			"max-parallel":     nil,
		},
		"blinklabs-io/docker-cardano-node": {
			"build-target": "${{ matrix.image }}",
			"image-name":   "blinklabs-io/${{ matrix.image }}",
		},
		"blinklabs-io/tx-submit-api": {},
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
			wantInputs["check-dockerfile"] = true
			if _, exists := wantInputs["image-name"]; !exists {
				wantInputs["image-name"] = repo.Name
			}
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
