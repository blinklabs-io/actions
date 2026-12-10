package main

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestAdderLinuxPackagePipeline(t *testing.T) {
	config := loadRealConfig(t)
	for _, repo := range config.Repositories {
		if repo.Name != "blinklabs-io/adder" {
			continue
		}
		var checks, publish WorkflowConfig
		for _, workflow := range repo.Workflows {
			switch workflow.DestinationFile {
			case "linux-packages.yml":
				checks = workflow
			case "publish.yml":
				publish = workflow
			}
		}
		if checks.Pipeline != "ci.yml" || checks.If != "github.event_name == 'pull_request'" ||
			len(checks.Needs) != 1 || checks.Needs[0] != "go-test" {
			t.Fatalf("Linux package checks must follow Go quality on PRs: %+v", checks)
		}
		want := "blinklabs-io/shared-actions/.github/workflows/reuseable-build-linux-packages.yml@" + wantDesktopReusableSHA
		if checks.ReusableWorkflow != want || checks.Params["config"] != "packaging/linux/packages.json" {
			t.Fatal("Linux package checks must use the pinned shared builder and product config")
		}
		if len(checks.Secrets) != 0 {
			t.Fatal("package checks must not receive publishing credentials")
		}
		if len(checks.Permissions) != 1 || checks.Permissions["contents"] != "read" {
			t.Fatal("package checks must retain only read permissions")
		}
		if publish.Params["linux-package-config"] != checks.Params["config"] {
			t.Fatal("PR checks and release package gate must use the same product settings")
		}
		members := []WorkflowConfig{}
		for _, workflow := range repo.Workflows {
			if workflow.Pipeline == "ci.yml" {
				members = append(members, workflow)
			}
		}
		template := newPipelineTemplate(t)
		body, err := renderPipeline(template, members)
		if err != nil {
			t.Fatal(err)
		}
		var rendered struct {
			Jobs map[string]struct {
				Uses        string
				With        map[string]string
				Secrets     map[string]string
				Permissions map[string]string
			}
		}
		if err := yaml.Unmarshal(body, &rendered); err != nil {
			t.Fatal(err)
		}
		job := rendered.Jobs["linux-packages"]
		if !strings.HasSuffix(job.Uses, "@"+wantDesktopReusableSHA) || job.With["config"] != checks.Params["config"] || len(job.Secrets) != 0 {
			t.Fatalf("unexpected generated package job: %+v", job)
		}
		if len(job.Permissions) != 1 || job.Permissions["contents"] != "read" {
			t.Fatalf("generated package job must remain read-only: %+v", job.Permissions)
		}
		return
	}
	t.Fatal("Adder configuration missing")
}
