package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestGovernanceValidation(t *testing.T) {
	data, err := os.ReadFile("../.github/workflows/validate-governance.yml")
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		On   map[string]map[string]any `yaml:"on"`
		Jobs map[string]struct {
			Name, If string
			Steps    []struct {
				ID, Uses, Run, If string
				With, Env         map[string]string
			}
		}
	}
	if err := yaml.Unmarshal(data, &wf); err != nil {
		t.Fatal(err)
	}
	for _, event := range []string{"pull_request", "push", "merge_group"} {
		trigger, ok := wf.On[event]
		if !ok || trigger["paths"] != nil || trigger["paths-ignore"] != nil {
			t.Fatalf("%s must always report a check", event)
		}
	}
	job := wf.Jobs["validate"]
	if job.Name != "Governance configuration and controller" || job.If != "" {
		t.Fatal("the governance check must keep its name and always run")
	}
	steps := job.Steps
	if len(steps) < 3 || steps[1].ID != "changes" || steps[1].Run == "" {
		t.Fatal("documentation-only edits still run Go setup without classifying changes")
	}
	if !strings.HasPrefix(steps[0].Uses, "actions/checkout@") || steps[0].With["fetch-depth"] != "2" || steps[0].With["persist-credentials"] != "false" {
		t.Fatal("expected a shallow checkout including the merge parents without saved credentials")
	}
	if steps[1].Env["BASE_SHA"] != "${{ github.event.pull_request.base.sha || github.event.before }}" {
		t.Fatal("compare the checked-out result against the PR base or the pre-push commit")
	}
	verifiesModules := false
	for _, step := range steps[2:] {
		if strings.TrimSpace(step.Run) == "go mod download && go mod verify" {
			verifiesModules = true
		}
		if step.If != "steps.changes.outputs.docs_only != 'true'" {
			t.Errorf("only confirmed documentation edits may skip %q %q", step.Uses, step.Run)
		}
	}

	if !verifiesModules {
		t.Fatal("governance must download modules before verifying a cold cache")
	}

	dir := t.TempDir()
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir, cmd.Env = dir, env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	commit := func(files ...string) string {
		t.Helper()
		for _, name := range files {
			path := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(name), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		git("add", "--", ".")
		git("-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-s", "-qm", "test: update fixture")
		return git("rev-parse", "HEAD")
	}
	check := func(name, event, base string, want bool) {
		t.Helper()
		temp := t.TempDir()
		output := filepath.Join(temp, "output")
		if err := os.WriteFile(output, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), "bash", "-eo", "pipefail", "-c", steps[1].Run)
		cmd.Dir = dir
		cmd.Env = append(env, "GITHUB_EVENT_NAME="+event, "BASE_SHA="+base, "GITHUB_OUTPUT="+output, "GITHUB_STEP_SUMMARY="+filepath.Join(temp, "summary"), "RUNNER_TEMP="+temp)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v: %s", name, err, out)
		}
		got, err := os.ReadFile(output)
		if err != nil {
			t.Fatal(err)
		}
		if (strings.TrimSpace(string(got)) == "docs_only=true") != want {
			t.Errorf("%s: output %q, want docs only %t", name, got, want)
		}
	}
	git("init", "--quiet", "--initial-branch=main")
	base := commit("app/main.go")
	readme := commit("README.md")
	check("README", "pull_request", base, true)
	docs := commit("docs/guide.md", "docs/sub dir/notes.md")
	check("nested docs", "push", readme, true)
	check("queue", "merge_group", readme, false)
	check("empty diff", "pull_request", docs, false)
	check("unknown base", "push", strings.Repeat("a", 40), false)
	check("missing base", "pull_request", "", false)
	git("mv", "app/main.go", "docs/renamed.md")
	renamed := commit()
	check("source renamed to docs", "pull_request", docs, false)
	mixed := commit("docs/reference.md", "repos-config.yaml")
	check("mixed", "push", renamed, false)
	commit("docs/tip.md")
	check("earlier config in push", "push", renamed, false)
	check("last change alone", "push", mixed, true)
	for _, path := range []string{"scripts/fanout/testdata/docs/README.md", "AGENTS.md", "docs/example.yml", ".github/workflows/test.yml", "docs/example.md\noutside.go"} {
		before := git("rev-parse", "HEAD")
		commit(path)
		check(path, "pull_request", before, false)
	}
}
