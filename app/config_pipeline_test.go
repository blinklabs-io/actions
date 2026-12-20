package main

import (
	"encoding/json"
	"os"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// loadRealConfig parses the repository's actual repos-config.yaml and expands
// profiles, exactly as main() does before syncing.
func loadRealConfig(t *testing.T) Config {
	t.Helper()

	data, err := os.ReadFile("../repos-config.yaml")
	if err != nil {
		t.Fatalf("read repos-config.yaml: %v", err)
	}
	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("parse repos-config.yaml: %v", err)
	}
	if err := expandProfiles(&cfg); err != nil {
		t.Fatalf("expandProfiles: %v", err)
	}
	return cfg
}

const wantGoIncludePrefix = "github.com/${{ github.repository }}"

const (
	privilegedWorkflowSHA = "a9b733b6fa031ab612bcc7de128e976dddfd37cf"
	macosTestSHA          = "a80f7002ed898be8536905f5a59002fce59890c4"
	helmPublishSHA        = "d90d0eef9c2d00ecac430e1b184ac2993ac768fb"
	dingoWorkflowSHA      = "d90d0eef9c2d00ecac430e1b184ac2993ac768fb"
)

func wantSharedWorkflow(repo, file, destination string) string {
	ref := "main"
	switch file {
	case "reuseable-conventional-commits.yml":
		switch repo {
		case "blinklabs-io/dingo":
			ref = dingoWorkflowSHA
		case "blinklabs-io/shared-actions":
			return "./.github/workflows/" + file
		}
	case "reuseable-release-dispatch.yml":
		ref = privilegedWorkflowSHA
		if repo == "blinklabs-io/dingo" {
			ref = dingoWorkflowSHA
		}
	case "reuseable-flutter.yml":
		if destination == "publish.yml" {
			ref = privilegedWorkflowSHA
		}
	case "reuseable-test-macos-release.yml":
		ref = macosTestSHA
	case "reuseable-helm-publish.yml":
		ref = helmPublishSHA
	case "reuseable-publish-docker-multiarch.yml":
		ref = privilegedWorkflowSHA
		if repo == "blinklabs-io/docker-openvpn" {
			ref = "f21dfaf14e1e0f14d8cfe791ee5ac04ac895f8fa"
		}
	case "reuseable-publish.yml", "reuseable-publish-desktop.yml",
		"reuseable-check-versions.yml", "reuseable-check-versions-packages.yml",
		"reuseable-go-library-release.yml", "reuseable-go-module-release.yml",
		"reuseable-govulncheck.yml":
		ref = privilegedWorkflowSHA
	}
	return sharedWorkflowPrefix + file + "@" + ref
}

func wantGoCIParams(extra map[string]string) map[string]string {
	result := map[string]string{
		"go-versions": `["1.26.x","1.27.x"]`, "platforms": `["ubuntu-26.04"]`, "go-arches": `[""]`, "module-directories": `["."]`,
		"analysis-go-version": "1.26.x", "analysis-platform": "ubuntu-26.04", "race-go-version": "1.27.x", "race-platform": "ubuntu-26.04", "max-parallel": "2",
		"verify-modules": "true", "check-mod-tidy": "true", "check-format": "true", "run-vet": "true", "run-golangci-lint": "true", "run-nilaway": "true", "run-govulncheck": "true", "race-enabled": "true", "run-build": "false",
		"nilaway-version": "ad240b12fb4c370017eb413f0388c71f3be8722c", "golangci-version": "v2.15.0", "govulncheck-version": "v1.7.0", "nilaway-include-pkgs": wantGoIncludePrefix,
	}
	for k, v := range extra {
		result[k] = v
	}
	return result
}

func TestGouroborosGoWorkflowInputs(t *testing.T) {
	for _, repo := range loadRealConfig(t).Repositories {
		if repo.Name != "blinklabs-io/gouroboros" {
			continue
		}
		testParams := findWorkflow(t, repo.Workflows, "go-test.yml").Params
		var arches []string
		if err := json.Unmarshal([]byte(testParams["go-arches"]), &arches); err != nil {
			t.Fatalf("go-test.yml go-arches: %v", err)
		}
		if want := []string{"amd64", "386"}; !reflect.DeepEqual(arches, want) {
			t.Errorf("go-test.yml go-arches = %v, want %v", arches, want)
		}
		if got := testParams["nilaway-include-pkgs"]; got != wantGoIncludePrefix {
			t.Errorf("go-test.yml nilaway-include-pkgs = %q, want github.com/blinklabs-io/gouroboros", got)
		}
		for _, file := range []string{"go-test.yml", "publish.yml"} {
			if got := findWorkflow(t, repo.Workflows, file).Params["submodules"]; got != "true" {
				t.Errorf("%s submodules = %q, want true", file, got)
			}
		}
		return
	}
	t.Fatal("gouroboros is missing from repos-config.yaml")
}

func TestMerklePatriciaForestryLibraryCI(t *testing.T) {
	for _, repo := range loadRealConfig(t).Repositories {
		if repo.Name != "blinklabs-io/merkle-patricia-forestry" {
			continue
		}
		checks := findWorkflow(t, repo.Workflows, "go-test.yml")
		if checks.Pipeline != "ci.yml" || checks.PipelineName != "ci" || checks.JobID != "go-test" {
			t.Errorf("unexpected Go test pipeline: file=%q name=%q job=%q", checks.Pipeline, checks.PipelineName, checks.JobID)
		}
		if !reflect.DeepEqual(checks.Supersedes, []string{"golangci-lint.yml", "nilaway.yml"}) {
			t.Errorf("unexpected superseded Go workflows: %v", checks.Supersedes)
		}
		wantParams := wantGoCIParams(nil)
		if !reflect.DeepEqual(checks.Params, wantParams) {
			t.Errorf("go-test inputs = %v, want %v", checks.Params, wantParams)
		}
		wantTriggers := map[string]any{
			"pull_request": nil,
			"push":         map[string]any{"branches": []any{"main"}, "tags": []any{"v*.*.*"}},
		}
		if !reflect.DeepEqual(checks.Triggers, wantTriggers) {
			t.Errorf("go-test triggers = %v, want %v", checks.Triggers, wantTriggers)
		}
		publish := findWorkflow(t, repo.Workflows, "publish.yml")
		tags := map[string]any{"push": map[string]any{"tags": []any{"v*.*.*"}}}
		if publish.Pipeline != checks.Pipeline {
			t.Errorf("publish pipeline = %q, want %q", publish.Pipeline, checks.Pipeline)
		}
		if !reflect.DeepEqual(publish.Triggers, tags) || publish.If != "github.event_name == 'push' && github.ref_type == 'tag'" ||
			!reflect.DeepEqual(publish.Needs, []string{"go-test"}) {
			t.Errorf("unexpected publish gate: triggers=%v, if=%q, needs=%v", publish.Triggers, publish.If, publish.Needs)
		}
		permissions := map[string]string{"contents": "write", "id-token": "write", "attestations": "write"}
		if !reflect.DeepEqual(publish.Permissions, permissions) || len(publish.Params) != 0 {
			t.Errorf("unexpected publish permissions or inputs: %v, %v", publish.Permissions, publish.Params)
		}
		return
	}
	t.Fatal("merkle-patricia-forestry is missing from repos-config.yaml")
}

func TestGoLibraryReleaseProfileRestrictsPipelineTags(t *testing.T) {
	for _, repo := range loadRealConfig(t).Repositories {
		if repo.Name != "blinklabs-io/gompact" {
			continue
		}
		var members []WorkflowConfig
		for _, workflow := range repo.Workflows {
			if workflow.Pipeline == "ci.yml" {
				members = append(members, workflow)
			}
		}
		push, ok := pipelineTriggers(members)["push"].(map[string]any)
		if !ok {
			t.Fatal("gompact CI pipeline is missing its push trigger")
		}
		if want := []any{"v*.*.*"}; !reflect.DeepEqual(push["tags"], want) {
			t.Fatalf("gompact CI pipeline tag triggers = %v, want %v", push["tags"], want)
		}
		return
	}
	t.Fatal("gompact is missing from repos-config.yaml")
}

func TestManagedReleaseTagFilters(t *testing.T) {
	// A broader test trigger also admits that tag to the publish job in a combined workflow.
	date := "v" + strings.Repeat("[0-9]", 8) + "-"
	exceptions := map[string][]any{
		"blinklabs-io/docker-cardano-configs/publish.yml": {"v*.*.*", date + "[0-9]", date + "[0-9][0-9]", date + "[0-9][0-9][0-9]"},
		"blinklabs-io/docker-cardano-db-sync/publish.yml": {"v*.*.*.*"},
	}
	check := func(key string, triggers map[string]any) {
		push, _ := triggers["push"].(map[string]any)
		tags, filtered := push["tags"]
		want, special := exceptions[key]
		if special {
			delete(exceptions, key)
		} else if filtered {
			want = []any{"v*.*.*"}
		} else {
			return
		}
		if !reflect.DeepEqual(tags, want) {
			t.Errorf("%s push tags = %v, want %v", key, tags, want)
		}
	}
	for _, repo := range loadRealConfig(t).Repositories {
		if repo.SyncPaused {
			continue
		}
		standalone, pipelines := groupPipelines(repo.Workflows)
		for _, wf := range standalone {
			check(repo.Name+"/"+wf.DestinationFile, wf.Triggers)
		}
		for _, members := range pipelines {
			check(repo.Name+"/"+members[0].Pipeline, pipelineTriggers(members))
		}
	}
	for key := range exceptions {
		t.Errorf("missing workflow with a custom tag filter: %s", key)
	}
}

func TestConfiguredDependabotManifestsValidate(t *testing.T) {
	cfg := loadRealConfig(t)
	if err := validateDependabotConfigs(cfg.Repositories); err != nil {
		t.Fatal(err)
	}
}

// TestConfiguredPipelinesRender renders every pipeline the real config declares
// and checks the result is a workflow GitHub would accept.
//
// The unit tests above cover the generator with fixtures; this one covers the
// config. A pipeline whose members disagree about triggers, or whose needs name
// a job that is not in the group, produces a file that fails for every job in
// it, and the bot would push that to a live repository. Failing here instead
// costs nothing.
func TestConfiguredPipelinesRender(t *testing.T) {
	cfg := loadRealConfig(t)
	tmpl := newPipelineTemplate(t)

	pipelineCount := 0
	for _, repo := range cfg.Repositories {
		_, pipelines := groupPipelines(repo.Workflows)
		for _, members := range pipelines {
			pipelineCount++
			out, err := renderPipeline(tmpl, members)
			if err != nil {
				t.Errorf("%s pipeline %s: %v", repo.Name, members[0].Pipeline, err)
				continue
			}
			var parsed parsedWorkflow
			if err := yaml.Unmarshal(out, &parsed); err != nil {
				t.Errorf("%s pipeline %s is not valid YAML: %v\n%s",
					repo.Name, members[0].Pipeline, err, out)
				continue
			}
			if len(parsed.Jobs) != len(members) {
				t.Errorf("%s pipeline %s rendered %d jobs, want %d",
					repo.Name, members[0].Pipeline, len(parsed.Jobs), len(members))
			}
			if parsed.Name == "" {
				t.Errorf("%s pipeline %s rendered an empty workflow name",
					repo.Name, members[0].Pipeline)
			}
		}
	}

	if pipelineCount == 0 {
		t.Error("no pipelines configured; this check would pass vacuously")
	}
}

// TestGoTestSkipsPushToMain keeps the Go suite from re-running on a push to
// main for repositories whose pull requests already ran it. The org shares 20
// concurrent jobs, so every merge re-running the suite costs every other
// repository queue time.
func TestGoTestSkipsPushToMain(t *testing.T) {
	cfg := loadRealConfig(t)
	want := map[string]bool{"blinklabs-io/bursa": true, "blinklabs-io/gouroboros": true}
	for _, repo := range cfg.Repositories {
		if !want[repo.Name] {
			continue
		}
		delete(want, repo.Name)
		found := false
		for _, workflow := range repo.Workflows {
			if workflow.DestinationFile != "go-test.yml" {
				continue
			}
			found = true
			if push, ok := workflow.Triggers["push"].(map[string]interface{}); ok {
				if _, ok := push["branches"]; ok {
					t.Errorf("%s go-test runs on push to branches %v", repo.Name, push["branches"])
				}
			}
			if workflow.Concurrency == nil || workflow.Concurrency.CancelInProgress != "true" {
				t.Errorf("%s go-test does not cancel superseded pull request runs", repo.Name)
			}
			if _, ok := workflow.Params["cross-build-max-parallel"]; ok {
				t.Errorf("%s go-test sets cross-build-max-parallel, which the single cross-build job ignores", repo.Name)
			}
		}
		if !found {
			t.Errorf("%s go-test workflow is missing", repo.Name)
		}
	}
	for name := range want {
		t.Errorf("%s is missing from repos-config.yaml", name)
	}
}

func TestBursaPullRequestGoChecks(t *testing.T) {
	for _, repo := range loadRealConfig(t).Repositories {
		if repo.Name != "blinklabs-io/bursa" {
			continue
		}
		workflow := findWorkflow(t, repo.Workflows, "go-test.yml")
		if _, ok := workflow.Triggers["pull_request"]; !ok || len(workflow.Triggers) != 1 {
			t.Errorf("go-test.yml triggers = %v, want pull_request only", workflow.Triggers)
		}
		for key, want := range map[string]string{
			"extra-test-packages": "./internal/signer/...",
			"extra-test-flags":    "-tags pkcs11 -race",
			"build-packages":      "./cmd/bursa",
			"test-env":            "BURSA_TEST_POSTGRES_DSN=postgres://postgres:postgres@127.0.0.1:5432/bursa_test?sslmode=disable",
		} {
			if got := workflow.Params[key]; got != want {
				t.Errorf("go-test.yml %s = %q, want %q", key, got, want)
			}
		}

		var services map[string]struct {
			Image   string
			Env     map[string]string
			Ports   []string
			Options string
		}
		if err := json.Unmarshal([]byte(workflow.Params["services"]), &services); err != nil {
			t.Fatalf("go-test.yml services: %v", err)
		}
		pg := services["postgres"]
		if pg.Image != "postgres:16" || pg.Env["POSTGRES_DB"] != "bursa_test" ||
			pg.Env["POSTGRES_USER"] != "postgres" || pg.Env["POSTGRES_PASSWORD"] != "postgres" ||
			!reflect.DeepEqual(pg.Ports, []string{"5432:5432"}) ||
			!strings.Contains(pg.Options, `--health-cmd "pg_isready -U postgres -d bursa_test"`) {
			t.Error("go-test.yml postgres service must provide postgres:16 with the bursa_test database, test credentials, port 5432 and readiness check")
		}

		var targets []struct{ OS, Arch string }
		if err := json.Unmarshal([]byte(workflow.Params["cross-build-targets"]), &targets); err != nil {
			t.Fatalf("go-test.yml cross-build-targets: %v", err)
		}
		var platforms []string
		for _, target := range targets {
			platforms = append(platforms, target.OS+"/"+target.Arch)
		}
		sort.Strings(platforms)
		wantPlatforms := []string{"darwin/arm64", "freebsd/amd64", "freebsd/arm64", "linux/amd64", "linux/arm64", "windows/amd64", "windows/arm64"}
		if !reflect.DeepEqual(platforms, wantPlatforms) {
			t.Errorf("go-test.yml cross-build-targets = %v, want %v", platforms, wantPlatforms)
		}
		return
	}
	t.Fatal("bursa is missing from repos-config.yaml")
}

func TestPlutigoGoWorkflowInputs(t *testing.T) {
	for _, repo := range loadRealConfig(t).Repositories {
		if repo.Name != "blinklabs-io/plutigo" {
			continue
		}
		workflow := findWorkflow(t, repo.Workflows, "go-test.yml")
		wantTriggers := map[string]interface{}{
			"workflow_dispatch": nil,
			"pull_request":      nil,
			"push":              map[string]interface{}{"branches": []interface{}{"main"}, "tags": []interface{}{"v*.*.*"}},
		}
		if !reflect.DeepEqual(workflow.Triggers, wantTriggers) {
			t.Errorf("go-test.yml triggers = %v, want %v", workflow.Triggers, wantTriggers)
		}
		for key, want := range map[string]string{
			"run-golangci-lint":               "true",
			"run-nilaway":                     "true",
			"submodules":                      "true",
			"race-enabled":                    "true",
			"nilaway-include-pkgs":            wantGoIncludePrefix,
			"nilaway-exclude-file-docstrings": "<nilaway skip stack-machine>",
		} {
			if got := workflow.Params[key]; got != want {
				t.Errorf("go-test.yml %s = %q, want %q", key, got, want)
			}
		}
		return
	}
	t.Fatal("plutigo is missing from repos-config.yaml")
}

func TestOuroborosMockSharedGoCI(t *testing.T) {
	for _, repo := range loadRealConfig(t).Repositories {
		if repo.Name != "blinklabs-io/ouroboros-mock" {
			continue
		}
		workflow := findWorkflow(t, repo.Workflows, "go-test.yml")
		for key, want := range map[string]string{
			"submodules": "true", "pre-test-command": "make prepare-blueprint-testdata",
			"extra-test-packages": "./conformance/...", "extra-test-flags": "-race -timeout 15m -v",
			"analysis-go-version": "1.26.x", "nilaway-include-pkgs": wantGoIncludePrefix,
			"run-golangci-lint": "true", "run-nilaway": "true",
		} {
			if got := workflow.Params[key]; got != want {
				t.Errorf("go-test %s = %q, want %q", key, got, want)
			}
		}
		publish := findWorkflow(t, repo.Workflows, "publish.yml")
		if workflow.Pipeline != "ci.yml" || !reflect.DeepEqual(publish.Needs, []string{"go-test"}) {
			t.Error("release must follow shared Go CI")
		}
		checkPaths := func(operation string, paths ...string) {
			t.Helper()
			for _, path := range paths {
				switch path {
				case ".github/workflows/reproducibility.yml":
					t.Errorf("sync would %s repository-owned workflow %s", operation, path)
				}
			}
		}
		standalone, pipelines := groupPipelines(repo.Workflows)
		for _, wf := range standalone {
			checkPaths("write", ".github/workflows/"+wf.DestinationFile)
			checkPaths("delete", supersededStandaloneWorkflowPaths(wf, repo.Workflows)...)
		}
		for _, members := range pipelines {
			checkPaths("write", ".github/workflows/"+members[0].Pipeline)
			removed := supersededWorkflowPaths(members, repo.Workflows)
			checkPaths("delete", removed...)
			if members[0].Pipeline == "ci.yml" && !slices.Contains(removed, ".github/workflows/go-test.yml") {
				t.Error("shared CI must remove the old local Go workflow atomically")
			}
		}
		return
	}
	t.Fatal("ouroboros-mock is missing from repos-config.yaml")
}

func TestSignTestUsesStandardGoCI(t *testing.T) {
	for _, repo := range loadRealConfig(t).Repositories {
		if repo.Name != "blinklabs-io/sign-test" {
			continue
		}
		workflow := findWorkflow(t, repo.Workflows, "go-test.yml")
		if !strings.Contains(workflow.ReusableWorkflow, "/reuseable-go-ci.yml@") || workflow.Params["run-golangci-lint"] != "true" || workflow.Params["run-nilaway"] != "true" {
			t.Error("sign-test must use the standard shared Go checks")
		}
		return
	}
	t.Fatal("sign-test is missing from repos-config.yaml")
}

func TestDingoOperatorGoCI(t *testing.T) {
	for _, repo := range loadRealConfig(t).Repositories {
		if repo.Name != "blinklabs-io/dingo-operator" {
			continue
		}
		goTest := findWorkflow(t, repo.Workflows, "go-test.yml")
		for key, want := range map[string]string{
			"race-enabled":         "true",
			"run-golangci-lint":    "true",
			"golangci-extra-args":  "--build-tags e2e --tests ./test/e2e/...",
			"run-nilaway":          "true",
			"nilaway-version":      "ad240b12fb4c370017eb413f0388c71f3be8722c",
			"nilaway-include-pkgs": wantGoIncludePrefix,
		} {
			if got := goTest.Params[key]; got != want {
				t.Errorf("go-test.yml %s = %q, want %q", key, got, want)
			}
		}
		publish := findWorkflow(t, repo.Workflows, "publish.yml")
		wantTriggers := map[string]interface{}{
			"pull_request": nil,
			"push": map[string]interface{}{
				"branches": []interface{}{"main"},
				"tags":     []interface{}{"v*.*.*"},
			},
		}
		for _, wf := range []WorkflowConfig{goTest, publish} {
			if !reflect.DeepEqual(wf.Triggers, wantTriggers) {
				t.Errorf("%s triggers = %v, want %v", wf.DestinationFile, wf.Triggers, wantTriggers)
			}
		}
		if !reflect.DeepEqual(publish.Needs, []string{"go-test"}) || publish.If != "github.event_name == 'push'" {
			t.Errorf("publish gate: needs = %v, if = %q", publish.Needs, publish.If)
		}
		return
	}
	t.Fatal("dingo-operator is missing from repos-config.yaml")
}

func TestDingoctlGoChecks(t *testing.T) {
	for _, repo := range loadRealConfig(t).Repositories {
		if repo.Name != "blinklabs-io/dingoctl" {
			continue
		}
		goTest := findWorkflow(t, repo.Workflows, "go-test.yml")
		wantTriggers := map[string]interface{}{
			"pull_request": nil,
			"push":         map[string]interface{}{"branches": []interface{}{"main"}, "tags": []interface{}{"v*.*.*"}},
		}
		if !reflect.DeepEqual(goTest.Triggers, wantTriggers) {
			t.Errorf("go-test.yml triggers = %v, want %v", goTest.Triggers, wantTriggers)
		}
		if !reflect.DeepEqual(goTest.Supersedes, []string{"golangci-lint.yml"}) {
			t.Errorf("go-test.yml supersedes = %v, want only golangci-lint.yml", goTest.Supersedes)
		}
		wantParams := wantGoCIParams(map[string]string{
			"platforms":  `["ubuntu-26.04","macos-latest","windows-latest"]`,
			"test-flags": "-v -timeout 10m", "build-packages": ".",
		})
		if !reflect.DeepEqual(goTest.Params, wantParams) {
			t.Errorf("go-test.yml inputs = %v, want %v", goTest.Params, wantParams)
		}
		return
	}
	t.Fatal("dingoctl is missing from repos-config.yaml")
}

func TestMithrilNilAwayScope(t *testing.T) {
	for _, repo := range loadRealConfig(t).Repositories {
		if repo.Name == "blinklabs-io/cardano-mithril-stm" {
			wf := findWorkflow(t, repo.Workflows, "go-test.yml")
			if got := wf.Params["nilaway-include-pkgs"]; got != "github.com/blinklabs-io/cardano-mithril" {
				t.Fatalf("NilAway should follow the go.mod module path, got %q", got)
			}
			return
		}
	}
	t.Fatal("missing cardano-mithril-stm governance entry")
}

func TestTagOnlyLibraryPublishers(t *testing.T) {
	libraries := map[string]bool{
		"blinklabs-io/cardano-mithril-stm": true,
		"blinklabs-io/cardano-models":      true,
		"blinklabs-io/go-bip39":            true,
	}
	for _, repo := range loadRealConfig(t).Repositories {
		if !libraries[repo.Name] {
			continue
		}
		delete(libraries, repo.Name)
		wf := findWorkflow(t, repo.Workflows, "publish.yml")
		t.Run(repo.Name, func(t *testing.T) {
			if wf.If != "github.event_name == 'push' && github.ref_type == 'tag'" ||
				!reflect.DeepEqual(wf.Needs, []string{"go-test"}) {
				t.Errorf("publish gate: if = %q, needs = %v", wf.If, wf.Needs)
			}
			if len(wf.Secrets) != 0 || len(wf.Params) != 0 {
				t.Errorf("unexpected publish secrets or inputs: %v, %v", wf.Secrets, wf.Params)
			}
			want := map[string]string{"contents": "write", "id-token": "write", "attestations": "write"}
			if !reflect.DeepEqual(wf.Permissions, want) {
				t.Errorf("publish permissions = %v, want %v", wf.Permissions, want)
			}
		})
	}
	for name := range libraries {
		t.Errorf("%s missing from repos-config.yaml", name)
	}
}

// TestConfiguredPipelinesGate checks that every configured pipeline actually
// stages something. Grouping workflows without a needs edge changes nothing
// that matters: GitHub's concurrency limit counts jobs, not workflow runs, so
// N wrappers and one file with N parallel jobs cost the same. The gain comes
// only from a dependency that keeps the expensive jobs from starting.
func TestConfiguredPipelinesGate(t *testing.T) {
	cfg := loadRealConfig(t)

	for _, repo := range cfg.Repositories {
		_, pipelines := groupPipelines(repo.Workflows)
		for _, members := range pipelines {
			gated := false
			for _, wf := range members {
				if len(wf.Needs) > 0 {
					gated = true
					break
				}
			}
			if !gated {
				t.Errorf(
					"%s pipeline %s has no needs edge; grouping without one "+
						"costs the same runners and gains no fail-fast, so "+
						"leave those entries as separate wrappers",
					repo.Name,
					members[0].Pipeline,
				)
			}
		}
	}
}

func TestConfiguredPipelinePathFiltersMatch(t *testing.T) {
	cfg := loadRealConfig(t)
	for _, repo := range cfg.Repositories {
		_, pipelines := groupPipelines(repo.Workflows)
		for _, members := range pipelines {
			if err := validatePipelinePathFilters(members); err != nil {
				t.Errorf("%s pipeline %s path filters: %v", repo.Name, members[0].Pipeline, err)
			}
		}
	}
}

func TestConfiguredSharedWorkflowRefs(t *testing.T) {
	sharedFile := regexp.MustCompile(`^reuseable-[a-z0-9-]+\.yml$`)
	adderCalls := map[string]string{
		"conventional-commits.yml": "reuseable-conventional-commits.yml",
		"go-test.yml":              "reuseable-go-ci.yml",
		"ci-docker.yml":            "reuseable-ci-docker-multiarch.yml",
		"publish.yml":              "reuseable-publish-desktop.yml",
		"release-fanout.yml":       "reuseable-release-dispatch.yml",
		"test-macos-release.yml":   "reuseable-test-macos-release.yml",
	}
	data, err := os.ReadFile("../repos-config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var source Config
	if err := yaml.Unmarshal(data, &source); err != nil {
		t.Fatal(err)
	}
	if source.ReleaseFanoutDispatchRef != privilegedWorkflowSHA {
		t.Fatal("generated dispatchers must use the reviewed shared-actions revision")
	}
	dockerRepos := make(map[string]bool)
	for _, repo := range source.Repositories {
		if !strings.HasPrefix(repo.Profile, "docker-") {
			continue
		}
		dockerRepos[repo.Name] = true
	}
	if len(dockerRepos) == 0 {
		t.Fatal("no Docker profile repositories found")
	}
	cfg := loadRealConfig(t)
	t.Setenv("GITHUB_REPOSITORY", "blinklabs-io/actions")
	t.Setenv("GITHUB_REF", "refs/heads/main")
	if err := resolvePinnedWorkflowRefs(&cfg, func(string) (string, []byte, error) {
		return strings.Repeat("a", 40), []byte(callableWorkflowYAML), nil
	}); err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, repo := range cfg.Repositories {
		if repo.Name == "blinklabs-io/dingo" && !repo.SyncPaused {
			t.Error("Dingo must remain paused until its callers can migrate")
		}
		var dockerCalls map[string]string
		if dockerRepos[repo.Name] {
			dockerCalls = map[string]string{
				"conventional-commits.yml": "reuseable-conventional-commits.yml",
				"ci-docker.yml":            "reuseable-ci-docker-multiarch.yml",
				"publish.yml":              "reuseable-publish-docker-multiarch.yml",
			}
			if len(repo.ReleaseFanout) > 0 {
				dockerCalls["release-fanout.yml"] = "reuseable-release-dispatch.yml"
			}
			if repo.Name == "blinklabs-io/docker-cardano-configs" {
				dockerCalls["check-guardrails.yml"] = "reuseable-repo-check.yml"
			}
		}
		for _, wf := range repo.Workflows {
			if dockerCalls != nil {
				file, expected := dockerCalls[wf.DestinationFile]
				want := wantSharedWorkflow(repo.Name, file, wf.DestinationFile)
				if !expected || wf.ReusableWorkflow != want {
					t.Errorf("%s %s must use the shared Docker workflow %q, got %q", repo.Name, wf.DestinationFile, want, wf.ReusableWorkflow)
				}
				delete(dockerCalls, wf.DestinationFile)
			}
			if repo.Name == "blinklabs-io/adder" {
				file, expected := adderCalls[wf.DestinationFile]
				want := wantSharedWorkflow(repo.Name, file, wf.DestinationFile)
				if !expected || wf.ReusableWorkflow != want {
					t.Errorf("Adder %s must use the shared workflow %q, got %q", wf.DestinationFile, want, wf.ReusableWorkflow)
				}
				delete(adderCalls, wf.DestinationFile)
			}
			// Only the workflow repository tests its local pull request revision.
			file, _, _ := strings.Cut(strings.TrimPrefix(wf.ReusableWorkflow, sharedWorkflowPrefix), "@")
			if repo.Name == "blinklabs-io/shared-actions" && wf.DestinationFile == "conventional-commits.yml" {
				file = "reuseable-conventional-commits.yml"
			}
			if file == "reuseable-publish-docker-multiarch.yml" {
				// The current publisher skips scheduled events, so only the earlier pin can run weekly builds.
				schedule, scheduled := wf.Triggers["schedule"]
				if repo.Name == "blinklabs-io/docker-openvpn" {
					if !reflect.DeepEqual(schedule, []any{map[string]any{"cron": "0 0 * * 1"}}) {
						t.Errorf("docker-openvpn weekly rebuild schedule = %v", schedule)
					}
				} else if scheduled {
					t.Errorf("%s uses a publisher that skips scheduled builds", repo.Name)
				}
			}
			if !sharedFile.MatchString(file) || wf.ReusableWorkflow != wantSharedWorkflow(repo.Name, file, wf.DestinationFile) || wf.PinToLatestChange {
				t.Errorf("%s %s has unexpected workflow reference %q", repo.Name, wf.DestinationFile, wf.ReusableWorkflow)
			}
			found++
		}
		if len(dockerCalls) != 0 {
			t.Errorf("%s is missing expected public Docker workflow calls: %v", repo.Name, dockerCalls)
		}
	}
	if len(adderCalls) != 0 {
		t.Errorf("Adder is missing expected public workflow calls: %v", adderCalls)
	}
	if found == 0 {
		t.Fatal("no Actions reusable workflows found in config")
	}
}

func TestMigratedWorkflowsUseSharedEntryPoints(t *testing.T) {
	wantCalls := map[string]map[string]string{
		"blinklabs-io/gompact": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"go-test.yml":              "reuseable-go-ci.yml",
			"publish.yml":              "reuseable-go-library-release.yml",
		},
		"blinklabs-io/tx-submit-api": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"go-test.yml":              "reuseable-go-ci.yml",
			"ci-docker.yml":            "reuseable-ci-docker-multiarch.yml",
			"publish.yml":              "reuseable-publish.yml",
			"release-fanout.yml":       "reuseable-release-dispatch.yml",
		},
		"blinklabs-io/tx-submit-api-mirror": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"go-test.yml":              "reuseable-go-ci.yml",
			"ci-docker.yml":            "reuseable-ci-docker-multiarch.yml",
			"publish.yml":              "reuseable-publish.yml",
			"release-fanout.yml":       "reuseable-release-dispatch.yml",
		},
		"blinklabs-io/txtop": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"go-test.yml":              "reuseable-go-ci.yml",
			"ci-docker.yml":            "reuseable-ci-docker-multiarch.yml",
			"publish.yml":              "reuseable-publish.yml",
		},
		"blinklabs-io/cardano-txpump": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"go-test.yml":              "reuseable-go-ci.yml",
			"ci-docker.yml":            "reuseable-ci-docker-multiarch.yml",
			"publish.yml":              "reuseable-publish.yml",
		},
		"blinklabs-io/shai": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"go-test.yml":              "reuseable-go-ci.yml",
			"ci-docker.yml":            "reuseable-ci-docker-multiarch.yml",
			"publish.yml":              "reuseable-publish.yml",
		},
		"blinklabs-io/plutigo": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"go-test.yml":              "reuseable-go-ci.yml",
			"publish.yml":              "reuseable-go-library-release.yml",
		},
		"blinklabs-io/gouroboros": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"go-test.yml":              "reuseable-go-ci.yml",
			"publish.yml":              "reuseable-go-library-release.yml",
		},
		"blinklabs-io/ouroboros-mock": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"go-test.yml":              "reuseable-go-ci.yml",
			"publish.yml":              "reuseable-go-library-release.yml",
		},
		"blinklabs-io/bark": {
			"go-test.yml":              "reuseable-go-ci.yml",
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"govulncheck.yml":          "reuseable-govulncheck.yml",
		},
		"blinklabs-io/cardano-models": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"go-test.yml":              "reuseable-go-ci.yml",
			"publish.yml":              "reuseable-go-library-release.yml",
		},
		"blinklabs-io/merkle-patricia-forestry": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"go-test.yml":              "reuseable-go-ci.yml",
			"publish.yml":              "reuseable-go-library-release.yml",
		},
		"blinklabs-io/dmq-lib": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"go-test.yml":              "reuseable-go-ci.yml",
			"publish.yml":              "reuseable-go-module-release.yml",
		},
		"blinklabs-io/handshake-node": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"ci-docker.yml":            "reuseable-ci-docker-multiarch.yml",
		},
		"blinklabs-io/handshake-prometheus-exporter": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"ci-docker.yml":            "reuseable-ci-docker-multiarch.yml",
		},
		"blinklabs-io/go-scls": {
			"ci-docker.yml":            "reuseable-ci-docker-multiarch.yml",
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"go-test.yml":              "reuseable-go-ci.yml",
			"go-test-cmd-scls.yml":     "reuseable-go-ci.yml",
			"publish.yml":              "reuseable-publish.yml",
		},
		"blinklabs-io/dns-cli": {
			"go-test.yml":              "reuseable-go-ci.yml",
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
		},
		"blinklabs-io/buidler-fest-2024-workshop": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"go-test.yml":              "reuseable-go-ci.yml",
		},
		"blinklabs-io/docker-wireguard": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"ci-docker.yml":            "reuseable-ci-docker-multiarch.yml",
			"go.yml":                   "reuseable-go-ci.yml",
			"publish.yml":              "reuseable-publish.yml",
		},
		"blinklabs-io/adder-mobile": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"pr.yml":                   "reuseable-flutter.yml",
			"publish.yml":              "reuseable-flutter.yml",
		},
		"blinklabs-io/bursa": {
			"ci-docker.yml":              "reuseable-ci-docker-multiarch.yml",
			"go-test-openapi.yml":        "reuseable-go-ci.yml",
			"go-test.yml":                "reuseable-go-ci.yml",
			"conventional-commits.yml":   "reuseable-conventional-commits.yml",
			"test-macos-release.yml":     "reuseable-test-macos-release.yml",
			"test-macos-cli-release.yml": "reuseable-test-macos-release.yml",
		},
		"blinklabs-io/cardano-compose-stacks": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"check-versions.yml":       "reuseable-check-versions.yml",
			"antithesis-go-test.yml":   "reuseable-go-ci.yml",
			"archive-demo-go-test.yml": "reuseable-go-ci.yml",
		},
		"blinklabs-io/cardano-up": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"go-test.yml":              "reuseable-go-ci.yml",
			"ci-docker.yml":            "reuseable-ci-docker-multiarch.yml",
			"publish.yml":              "reuseable-publish.yml",
			"release-fanout.yml":       "reuseable-release-dispatch.yml",
		},
		"blinklabs-io/cardano-up-packages": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"package-validate.yml":     "reuseable-package-validate.yml",
			"check-versions.yml":       "reuseable-check-versions-packages.yml",
		},
		"blinklabs-io/go-bip39": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"go-test.yml":              "reuseable-go-ci.yml",
			"publish.yml":              "reuseable-go-library-release.yml",
		},
		"blinklabs-io/cardano-mithril-stm": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"go-test.yml":              "reuseable-go-ci.yml",
			"publish.yml":              "reuseable-go-library-release.yml",
		},
		"blinklabs-io/cdnsd": {
			"go-test.yml":              "reuseable-go-ci.yml",
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"govulncheck.yml":          "reuseable-govulncheck.yml",
			"ci-docker.yml":            "reuseable-ci-docker-multiarch.yml",
			"publish.yml":              "reuseable-publish.yml",
			"release-fanout.yml":       "reuseable-release-dispatch.yml",
		},
		"blinklabs-io/bluefin": {
			"ci-docker.yml":            "reuseable-ci-docker-multiarch.yml",
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"ci.yml":                   "reuseable-go-ci.yml",
		},
		"blinklabs-io/nview": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"go-test.yml":              "reuseable-go-ci.yml",
			"ci-docker.yml":            "reuseable-ci-docker-multiarch.yml",
			"publish.yml":              "reuseable-publish.yml",
		},
		"blinklabs-io/vpn-indexer": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"go-test.yml":              "reuseable-go-ci.yml",
			"publish.yml":              "reuseable-publish.yml",
			"ci-docker.yml":            "reuseable-ci-docker-multiarch.yml",
		},
		"blinklabs-io/dingo": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"release-fanout.yml":       "reuseable-release-dispatch.yml",
		},
		"blinklabs-io/dingoctl": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"go-test.yml":              "reuseable-go-ci.yml",
			"govulncheck.yml":          "reuseable-govulncheck.yml",
		},
		"blinklabs-io/helm-charts": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"publish-helm-charts.yml":  "reuseable-helm-publish.yml",
		},
		"blinklabs-io/buidler-fest-2026-signup": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"go-test.yml":              "reuseable-go-ci.yml",
			"publish.yml":              "reuseable-publish.yml",
		},
		"blinklabs-io/actions": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
		},
		"blinklabs-io/docker-template": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
		},
		"blinklabs-io/dingo-operator": {
			"ci-docker.yml":            "reuseable-ci-docker-multiarch.yml",
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"go-test.yml":              "reuseable-go-ci.yml",
			"publish.yml":              "reuseable-publish.yml",
		},
	}
	data, err := os.ReadFile("../repos-config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	profileCalls := map[string]map[string]string{
		"go-ci-standard": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"go-test.yml":              "reuseable-go-ci.yml",
		},
		"helm-charts-standard": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"publish-helm-charts.yml":  "reuseable-helm-publish.yml",
		},
		"go-ci-verified": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"go-test.yml":              "reuseable-go-ci.yml",
			"publish.yml":              "reuseable-publish.yml",
		},
		"go-ci-race-nilaway": {
			"conventional-commits.yml": "reuseable-conventional-commits.yml",
			"go-test.yml":              "reuseable-go-ci.yml",
			"publish.yml":              "reuseable-publish.yml",
		},
	}
	for name, calls := range profileCalls {
		for _, wf := range cfg.Profiles[name].Workflows {
			file, expected := calls[wf.DestinationFile]
			want := wantSharedWorkflow("", file, wf.DestinationFile)
			if !expected || wf.ReusableWorkflow != want || wf.PinToLatestChange {
				t.Errorf("%s %s must use the shared workflow %q, got %q", name, wf.DestinationFile, want, wf.ReusableWorkflow)
			}
			delete(calls, wf.DestinationFile)
		}
		if len(calls) != 0 {
			t.Errorf("%s is missing public workflow calls: %v", name, calls)
		}
	}
	if err := expandProfiles(&cfg); err != nil {
		t.Fatal(err)
	}
	for _, repo := range cfg.Repositories {
		calls, migrated := wantCalls[repo.Name]
		if !migrated {
			continue
		}
		delete(wantCalls, repo.Name)
		for _, wf := range repo.Workflows {
			file, expected := calls[wf.DestinationFile]
			if repo.Name == "blinklabs-io/adder-mobile" && wf.DestinationFile == "publish.yml" {
				tmpl, err := newWorkflowTemplate(t)
				if err != nil {
					t.Fatal(err)
				}
				body, err := renderWorkflow(tmpl, wf)
				if err != nil {
					t.Fatal(err)
				}
				var rendered struct {
					Jobs map[string]struct {
						With map[string]interface{} `yaml:"with"`
					} `yaml:"jobs"`
				}
				if err := yaml.Unmarshal(body, &rendered); err != nil {
					t.Fatal(err)
				}
				inputs := rendered.Jobs["orchestrate"].With
				version, ok := inputs["java-version"].(string)
				if !ok || version != "17" || inputs["build-apk"] != true || inputs["flutter-version"] != "3.22.0" {
					t.Errorf("Adder Mobile APK must select Java 17 as a string and retain its Flutter SDK and APK build: %v", inputs)
				}
			}
			want := wantSharedWorkflow(repo.Name, file, wf.DestinationFile)
			if !expected || wf.ReusableWorkflow != want || wf.PinToLatestChange {
				t.Errorf("%s %s must use the shared workflow %q, got %q", repo.Name, wf.DestinationFile, want, wf.ReusableWorkflow)
			}
			delete(calls, wf.DestinationFile)
		}
		if len(calls) != 0 {
			t.Errorf("%s is missing expected public workflow calls: %v", repo.Name, calls)
		}
	}
	if len(wantCalls) != 0 {
		t.Errorf("migrated repositories missing from config: %v", wantCalls)
	}
}

func TestReleaseDispatchersUseReviewedContract(t *testing.T) {
	data, err := os.ReadFile("../repos-config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var source Config
	if err := yaml.Unmarshal(data, &source); err != nil {
		t.Fatal(err)
	}
	isDispatcher := func(wf WorkflowConfig) bool {
		return wf.DestinationFile == fanoutWorkflowFile || strings.Contains(wf.ReusableWorkflow, "/reuseable-release-dispatch.yml@")
	}
	declared := map[string]bool{}
	for _, repo := range source.Repositories {
		if !repo.SyncPaused {
			for _, group := range [][]WorkflowConfig{repo.Workflows, repo.AdditionalWorkflows, source.Profiles[repo.Profile].Workflows} {
				if slices.ContainsFunc(group, isDispatcher) {
					t.Errorf("%s must derive its dispatcher from release targets", repo.Name)
				}
			}
		}
		if len(repo.ReleaseFanout) > 0 {
			declared[repo.Name] = true
		}
	}
	// Existing downstream consumers depend on these four service publishers.
	for _, name := range []string{"tx-submit-api", "tx-submit-api-mirror", "cardano-up", "cdnsd"} {
		if !declared["blinklabs-io/"+name] {
			t.Errorf("%s is missing its release targets", name)
		}
	}
	wt, err := newWorkflowTemplate(t)
	if err != nil {
		t.Fatal(err)
	}
	pt := newPipelineTemplate(t)
	for _, repo := range loadRealConfig(t).Repositories {
		if !declared[repo.Name] {
			for _, wf := range repo.Workflows {
				if isDispatcher(wf) {
					t.Errorf("%s received a dispatcher without downstream targets", repo.Name)
				}
			}
			continue
		}
		delete(declared, repo.Name)
		publishers := map[string]bool{}
		if repo.Name == "blinklabs-io/dingo" {
			// Dingo maintains publish.yml outside the generated configuration.
			publishers["publish"] = true
		}
		addPublisher := func(body []byte, err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
			var rendered struct {
				Name string `yaml:"name"`
			}
			if err := yaml.Unmarshal(body, &rendered); err != nil {
				t.Fatal(err)
			}
			if rendered.Name == "" {
				t.Fatal("rendered publisher has no workflow name")
			}
			publishers[rendered.Name] = true
		}
		standalone, pipelines := groupPipelines(repo.Workflows)
		for _, wf := range standalone {
			if strings.Contains(wf.ReusableWorkflow, "/reuseable-publish") {
				addPublisher(renderWorkflow(wt, wf))
			}
		}
		for _, members := range pipelines {
			for _, wf := range members {
				if strings.Contains(wf.ReusableWorkflow, "/reuseable-publish") {
					addPublisher(renderPipeline(pt, members))
					break
				}
			}
		}
		if len(publishers) == 0 {
			t.Fatalf("%s dispatcher has no rendered publisher", repo.Name)
		}
		var names []string
		for name := range publishers {
			names = append(names, name)
		}
		sort.Strings(names)
		var workflowNames []interface{}
		for _, name := range names {
			workflowNames = append(workflowNames, name)
		}
		wantTriggers := map[string]interface{}{
			"workflow_run": map[string]interface{}{
				"workflows": workflowNames,
				"types":     []interface{}{"completed"},
			},
		}
		found := false
		for _, wf := range repo.Workflows {
			if !isDispatcher(wf) {
				continue
			}
			if found {
				t.Errorf("%s has more than one dispatcher", repo.Name)
			}
			found = true
			want := wantSharedWorkflow(repo.Name, "reuseable-release-dispatch.yml", wf.DestinationFile)
			if wf.ReusableWorkflow != want || wf.PinToLatestChange {
				t.Errorf("%s %s must use the shared dispatcher %q, got %q", repo.Name, wf.DestinationFile, want, wf.ReusableWorkflow)
			}
			if !reflect.DeepEqual(wf.Secrets, map[string]string{"token": "ORG_PROJECT_PAT"}) {
				t.Errorf("%s %s must map only token to ORG_PROJECT_PAT", repo.Name, wf.DestinationFile)
			}
			if !reflect.DeepEqual(wf.Permissions, map[string]string{"contents": "read"}) {
				t.Errorf("%s %s must grant only contents: read", repo.Name, wf.DestinationFile)
			}
			body, err := renderWorkflow(wt, wf)
			if err != nil {
				t.Fatal(err)
			}
			var rendered struct {
				On map[string]interface{} `yaml:"on"`
			}
			if err := yaml.Unmarshal(body, &rendered); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(rendered.On, wantTriggers) {
				t.Errorf("%s %s has triggers %v, want %v", repo.Name, wf.DestinationFile, rendered.On, wantTriggers)
			}
		}
		if !found {
			t.Errorf("%s is missing its release dispatcher", repo.Name)
		}
	}
	if len(declared) != 0 {
		t.Errorf("dispatcher repositories missing from expanded config: %v", declared)
	}
}

func TestConfiguredCustomPublishBuildsUseMatrixTarget(t *testing.T) {
	cfg := loadRealConfig(t)
	for _, repo := range cfg.Repositories {
		for _, wf := range repo.Workflows {
			command := wf.Params["binary-build-command"]
			if command == "" {
				continue
			}
			if !strings.Contains(command, `GOOS="$MATRIX_OS" GOARCH="$MATRIX_ARCH" go build`) {
				t.Errorf("%s %s custom binary build does not use the matrix target", repo.Name, wf.DestinationFile)
			}
		}
	}
}

// TestConfiguredPipelinesSupersedeTheirWrappers checks that every entry folded
// into a pipeline is listed for removal. A wrapper left in a repository keeps
// matching the same events and keeps starting its own run, so a half-applied
// migration raises fan-out rather than lowering it.
func TestConfiguredPipelinesSupersedeTheirWrappers(t *testing.T) {
	cfg := loadRealConfig(t)

	for _, repo := range cfg.Repositories {
		_, pipelines := groupPipelines(repo.Workflows)
		for _, members := range pipelines {
			superseded := make(map[string]bool)
			for _, path := range supersededWorkflowPaths(members, repo.Workflows) {
				superseded[path] = true
			}
			for _, wf := range members {
				path := ".github/workflows/" + wf.DestinationFile
				if wf.DestinationFile == wf.Pipeline {
					continue // replaced in place, not superseded
				}
				if !superseded[path] {
					t.Errorf(
						"%s: %s was folded into %s but is not scheduled for removal",
						repo.Name,
						wf.DestinationFile,
						wf.Pipeline,
					)
				}
			}
		}
	}
}

func TestStandardProfileConventionalCommitsRevision(t *testing.T) {
	const want = sharedWorkflowPrefix + "reuseable-conventional-commits.yml@main"
	data, err := os.ReadFile("../repos-config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var source Config
	if err := yaml.Unmarshal(data, &source); err != nil {
		t.Fatal(err)
	}
	pending := make(map[string]bool)
	for _, repo := range source.Repositories {
		if repo.Profile == "repository-standard" {
			pending[repo.Name] = true
		}
	}
	if len(pending) == 0 {
		t.Fatal("no standard profile repositories found")
	}
	for _, repo := range loadRealConfig(t).Repositories {
		if !pending[repo.Name] {
			continue
		}
		for _, workflow := range repo.Workflows {
			if workflow.DestinationFile != "conventional-commits.yml" {
				continue
			}
			if workflow.ReusableWorkflow != want || workflow.PinToLatestChange {
				t.Errorf("%s must use the standard profile workflow %q without dynamic pinning, got %q (pin_to_latest_change: %t)", repo.Name, want, workflow.ReusableWorkflow, workflow.PinToLatestChange)
			}
			delete(pending, repo.Name)
		}
	}
	for name := range pending {
		t.Errorf("%s has no standard profile Conventional Commits caller", name)
	}
}

func TestConfiguredConventionalCommitsPermissions(t *testing.T) {
	cfg := loadRealConfig(t)
	t.Setenv("GITHUB_REPOSITORY", "blinklabs-io/actions")
	t.Setenv("GITHUB_REF", "refs/heads/main")
	if err := resolvePinnedWorkflowRefs(&cfg, func(string) (string, []byte, error) {
		return strings.Repeat("a", 40), []byte(callableWorkflowYAML), nil
	}); err != nil {
		t.Fatal(err)
	}
	wrapperTmpl, err := buildWorkflowTemplate("../templates/workflow.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	pipelineTmpl := newPipelineTemplate(t)

	check := func(repo string, workflow WorkflowConfig, workflows []WorkflowConfig) {
		t.Helper()
		path, ref, ok := strings.Cut(workflow.ReusableWorkflow, "@")
		localSelfTest := repo == "blinklabs-io/shared-actions" && workflow.ReusableWorkflow == "./.github/workflows/reuseable-conventional-commits.yml"
		if !localSelfTest && (!ok || ref == "" || (path != "blinklabs-io/actions/.github/workflows/reuseable-conventional-commits.yml" && path != "blinklabs-io/shared-actions/.github/workflows/reuseable-conventional-commits.yml")) {
			t.Errorf("%s: unexpected conventional commits workflow %q", repo, workflow.ReusableWorkflow)
			return
		}
		var out []byte
		var err error
		jobID := "orchestrate"
		if workflow.Pipeline == "" {
			out, err = renderWorkflow(wrapperTmpl, workflow)
		} else {
			_, pipelines := groupPipelines(workflows)
			for _, members := range pipelines {
				if members[0].Pipeline == workflow.Pipeline {
					out, err = renderPipeline(pipelineTmpl, members)
					break
				}
			}
			jobID = workflow.jobID()
		}
		if err != nil || len(out) == 0 {
			t.Errorf("%s: render caller: %v", repo, err)
			return
		}
		var rendered struct {
			Permissions map[string]string `yaml:"permissions"`
			Jobs        map[string]struct {
				Uses        string            `yaml:"uses"`
				Permissions map[string]string `yaml:"permissions"`
			} `yaml:"jobs"`
		}
		if err := yaml.Unmarshal(out, &rendered); err != nil {
			t.Errorf("%s: parse rendered caller: %v", repo, err)
			return
		}
		job, ok := rendered.Jobs[jobID]
		if !ok || job.Uses != workflow.ReusableWorkflow {
			t.Errorf("%s: caller lost reusable workflow reference", repo)
		}
		permissions := rendered.Permissions
		if workflow.Pipeline != "" {
			permissions = job.Permissions
		} else if job.Permissions != nil {
			t.Errorf("%s: unexpected job-level permissions: %v", repo, job.Permissions)
		}
		if len(permissions) != 1 || permissions["contents"] != "read" {
			t.Errorf("%s: caller permissions = %v, want contents: read only", repo, permissions)
		}
	}

	checked := 0
	for _, repo := range cfg.Repositories {
		for _, workflow := range repo.Workflows {
			if workflow.DestinationFile != "conventional-commits.yml" {
				continue
			}
			checked++
			check(repo.Name, workflow, repo.Workflows)
		}
	}
	if checked == 0 {
		t.Fatal("no conventional commits callers checked")
	}

	// Exercise the pipeline path even while all configured callers are standalone.
	workflow := WorkflowConfig{
		DestinationFile:  "conventional-commits.yml",
		Pipeline:         "ci.yml",
		ReusableWorkflow: "blinklabs-io/actions/.github/workflows/reuseable-conventional-commits.yml@main",
		Triggers:         map[string]interface{}{"pull_request": nil},
		Permissions:      map[string]string{"contents": "read"},
	}
	check("pipeline fixture", workflow, []WorkflowConfig{workflow})
}
