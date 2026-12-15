package main

import (
	"maps"
	"slices"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestDockerCIWorkflowDefaults(t *testing.T) {
	cases := map[string]map[string]any{
		"blinklabs-io/bluefin": {},
		"blinklabs-io/go-scls": {
			"smoke-test-script": ".github/scripts/test-image.sh",
		},
		"blinklabs-io/handshake-node": {
			"smoke-test-script": ".github/scripts/test-image.sh",
			"scan-image":        true,
			"build-args":        "VERSION=${{ github.ref_type == 'tag' && github.ref_name || '' }}\nCOMMIT_HASH=${{ github.sha }}",
		},
		"blinklabs-io/handshake-prometheus-exporter": {},
		"blinklabs-io/adder":                         {},
		"blinklabs-io/bursa": {
			"pre-build-script": ".github/scripts/test-image-manifests.sh",
			"max-parallel":     1,
		},
		"blinklabs-io/dingo-operator": {},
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
		for _, wf := range repo.Workflows {
			if wf.DestinationFile != "ci-docker.yml" {
				continue
			}
			overrides, tracked := cases[repo.Name]
			delete(cases, repo.Name)
			t.Run(repo.Name, func(t *testing.T) {
				rendered, err := renderWorkflow(tmpl, wf)
				if err != nil {
					t.Fatal(err)
				}
				var output struct {
					Permissions map[string]string `yaml:"permissions"`
					Triggers    map[string]struct {
						Paths []string `yaml:"paths"`
					} `yaml:"on"`
					Jobs map[string]struct {
						With map[string]any `yaml:"with"`
					} `yaml:"jobs"`
				}
				if err := yaml.Unmarshal(rendered, &output); err != nil {
					t.Fatal(err)
				}
				if !maps.Equal(output.Permissions, map[string]string{"contents": "read"}) {
					t.Errorf("Docker CI permissions = %v, want contents: read only", output.Permissions)
				}
				pullRequest, present := output.Triggers["pull_request"]
				if !present {
					t.Fatal("ci-docker.yml must run on pull requests")
				}
				with := output.Jobs["orchestrate"].With
				want := map[string]any{
					"check-dockerfile":  true,
					"architectures":     nil,
					"pre-build-script":  nil,
					"max-parallel":      nil,
					"smoke-test-script": nil,
					"scan-image":        nil,
				}
				switch repo.Name {
				case "blinklabs-io/docker-cardano-db-sync", "blinklabs-io/docker-cardano-wallet":
					want["check-dockerfile"] = false
				}
				if tracked {
					want["image-name"] = repo.Name
					maps.Copy(want, overrides)
				}
				for name, value := range want {
					if got, present := with[name]; got != value || present != (value != nil) {
						t.Errorf("ci-docker.yml input %q = %#v (present: %t), want %#v (present: %t)",
							name, got, present, value, value != nil)
					}
				}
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
	if len(cases) != 0 {
		t.Errorf("missing Docker CI repositories: %v", cases)
	}
}
