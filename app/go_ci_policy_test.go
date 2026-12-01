package main

import (
	"encoding/json"
	"gopkg.in/yaml.v3"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestCommonGoBaselineAcrossConfiguredRepositories(t *testing.T) {
	cfg := loadRealConfig(t)
	if len(cfg.Repositories) != 68 {
		t.Fatalf("configured repositories = %d, want 68", len(cfg.Repositories))
	}
	callers := 0
	for _, repo := range cfg.Repositories {
		if repo.Name == "blinklabs-io/dingo" && !repo.SyncPaused {
			t.Fatal("Dingo synchronization must remain paused")
		}
		for _, wf := range repo.Workflows {
			if !strings.Contains(wf.ReusableWorkflow, "/reuseable-go-ci.yml@") {
				continue
			}
			callers++
			for key, want := range wantGoCIParams(nil) {
				// Matrix, module and scanner scope can describe actual repository capabilities.
				if key == "platforms" || key == "go-arches" || key == "module-directories" || key == "nilaway-include-pkgs" {
					continue
				}
				if wf.Params[key] != want {
					t.Errorf("%s %s lost default %s=%s", repo.Name, wf.DestinationFile, key, want)
				}
			}
			if strings.Contains(wf.Params["test-flags"], "-race") {
				t.Errorf("%s repeats race instrumentation in normal tests", repo.Name)
			}

			var modules []string
			if err := json.Unmarshal([]byte(wf.Params["module-directories"]), &modules); err != nil || len(modules) == 0 {
				t.Errorf("%s invalid module inventory: %v", repo.Name, err)
			}
		}
	}
	if callers != 32 {
		t.Fatalf("common Go callers = %d, want 32", callers)
	}
}

func TestGoProfileOverrideInheritsOtherDefaults(t *testing.T) {
	data, err := os.ReadFile("../repos-config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Repositories = []RepoConfig{
		{Name: "blinklabs-io/override-fixture", Profile: "go-ci-standard", Overrides: map[string]WorkflowOverride{"go-test.yml": {Params: map[string]string{"go-arches": `["amd64","386"]`}}}},
		{Name: "blinklabs-io/default-fixture", Profile: "go-ci-standard"},
	}
	if err := expandProfiles(&cfg); err != nil {
		t.Fatal(err)
	}
	first := findWorkflow(t, cfg.Repositories[0].Workflows, "go-test.yml")
	second := findWorkflow(t, cfg.Repositories[1].Workflows, "go-test.yml")
	if !reflect.DeepEqual(first.Params, wantGoCIParams(map[string]string{"go-arches": `["amd64","386"]`})) {
		t.Error("override dropped unrelated Go defaults")
	}
	if !reflect.DeepEqual(second.Params, wantGoCIParams(nil)) {
		t.Error("override mutated another repository's defaults")
	}
}
