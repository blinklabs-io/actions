package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"text/template"

	"github.com/google/go-github/v60/github"
	"gopkg.in/yaml.v3"
)

// ---------------------------------------------------------------------------
// Configuration types
// ---------------------------------------------------------------------------

type Config struct {
	GitHubFree            bool                  `yaml:"github_free"`
	Profiles              map[string]Profile    `yaml:"profiles"`
	Discovery             Discovery             `yaml:"discovery"`
	Repositories          []RepoConfig          `yaml:"repositories"`
	ExternalReleaseFanout []ReleaseFanoutSource `yaml:"external_release_fanout"`

	// ReleaseFanoutDispatchRef pins automatically injected dispatch wrappers
	// to a shared-actions commit. Empty disables injection, not workflow entries
	// configured directly or through a profile.
	ReleaseFanoutDispatchRef string `yaml:"release_fanout_dispatch_ref"`
}

// ReleaseFanoutSource declares an upstream release source that should not be
// managed by the governance engine but can update downstream repositories.
type ReleaseFanoutSource struct {
	Repo          string         `yaml:"repo"`
	ReleaseFanout []FanoutTarget `yaml:"targets"`
}

// Discovery configures optional org-wide repository auto-discovery. When
// disabled (the default), the engine manages exactly the repositories listed in
// repos-config.yaml. When enabled, the engine additionally enumerates the
// organization's repositories and manages any that contain a profile marker
// file, so a new repository created from a template is picked up automatically
// without editing repos-config.yaml.
type Discovery struct {
	// Enabled turns auto-discovery on. Absent/false preserves the original
	// config-only behavior exactly.
	Enabled bool `yaml:"enabled"`
	// Organization is the GitHub org to scan (e.g. blinklabs-io).
	Organization string `yaml:"organization"`
	// MarkerPath is the in-repo path of the profile marker file. Defaults to
	// .blinklabs/profile.yml when empty.
	MarkerPath string `yaml:"marker_path"`
	// Topic, when set, restricts discovery to repositories carrying this GitHub
	// topic. Empty means every non-archived repository is considered.
	Topic string `yaml:"topic"`
}

// RepoMarker is the schema of the in-repository profile marker file. It carries
// the same profile/vars/overrides a repository would otherwise declare inline in
// repos-config.yaml, minus the repository name (which is derived from the repo
// the marker was found in).
type RepoMarker struct {
	Profile   string                      `yaml:"profile"`
	Vars      map[string]string           `yaml:"vars"`
	Overrides map[string]WorkflowOverride `yaml:"overrides"`
}

// defaultMarkerPath is used when Discovery.MarkerPath is empty.
const defaultMarkerPath = ".blinklabs/profile.yml"

// Profile is a reusable template for a class of repositories. A repository that
// references a profile inherits its settings, collaborators, branch protection,
// workflows, and Dependabot manifest, supplying only per-repo values via `vars`
// (and, for genuinely special cases, `overrides`).
type Profile struct {
	Settings         RepoSettings       `yaml:"settings"`
	Collaborators    []Collaborator     `yaml:"collaborators"`
	Teams            []TeamGrant        `yaml:"teams"`
	BranchProtection []BranchProtection `yaml:"branch_protection"`
	Workflows        []WorkflowConfig   `yaml:"workflows"`
	Dependabot       string             `yaml:"dependabot"`
}

// WorkflowOverride patches a single profile workflow for one repository. Only
// the fields that differ from the profile need to be set: triggers, matrix,
// and secrets replace the profile value wholesale, while permissions and params
// are merged into (and may override individual keys of) the profile's values.
// Concurrency is a workflow's `concurrency:` block. Group and CancelInProgress
// are emitted verbatim, so both may be GitHub Actions expressions.
type Concurrency struct {
	Group            string `yaml:"group"`
	CancelInProgress string `yaml:"cancel_in_progress"`
}

type WorkflowOverride struct {
	If          *string                `yaml:"if"`
	Triggers    map[string]interface{} `yaml:"triggers"`
	Matrix      map[string]interface{} `yaml:"matrix"`
	Permissions map[string]string      `yaml:"permissions"`
	Params      map[string]string      `yaml:"params"`
	Secrets     map[string]string      `yaml:"secrets"`
	Concurrency *Concurrency           `yaml:"concurrency"`
}

type RepoConfig struct {
	skipPrivateBranchProtection bool
	Name                        string `yaml:"name"`
	SyncPaused                  bool   `yaml:"sync_paused"`
	Profile                     string `yaml:"profile"`
	// Private controls creation only; an existing repository's visibility is unchanged.
	Private *bool `yaml:"private"`
	// ArchiveOnRemoval arms archival only after this configuration has been applied.
	ArchiveOnRemoval bool `yaml:"archive_on_removal"`
	// Dependabot is the complete manifest written to .github/dependabot.yml.
	Dependabot string `yaml:"dependabot"`
	// Vars supplies the per-repo values substituted into ${var} placeholders in
	// the referenced profile's workflow params.
	Vars map[string]string `yaml:"vars"`
	// Overrides patches individual profile workflows, keyed by destination_file.
	Overrides        map[string]WorkflowOverride `yaml:"overrides"`
	Settings         RepoSettings                `yaml:"settings"`
	Collaborators    []Collaborator              `yaml:"collaborators"`
	Teams            []TeamGrant                 `yaml:"teams"`
	BranchProtection []BranchProtection          `yaml:"branch_protection"`
	Workflows        []WorkflowConfig            `yaml:"workflows"`
	// ManagedConfigs are JSON objects written under .github/governance/.
	ManagedConfigs map[string]string `yaml:"managed_configs"`
	// AdditionalWorkflows extends a profile without replacing its shared workflows.
	AdditionalWorkflows []WorkflowConfig `yaml:"additional_workflows"`
	// ReleaseFanout lists downstream repositories that pin this repository's
	// released version; see fanout.go.
	ReleaseFanout []FanoutTarget `yaml:"release_fanout"`
}

// RepoSettings uses pointers to distinguish omitted fields from explicit false or empty values.
type RepoSettings struct {
	Description              *string `yaml:"description" json:"description,omitempty"`
	Homepage                 *string `yaml:"homepage" json:"homepage,omitempty"`
	DefaultBranch            *string `yaml:"default_branch" json:"default_branch,omitempty"`
	HasIssues                *bool   `yaml:"has_issues" json:"has_issues,omitempty"`
	HasProjects              *bool   `yaml:"has_projects" json:"has_projects,omitempty"`
	HasWiki                  *bool   `yaml:"has_wiki" json:"has_wiki,omitempty"`
	DeleteBranchOnMerge      *bool   `yaml:"delete_branch_on_merge" json:"delete_branch_on_merge,omitempty"`
	AllowMergeCommit         *bool   `yaml:"allow_merge_commit" json:"allow_merge_commit,omitempty"`
	AllowSquashMerge         *bool   `yaml:"allow_squash_merge" json:"allow_squash_merge,omitempty"`
	AllowRebaseMerge         *bool   `yaml:"allow_rebase_merge" json:"allow_rebase_merge,omitempty"`
	AllowAutoMerge           *bool   `yaml:"allow_auto_merge" json:"allow_auto_merge,omitempty"`
	AllowUpdateBranch        *bool   `yaml:"allow_update_branch" json:"allow_update_branch,omitempty"`
	WebCommitSignoffRequired *bool   `yaml:"web_commit_signoff_required" json:"web_commit_signoff_required,omitempty"`
	SquashMergeCommitTitle   *string `yaml:"squash_merge_commit_title" json:"squash_merge_commit_title,omitempty"`
	SquashMergeCommitMessage *string `yaml:"squash_merge_commit_message" json:"squash_merge_commit_message,omitempty"`
	MergeCommitTitle         *string `yaml:"merge_commit_title" json:"merge_commit_title,omitempty"`
	MergeCommitMessage       *string `yaml:"merge_commit_message" json:"merge_commit_message,omitempty"`
}

// TeamGrant manages a repository grant without changing team membership.
type TeamGrant struct {
	Slug       string `yaml:"slug"`
	Permission string `yaml:"permission"`
}

type Collaborator struct {
	Username   string `yaml:"username"`
	Permission string `yaml:"permission"`
}

type BranchProtection struct {
	Branch                         string   `yaml:"branch"`
	RequiredStatusChecks           []string `yaml:"required_status_checks"`
	RequireUpToDate                bool     `yaml:"require_up_to_date"`
	BypassPullRequest              bool     `yaml:"bypass_pull_request"`
	BypassActorsUsers              []string `yaml:"bypass_actors_users"`
	BypassActorsTeams              []string `yaml:"bypass_actors_teams"`
	BypassActorsApps               []string `yaml:"bypass_actors_apps"`
	RequiredApprovingReviewCount   int      `yaml:"required_approving_review_count"`
	DismissStaleReviews            bool     `yaml:"dismiss_stale_reviews"`
	RequireCodeOwnerReviews        bool     `yaml:"require_code_owner_reviews"`
	EnforceAdmins                  bool     `yaml:"enforce_admins"`
	RequireLinearHistory           bool     `yaml:"require_linear_history"`
	RequiredConversationResolution bool     `yaml:"required_conversation_resolution"`
	AllowForcePushes               bool     `yaml:"allow_force_pushes"`
	AllowDeletions                 bool     `yaml:"allow_deletions"`
	LockBranch                     bool     `yaml:"lock_branch"`
}

type WorkflowConfig struct {
	DestinationFile string `yaml:"destination_file"`
	// Supersedes names workflow wrappers removed atomically with this entry.
	Supersedes       []string `yaml:"supersedes"`
	WorkflowName     string   `yaml:"workflow_name"`
	ReusableWorkflow string   `yaml:"reusable_workflow"`
	// PinToLatestChange renders the last commit that changed this Actions
	// workflow. The generated caller retains a full SHA without pin churn.
	PinToLatestChange bool                   `yaml:"pin_to_latest_change"`
	Triggers          map[string]interface{} `yaml:"triggers"`
	Matrix            map[string]interface{} `yaml:"matrix"`
	Permissions       map[string]string      `yaml:"permissions"`
	Params            map[string]string      `yaml:"params"`
	Secrets           map[string]string      `yaml:"secrets"`

	// Concurrency is the workflow's `concurrency:` block. A pull-request
	// workflow sets it so a new push cancels the run for the commit it
	// replaced instead of queueing both. In a pipeline the combined workflow has
	// one block, so exactly one member declares it.
	Concurrency *Concurrency `yaml:"concurrency"`

	// Pipeline, when set, is the destination file of a combined workflow that
	// this entry becomes one job of, instead of a wrapper file of its own.
	//
	// GitHub starts every workflow file matching an event at once, and `needs:`
	// cannot name a job in another file, so separate wrappers can only ever run
	// flat: a repository whose lint, nilaway and test wrappers are three files
	// spends three runners on a change that does not compile. Grouping them into
	// one file makes `needs:` available, so the cheap check gates the expensive
	// ones and a failure costs one runner instead of all of them.
	Pipeline string `yaml:"pipeline"`

	// PipelineName is the `name:` of the combined workflow. Only one member need
	// set it; members leaving it empty inherit it. Ignored when Pipeline is
	// empty, where WorkflowName names the file's workflow as before.
	PipelineName string `yaml:"pipeline_name"`

	// JobID is this entry's job key inside its pipeline, and what other members
	// name in Needs. Defaults to DestinationFile without its extension.
	JobID string `yaml:"job_id"`

	// Needs lists JobIDs in the same pipeline that must succeed before this job
	// starts.
	Needs []string `yaml:"needs"`

	// PipelineTriggers is the combined workflow's `on:` block. Exactly one
	// member of a pipeline declares it.
	//
	// A pipeline that spans events needs this. Wrappers that ran on different
	// events could never gate each other, which is how a tag came to publish a
	// release while the lint and test wrappers for the same commit were still
	// running or already failing. Bringing them into one file means one `on:`
	// covering every event the pipeline serves, with If narrowing each job to
	// the events it belongs to.
	PipelineTriggers map[string]interface{} `yaml:"pipeline_triggers"`

	// If is the job's `if:` condition, used to restrict a job to some of the
	// events its pipeline runs on.
	//
	// Note for anyone adding a job: a skipped job's dependents skip too, so a
	// job must not need one that is conditional on a different event.
	If string `yaml:"if"`
}

// jobID returns the entry's job key inside a pipeline, defaulting to the
// destination file without its extension so a config that sets only `pipeline`
// and `needs` still reads naturally.
func (w WorkflowConfig) jobID() string {
	if w.JobID != "" {
		return w.JobID
	}
	base := w.DestinationFile
	if idx := strings.LastIndex(base, "."); idx > 0 {
		base = base[:idx]
	}
	return base
}

// templateData is the value passed into the workflow template.
type templateData struct {
	If               string
	WorkflowName     string
	ReusableWorkflow string
	Params           map[string]string
	Secrets          map[string]string
	Permissions      map[string]string
	MatrixYAML       string
	TriggersYAML     string
	ConcurrencyYAML  string
}

// pipelineJobData is one caller job inside a combined workflow.
type pipelineJobData struct {
	JobID            string
	NeedsYAML        string
	If               string
	ReusableWorkflow string
	Params           map[string]string
	Secrets          map[string]string
	Permissions      map[string]string
	MatrixYAML       string
}

// pipelineData is the value passed into the pipeline template.
type pipelineData struct {
	WorkflowName    string
	TriggersYAML    string
	ConcurrencyYAML string
	Jobs            []pipelineJobData
}

// ---------------------------------------------------------------------------
// Entry point
// ---------------------------------------------------------------------------

func main() {
	if len(os.Args) == 2 && os.Args[1] == "verify-governance-context" {
		client := github.NewClient(nil).WithAuthToken(os.Getenv("GH_TOKEN"))
		if err := verifyGovernanceContext(context.Background(), client, os.Getenv("GITHUB_REPOSITORY"), os.Getenv("GITHUB_SHA"), os.Getenv("GITHUB_REF"), os.Getenv("GITHUB_EVENT_NAME"), os.Getenv("GITHUB_RUN_ATTEMPT")); err != nil {
			_, _ = fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if code, handled := runFanoutCommand(os.Args[1:], os.Stdout, os.Stderr); handled {
		os.Exit(code)
	}

	ctx := context.Background()

	// GH_TOKEN is injected by the central runner action via the GitHub App
	// token exchange step.
	token := os.Getenv("GH_TOKEN")
	if token == "" {
		fmt.Println("Error: GH_TOKEN environment variable required")
		os.Exit(1)
	}

	client := github.NewClient(nil).WithAuthToken(token)

	configFile, err := os.ReadFile("repos-config.yaml")
	if err != nil {
		fmt.Printf("Failed to read config: %v\n", err)
		os.Exit(1)
	}

	var cfg Config
	if err := yaml.Unmarshal(configFile, &cfg); err != nil {
		fmt.Println("Failed to parse governance configuration")
		os.Exit(1)
	}
	controllerName := os.Getenv("GITHUB_REPOSITORY")
	revision := os.Getenv("GITHUB_SHA")
	controller, err := loadLifecycle(ctx, client, controllerName, revision, []byte(os.Getenv("GOVERNANCE_LIFECYCLE_STATE_KEY")))
	if err != nil {
		fmt.Println("Could not load governance lifecycle state")
		os.Exit(1)
	}
	controller.trustedWriters = cfg.GitHubFree
	if err := validateExplicitRepositories(cfg.Repositories, controller.owner); err != nil {
		fmt.Println("Invalid configured repositories")
		os.Exit(1)
	}
	if cfg.Discovery.Enabled && !strings.EqualFold(strings.TrimSpace(cfg.Discovery.Organization), controller.owner) {
		fmt.Println("Discovery must use the controller organization")
		os.Exit(1)
	}
	head, err := exec.Command("git", "rev-parse", "HEAD").Output()
	committedConfig, configErr := exec.Command("git", "show", revision+":repos-config.yaml").Output()
	if err != nil || strings.TrimSpace(string(head)) != revision || configErr != nil || !bytes.Equal(committedConfig, configFile) {
		fmt.Println("Governance configuration must match the checked-out revision")
		os.Exit(1)
	}
	if err := controller.requireCurrentMain(ctx, client); err != nil {
		fmt.Println("Governance revision is not the current main branch")
		os.Exit(1)
	}
	if err := controller.requireStateProtection(ctx, client); err != nil {
		fmt.Println("Governance lifecycle state is not protected")
		os.Exit(1)
	}
	explicit := append([]RepoConfig(nil), cfg.Repositories...)
	candidates := map[string]RepoConfig{}
	if controller.state.Revision != "" {
		previous, transitions, gap, err := appliedHistory(controller.state.Revision, revision, controller.owner)
		if err != nil {
			fmt.Println("Could not validate applied governance history")
			os.Exit(1)
		}
		if gap {
			fmt.Println("Invalid intermediate configuration canceled pending archival intent")
		} else {
			candidates = transitionCandidates(previous, transitions, controller.state.Marked, controller.key)
		}
	}

	// Optional org-wide auto-discovery. Disabled by default, so absent config
	// leaves the original config-only behavior untouched.
	if cfg.Discovery.Enabled {
		fmt.Printf("🔍 Discovering managed repositories in %s\n", cfg.Discovery.Organization)
		discovered, err := discoverRepositories(ctx, client.Repositories, cfg.Discovery)
		if err != nil {
			fmt.Println("Failed to discover repositories")
			os.Exit(1)
		}
		mergeDiscovered(&cfg, discovered)
		fmt.Printf("   Discovered %d marker-managed repositories\n", len(discovered))
	}

	if err := expandProfiles(&cfg); err != nil {
		fmt.Println("Failed to expand governance profiles")
		os.Exit(1)
	}
	if err := resolvePinnedWorkflowRefs(&cfg, latestWorkflowChange); err != nil {
		fmt.Println("Invalid pinned workflow configuration")
		os.Exit(1)
	}
	if err := validateDependabotConfigs(cfg.Repositories); err != nil {
		fmt.Println("Invalid Dependabot configuration")
		os.Exit(1)
	}
	var reportOutput io.Writer = os.Stdout
	var summary *os.File
	if path := os.Getenv("GITHUB_STEP_SUMMARY"); path != "" {
		summary, err = os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			fmt.Println("Unable to open drift report output")
			os.Exit(1)
		}
		reportOutput = io.MultiWriter(os.Stdout, summary)
	}
	report := newDriftReport(reportOutput)
	report.configRevision = revision
	var result error
	var identities map[string]int64
	var nextState lifecycleState
	if result = controller.ensureRepositories(ctx, client, explicit, report); result == nil {
		var dingoClient *github.Client
		if token := os.Getenv("DINGO_WORKFLOW_PR_TOKEN"); token != "" {
			dingoClient = github.NewClient(nil).WithAuthToken(token)
		}
		identities, result = reconcileRepositoriesWithIdentities(ctx, client, dingoClient, cfg.Repositories, report)
	}
	if result == nil {
		nextState, result = controller.prepareApplied(ctx, client, explicit, identities)
	}
	if result == nil {
		result = controller.archiveRemoved(ctx, client, candidates, cfg.Repositories, report)
	}
	if result == nil {
		result = controller.saveApplied(ctx, client, nextState)
	}
	failed := result != nil
	if failed {
		fmt.Println("Governance reconciliation failed")
	}
	if err := report.render(); err != nil {
		fmt.Println("Unable to write drift report")
		failed = true
	}
	if summary != nil {
		if err := summary.Close(); err != nil {
			fmt.Println("Unable to close drift report")
			failed = true
		}
	}
	if failed {
		os.Exit(1)
	}

}

// reconcileRepositories reports only configured items and redacts non-public repositories.
func reconcileRepositories(ctx context.Context, client *github.Client, repos []RepoConfig, report *driftReport) error {
	_, err := reconcileRepositoriesWithIdentities(ctx, client, client, repos, report)
	return err
}

func reconcileRepositoriesWithIdentities(ctx context.Context, client, dingoClient *github.Client, repos []RepoConfig, report *driftReport) (map[string]int64, error) {
	var result error
	identities := make(map[string]int64, len(repos))
	for _, repo := range repos {
		if repo.SyncPaused {
			// Visibility is unknown because paused repositories are never queried.
			report.beginRepo("", false)
			report.change("repository", "sync paused", "", "").status = "skipped"
			continue
		}
		owner, repoName := parseRepoString(repo.Name)
		info, _, err := client.Repositories.Get(ctx, owner, repoName)
		public := err == nil && info != nil && info.Private != nil && !info.GetPrivate() && info.GetVisibility() == "public"
		report.beginRepo(repo.Name, public)
		repoCtx := context.WithValue(ctx, driftContextKey{}, report)
		if err != nil || info == nil || info.Private == nil {
			report.change("repository", "visibility and access", "", "").status = "unchecked"
			result = errors.Join(result, errors.New("repository visibility could not be checked"))
			continue
		}
		var repoErr error
		syncLogf(repoCtx, "Starting sync for %s/%s\n", owner, repoName)
		settings := repo.Settings
		var settingsErr error
		prerequisites := linearHistoryPrerequisites(settings, repo.BranchProtection)
		if prerequisites != (RepoSettings{}) && (!repo.skipPrivateBranchProtection || !info.GetPrivate()) {
			settingsErr = validateRepoSettings(settings)
			if settingsErr == nil {
				settingsErr = reconcileRepoSettings(repoCtx, client, owner, repoName, prerequisites, report)
			}
			if settingsErr == nil {
				if prerequisites.AllowSquashMerge != nil {
					settings.AllowSquashMerge = nil
				}
				if prerequisites.AllowRebaseMerge != nil {
					settings.AllowRebaseMerge = nil
				}
			}
		}
		var protectionErr error
		if settingsErr != nil || (repo.skipPrivateBranchProtection && info.GetPrivate()) {
			for _, protection := range repo.BranchProtection {
				report.change("branch protection", protection.Branch, "", "").status = "skipped"
			}
			protectionErr = settingsErr
		} else {
			protectionErr = syncBranchProtection(repoCtx, client, owner, repoName, repo.BranchProtection)
		}
		if protectionErr != nil {
			report.diagnostic("branch protection reconciliation failed")
			repoErr = errors.Join(repoErr, protectionErr)
		}
		if protectionErr != nil && repo.Settings.DefaultBranch != nil {
			report.change("setting", "default_branch", "", "").status = "skipped"
			settingsErr = errors.Join(settingsErr, errors.New("default branch settings require successful configured protection"))
		} else if settingsErr == nil && (settings != (RepoSettings{}) || repo.Settings == (RepoSettings{})) {
			settingsErr = reconcileRepoSettings(repoCtx, client, owner, repoName, settings, report)
		}
		if settingsErr != nil {
			report.diagnostic("repository settings reconciliation failed")
			repoErr = errors.Join(repoErr, settingsErr)
		}
		if err := reconcileCollaborators(repoCtx, client, owner, repoName, repo.Collaborators, report); err != nil {
			report.diagnostic("collaborator reconciliation failed")
			repoErr = errors.Join(repoErr, err)
		}
		// New team access must wait until the configured repository controls succeed.
		if repoErr == nil {
			if err := reconcileTeams(repoCtx, client, owner, repoName, repo.Teams, report); err != nil {
				report.diagnostic("team permissions reconciliation failed")
				repoErr = errors.Join(repoErr, err)
			}
		} else {
			for i := range repo.Teams {
				report.change("team", fmt.Sprintf("configured team %d", i+1), "", "").status = "skipped"
			}
		}
		fileClient := client
		if isDingo(owner, repoName) {
			fileClient = dingoClient
		}
		if protectionErr != nil || settingsErr != nil {
			report.change("managed files", "repository controls", "", "").status = "skipped"
		} else if fileClient == nil {
			report.change("managed files", "workflow pull request token", "", "").status = "unchecked"
			repoErr = errors.Join(repoErr, errors.New("dingo workflow pull request token unavailable"))
		} else if err := syncWorkflowsWithConfigs(repoCtx, fileClient, owner, repoName, repo.Workflows, repo.Dependabot, repo.ManagedConfigs); err != nil {
			report.diagnostic("managed file reconciliation failed")
			repoErr = errors.Join(repoErr, err)
		}
		if repoErr == nil && info.GetID() > 0 && strings.EqualFold(info.GetFullName(), repo.Name) {
			identities[strings.ToLower(repo.Name)] = info.GetID()
		}
		result = errors.Join(result, repoErr)
	}
	return identities, result
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

func parseRepoString(fullName string) (string, string) {
	parts := strings.SplitN(fullName, "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		fmt.Println("Error: invalid repository name")
		os.Exit(1)
	}
	return parts[0], parts[1]
}

// ---------------------------------------------------------------------------
// Profile expansion
// ---------------------------------------------------------------------------

// varPattern matches ${name} placeholders. GitHub Actions expressions use the
// ${{ ... }} form; because the character after "${" is "{" (not a letter), they
// are never matched here and pass through untouched.
var varPattern = regexp.MustCompile(`\$\{([a-zA-Z][a-zA-Z0-9_-]*)\}`)

// substituteVars replaces every ${name} placeholder in s with vars[name],
// returning an error if any referenced variable is undefined.
func substituteVars(s string, vars map[string]string) (string, error) {
	var missing []string
	out := varPattern.ReplaceAllStringFunc(s, func(match string) string {
		key := varPattern.FindStringSubmatch(match)[1]
		val, ok := vars[key]
		if !ok {
			missing = append(missing, key)
			return match
		}
		return val
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("undefined variable(s): %s", strings.Join(missing, ", "))
	}
	return out, nil
}

// cloneWorkflow returns a copy of w with independent Params and Permissions maps
// so callers can merge overrides and substitute vars without mutating the shared
// profile.
func cloneWorkflow(w WorkflowConfig) WorkflowConfig {
	out := w
	if w.Params != nil {
		params := make(map[string]string, len(w.Params))
		for k, v := range w.Params {
			params[k] = v
		}
		out.Params = params
	}
	if w.Concurrency != nil {
		c := *w.Concurrency
		out.Concurrency = &c
	}
	if w.Permissions != nil {
		perms := make(map[string]string, len(w.Permissions))
		for k, v := range w.Permissions {
			perms[k] = v
		}
		out.Permissions = perms
	}
	return out
}

// applyOverride patches a workflow with a per-repo override. Triggers, matrix
// and secrets replace the profile value wholesale; permissions and params are
// merged (override keys win), so a repo can add a single permission or param
// without restating the profile's defaults.
func applyOverride(wf *WorkflowConfig, ov WorkflowOverride) {
	if ov.If != nil {
		wf.If = *ov.If
	}
	if ov.Triggers != nil {
		wf.Triggers = ov.Triggers
	}
	if ov.Matrix != nil {
		wf.Matrix = ov.Matrix
	}
	if ov.Secrets != nil {
		wf.Secrets = ov.Secrets
	}
	if ov.Concurrency != nil {
		c := *ov.Concurrency
		wf.Concurrency = &c
	}
	if len(ov.Permissions) > 0 {
		if wf.Permissions == nil {
			wf.Permissions = make(map[string]string, len(ov.Permissions))
		}
		for k, v := range ov.Permissions {
			wf.Permissions[k] = v
		}
	}
	if len(ov.Params) > 0 {
		if wf.Params == nil {
			wf.Params = make(map[string]string, len(ov.Params))
		}
		for k, v := range ov.Params {
			wf.Params[k] = v
		}
	}
}

func workflowExists(workflows []WorkflowConfig, destinationFile string) bool {
	for _, wf := range workflows {
		if wf.DestinationFile == destinationFile {
			return true
		}
	}
	return false
}

// expandProfiles resolves every repository that references a profile into a
// fully-materialized RepoConfig: profile settings/collaborators/branch
// protection are inherited, profile workflows are cloned, per-repo overrides
// are applied, and ${var} placeholders are substituted from the repo's vars.
// Repositories without a profile are left untouched.
func expandProfiles(cfg *Config) error {
	if err := validateFanoutRef(cfg.ReleaseFanoutDispatchRef); err != nil {
		return err
	}
	for i := range cfg.Repositories {
		cfg.Repositories[i].skipPrivateBranchProtection = cfg.GitHubFree
		if err := expandRepo(cfg, &cfg.Repositories[i]); err != nil {
			return err
		}
		if err := validateManagedConfigs(cfg.Repositories[i].ManagedConfigs); err != nil {
			return fmt.Errorf("repository %q: %w", cfg.Repositories[i].Name, err)
		}
		if err := validateRepoSettings(cfg.Repositories[i].Settings); err != nil {
			return fmt.Errorf("repository %q: %w", cfg.Repositories[i].Name, err)
		}
		if err := validateTeamGrants(cfg.Repositories[i].Teams); err != nil {
			return fmt.Errorf("repository %q: %w", cfg.Repositories[i].Name, err)
		}
		if err := validateFanout(cfg.Repositories[i]); err != nil {
			return err
		}
		injectFanoutWorkflow(&cfg.Repositories[i], cfg.ReleaseFanoutDispatchRef)
	}
	return nil
}

// expandRepo materializes a single profile-based repository in place, applying
// the profile's inheritance, per-repo overrides and ${var} substitution. A
// repository without a profile is left untouched. It is factored out of
// expandProfiles so discovered repositories can be expanded and validated one
// at a time — a bad marker then skips only that repository instead of aborting
// the whole run (see mergeDiscovered).
var additionalWorkflowName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*\.ya?ml$`)

func expandRepo(cfg *Config, repo *RepoConfig) error {
	if repo.Profile == "" {
		if len(repo.AdditionalWorkflows) != 0 {
			return fmt.Errorf("repository %q sets additional_workflows without a profile", repo.Name)
		}
		return nil
	}

	profile, ok := cfg.Profiles[repo.Profile]
	if !ok {
		return fmt.Errorf("repository %q references unknown profile %q", repo.Name, repo.Profile)
	}
	if len(repo.Workflows) > 0 {
		return fmt.Errorf("repository %q sets both profile %q and explicit workflows", repo.Name, repo.Profile)
	}
	if repo.Dependabot != "" {
		return fmt.Errorf("repository %q sets both profile %q and explicit dependabot config", repo.Name, repo.Profile)
	}
	// Profile-based repos inherit these settings, so supplying them directly
	// would be silently discarded. A non-nil DeleteBranchOnMerge also catches
	// an explicit `delete_branch_on_merge: false`.
	if repo.Settings != (RepoSettings{}) {
		return fmt.Errorf("repository %q sets both profile %q and explicit settings; profile-based repos inherit settings from the profile", repo.Name, repo.Profile)
	}
	if len(repo.Collaborators) > 0 {
		return fmt.Errorf("repository %q sets both profile %q and explicit collaborators; profile-based repos inherit collaborators from the profile", repo.Name, repo.Profile)
	}
	if len(repo.Teams) > 0 {
		return fmt.Errorf("repository %q sets both profile %q and explicit teams", repo.Name, repo.Profile)
	}
	if len(repo.BranchProtection) > 0 {
		return fmt.Errorf("repository %q sets both profile %q and explicit branch_protection; profile-based repos inherit branch_protection from the profile", repo.Name, repo.Profile)
	}

	repo.Settings = profile.Settings
	repo.Collaborators = profile.Collaborators
	repo.Teams = profile.Teams
	repo.BranchProtection = profile.BranchProtection
	repo.Dependabot = profile.Dependabot

	workflows := make([]WorkflowConfig, 0, len(profile.Workflows))
	for _, pwf := range profile.Workflows {
		wf := cloneWorkflow(pwf)
		if ov, ok := repo.Overrides[wf.DestinationFile]; ok {
			applyOverride(&wf, ov)
		}
		for k, v := range wf.Params {
			substituted, err := substituteVars(v, repo.Vars)
			if err != nil {
				return fmt.Errorf("repository %q workflow %q param %q: %w", repo.Name, wf.DestinationFile, k, err)
			}
			wf.Params[k] = substituted
		}
		workflows = append(workflows, wf)
	}

	for dest := range repo.Overrides {
		if !workflowExists(workflows, dest) {
			return fmt.Errorf("repository %q override targets unknown workflow %q", repo.Name, dest)
		}
	}
	for _, extra := range repo.AdditionalWorkflows {
		if !additionalWorkflowName.MatchString(extra.DestinationFile) || extra.Pipeline != "" {
			return fmt.Errorf("repository %q additional workflow requires a safe .yml or .yaml filename and cannot join a pipeline", repo.Name)
		}
		for _, obsolete := range obsoleteIssueCloseWorkflowPaths {
			if ".github/workflows/"+extra.DestinationFile == obsolete {
				return fmt.Errorf("repository %q additional workflow %q conflicts with obsolete workflow cleanup", repo.Name, extra.DestinationFile)
			}
		}
		for _, existing := range workflows {
			if extra.DestinationFile == existing.DestinationFile || extra.DestinationFile == existing.Pipeline {
				return fmt.Errorf("repository %q additional workflow %q collides with a profile workflow", repo.Name, extra.DestinationFile)
			}
		}
		workflows = append(workflows, cloneWorkflow(extra))
	}

	repo.Workflows = workflows
	repo.AdditionalWorkflows = nil
	repo.Profile = ""
	repo.Vars = nil
	repo.Overrides = nil
	return nil
}

var supportedDependabotEcosystems = map[string]struct{}{
	"bazel": {}, "bun": {}, "bundler": {}, "cargo": {}, "composer": {},
	"conda": {}, "deno": {}, "devcontainers": {}, "docker": {},
	"docker-compose": {}, "dotnet-sdk": {}, "elm": {}, "gitsubmodule": {},
	"github-actions": {}, "gomod": {}, "gradle": {}, "helm": {}, "julia": {},
	"maven": {}, "mix": {}, "nix": {}, "npm": {}, "nuget": {}, "opentofu": {},
	"pip": {}, "pre-commit": {}, "pub": {}, "rust-toolchain": {}, "sbt": {},
	"swift": {}, "terraform": {}, "uv": {}, "vcpkg": {},
}

// validateDependabotConfigs checks required fields while leaving optional
// fields untouched in the raw content sent to GitHub.
func validateDependabotConfigs(repositories []RepoConfig) error {
	for _, repo := range repositories {
		if repo.Dependabot == "" {
			continue
		}

		var manifest struct {
			Version int `yaml:"version"`
			Updates []struct {
				PackageEcosystem string   `yaml:"package-ecosystem"`
				Directory        *string  `yaml:"directory"`
				Directories      []string `yaml:"directories"`
				Schedule         struct {
					Interval string `yaml:"interval"`
				} `yaml:"schedule"`
			} `yaml:"updates"`
		}
		if err := yaml.Unmarshal([]byte(repo.Dependabot), &manifest); err != nil {
			return fmt.Errorf("repository %q: %w", repo.Name, err)
		}
		if manifest.Version != 2 {
			return fmt.Errorf("repository %q: dependabot.version must be 2", repo.Name)
		}
		if len(manifest.Updates) == 0 {
			return fmt.Errorf("repository %q: dependabot.updates must contain at least one entry", repo.Name)
		}
		for i, update := range manifest.Updates {
			ecosystem := strings.TrimSpace(update.PackageEcosystem)
			if ecosystem == "" || strings.TrimSpace(update.Schedule.Interval) == "" {
				return fmt.Errorf(
					"repository %q: dependabot.updates[%d] must set package-ecosystem and schedule.interval",
					repo.Name, i,
				)
			}
			if _, ok := supportedDependabotEcosystems[ecosystem]; !ok {
				return fmt.Errorf(
					"repository %q: dependabot.updates[%d] has unsupported package-ecosystem %q",
					repo.Name, i, ecosystem,
				)
			}

			hasDirectory := update.Directory != nil
			hasDirectories := update.Directories != nil
			if hasDirectory == hasDirectories {
				return fmt.Errorf(
					"repository %q: dependabot.updates[%d] must set either directory or directories",
					repo.Name, i,
				)
			}
			if hasDirectory && strings.TrimSpace(*update.Directory) == "" {
				return fmt.Errorf(
					"repository %q: dependabot.updates[%d].directory must be nonblank",
					repo.Name, i,
				)
			}
			if hasDirectories {
				if len(update.Directories) == 0 {
					return fmt.Errorf(
						"repository %q: dependabot.updates[%d].directories must contain at least one location",
						repo.Name, i,
					)
				}
				for _, directory := range update.Directories {
					if strings.TrimSpace(directory) == "" {
						return fmt.Errorf(
							"repository %q: dependabot.updates[%d].directories must contain only nonblank locations",
							repo.Name, i,
						)
					}
				}
			}
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Repository auto-discovery
// ---------------------------------------------------------------------------

// discoveryClient is the subset of *github.RepositoriesService that discovery
// needs. Defining it as an interface keeps discoverRepositories unit-testable
// with a fake, and *github.RepositoriesService satisfies it directly.
type discoveryClient interface {
	ListByOrg(ctx context.Context, org string, opts *github.RepositoryListByOrgOptions) ([]*github.Repository, *github.Response, error)
	GetContents(ctx context.Context, owner, repo, path string, opts *github.RepositoryContentGetOptions) (*github.RepositoryContent, []*github.RepositoryContent, *github.Response, error)
}

// parseMarker decodes a profile marker file into a RepoConfig for the given
// "owner/repo". The marker must name a profile; vars and overrides are optional.
func parseMarker(data []byte, fullName string) (RepoConfig, error) {
	var m RepoMarker
	if err := yaml.Unmarshal(data, &m); err != nil {
		return RepoConfig{}, fmt.Errorf("parse marker for %q: %w", fullName, err)
	}
	if strings.TrimSpace(m.Profile) == "" {
		return RepoConfig{}, fmt.Errorf("marker for %q does not specify a profile", fullName)
	}
	return RepoConfig{
		Name:      fullName,
		Profile:   m.Profile,
		Vars:      m.Vars,
		Overrides: m.Overrides,
	}, nil
}

// isNotFound reports whether err is a GitHub 404 (e.g. a repository without a
// marker file), which discovery treats as "not managed" rather than a failure.
func isNotFound(err error) bool {
	var ghErr *github.ErrorResponse
	return errors.As(err, &ghErr) && ghErr.Response != nil && ghErr.Response.StatusCode == http.StatusNotFound
}

// discoverRepositories enumerates the organization's repositories and returns a
// RepoConfig for each non-archived repository that contains a valid profile
// marker file. Repositories without a marker (404) are skipped silently; a
// repository whose marker fails to parse is skipped with a warning so one bad
// marker cannot halt the whole run. Any other error reading a marker (e.g. 403,
// 500, network) is propagated so the run does not silently leave repositories
// unmanaged. When d.Topic is set, only repositories carrying that topic are
// considered.
func discoverRepositories(ctx context.Context, client discoveryClient, d Discovery) ([]RepoConfig, error) {
	if d.Organization == "" {
		return nil, errors.New("discovery enabled but no organization configured")
	}
	markerPath := d.MarkerPath
	if markerPath == "" {
		markerPath = defaultMarkerPath
	}

	opts := &github.RepositoryListByOrgOptions{ListOptions: github.ListOptions{PerPage: 100}}
	var discovered []RepoConfig
	for {
		repos, resp, err := client.ListByOrg(ctx, d.Organization, opts)
		if err != nil {
			return nil, fmt.Errorf("list repositories for org %q: %w", d.Organization, err)
		}
		for _, r := range repos {
			if r.GetArchived() {
				continue
			}
			if d.Topic != "" && !hasTopic(r.Topics, d.Topic) {
				continue
			}
			fullName := r.GetFullName()
			owner, name := r.GetOwner().GetLogin(), r.GetName()
			if owner == "" || name == "" {
				continue
			}
			content, _, _, err := client.GetContents(ctx, owner, name, markerPath, nil)
			if err != nil {
				if isNotFound(err) {
					continue
				}
				// A non-404 failure means we cannot tell whether the repo is
				// managed; fail loudly rather than silently leaving it stale.
				return nil, fmt.Errorf("read marker for %s: %w", fullName, err)
			}
			if content == nil {
				// marker_path resolved to a directory (or otherwise has no file
				// content); GetContent would panic, so treat it as no marker.
				fmt.Println("  discovery: marker path is not a file; skipping")
				continue
			}
			decoded, err := content.GetContent()
			if err != nil {
				fmt.Println("  discovery: could not decode marker; skipping")
				continue
			}
			repoCfg, err := parseMarker([]byte(decoded), fullName)
			if err != nil {
				fmt.Println("  discovery: invalid marker; skipping")
				continue
			}
			discovered = append(discovered, repoCfg)
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	return discovered, nil
}

func hasTopic(topics []string, want string) bool {
	for _, t := range topics {
		if t == want {
			return true
		}
	}
	return false
}

// mergeDiscovered appends discovered repositories to cfg.Repositories. A
// repository already listed explicitly in repos-config.yaml takes precedence and
// the discovered entry is skipped, so teams can migrate to markers incrementally
// while pinning special cases in the central config. Repository names are
// compared case-insensitively because GitHub owner/repo slugs are
// case-insensitive. Each discovered repository is expanded in isolation, so a
// bad marker (an unknown profile, an undefined variable, or an override
// targeting an unknown workflow) is skipped with a warning rather than aborting
// the whole run — a typo in one newly onboarded repository cannot block
// governance for every repository. Explicit config still fails fast in
// expandProfiles.
func mergeDiscovered(cfg *Config, discovered []RepoConfig) {
	seen := make(map[string]bool, len(cfg.Repositories))
	for _, r := range cfg.Repositories {
		seen[strings.ToLower(r.Name)] = true
	}
	for _, r := range discovered {
		key := strings.ToLower(r.Name)
		if seen[key] {
			fmt.Println("  discovery: explicitly configured repository; skipping marker")
			continue
		}
		if _, ok := cfg.Profiles[r.Profile]; !ok {
			fmt.Println("  discovery: unknown profile; skipping")
			continue
		}
		// Expand the discovered repository in isolation so a bad marker (an
		// undefined variable or an override targeting an unknown workflow)
		// skips only this repository rather than aborting governance for every
		// repository. Working on a copy leaves the original slice and the shared
		// profile untouched if expansion fails.
		expanded := r
		if err := expandRepo(cfg, &expanded); err != nil {
			fmt.Println("  discovery: invalid repository configuration; skipping")
			continue
		}
		seen[key] = true
		cfg.Repositories = append(cfg.Repositories, expanded)
	}
}

// ---------------------------------------------------------------------------
// Sync functions
// ---------------------------------------------------------------------------

func syncBranchProtection(ctx context.Context, client *github.Client, owner, repo string, protections []BranchProtection) error {
	var failures error
	for _, bp := range protections {
		if bp.RequireUpToDate && len(bp.RequiredStatusChecks) == 0 {
			if report := reportFromContext(ctx); report != nil {
				report.change("branch protection", bp.Branch, "", "").status = "unchecked"
			}
			failures = errors.Join(failures, errors.New("strict status checks require at least one required check"))
			continue
		}
		// Observe current state first so unmodeled settings can be preserved.
		current, exceptions, getErr := observeBranchProtection(ctx, client, owner, repo, bp.Branch)
		if getErr != nil {
			if report := reportFromContext(ctx); report != nil {
				report.change("branch protection", bp.Branch, "", "").status = "unchecked"
			}
			failures = errors.Join(failures, getErr)
			continue
		}

		// Build desired protection request.
		req := &github.ProtectionRequest{
			EnforceAdmins:                  bp.EnforceAdmins,
			RequireLinearHistory:           github.Bool(bp.RequireLinearHistory),
			AllowForcePushes:               github.Bool(bp.AllowForcePushes),
			AllowDeletions:                 github.Bool(bp.AllowDeletions),
			RequiredConversationResolution: github.Bool(bp.RequiredConversationResolution),
			LockBranch:                     github.Bool(bp.LockBranch),
		}

		req.Restrictions = pushRestrictions(current)

		if len(bp.RequiredStatusChecks) > 0 {
			req.RequiredStatusChecks = &github.RequiredStatusChecks{
				Strict:   bp.RequireUpToDate,
				Contexts: &bp.RequiredStatusChecks,
			}
		}

		if !bp.BypassPullRequest {
			prReq := &github.PullRequestReviewsEnforcementRequest{
				RequiredApprovingReviewCount: bp.RequiredApprovingReviewCount,
				DismissStaleReviews:          bp.DismissStaleReviews,
				RequireCodeOwnerReviews:      bp.RequireCodeOwnerReviews,
			}
			if len(bp.BypassActorsUsers) > 0 || len(bp.BypassActorsTeams) > 0 || len(bp.BypassActorsApps) > 0 {
				prReq.BypassPullRequestAllowancesRequest = &github.BypassPullRequestAllowancesRequest{
					Users: bp.BypassActorsUsers,
					Teams: bp.BypassActorsTeams,
					Apps:  bp.BypassActorsApps,
				}
			}
			req.RequiredPullRequestReviews = prReq
		}

		before, after := branchProtectionDiff(current, bp)
		var entry *driftEntry
		if report := reportFromContext(ctx); report != nil {
			entry = report.change("branch protection", bp.Branch, before, after)
		}
		if current != nil && before == "" {
			if entry != nil {
				entry.status = "matched"
			}
			syncLogf(ctx, "Branch protection on %s already matches desired state.\n", bp.Branch)
			continue
		}
		if exceptions > 0 || hasUnmanagedProtection(current) {
			if entry != nil {
				entry.status = "skipped"
			}
			failures = errors.Join(failures, errors.New("branch protection includes unmanaged controls that cannot be safely replaced"))
			continue
		}

		action := "Updating"
		if current == nil {
			action = "Creating"
		}
		syncLogf(ctx, "  %s branch protection on %s...\n", action, bp.Branch)
		if report := reportFromContext(ctx); report != nil {
			if err := report.checkpoint(entry); err != nil {
				entry.status = "skipped"
				failures = errors.Join(failures, errors.New("could not record planned branch protection change"))
				continue
			}
		}
		if _, _, updateErr := client.Repositories.UpdateBranchProtection(ctx, owner, repo, bp.Branch, req); updateErr != nil {
			if entry != nil {
				entry.status = "failed"
			}
			failures = errors.Join(failures, errors.New("could not update branch protection"))
			continue
		}
		verified, exceptions, verifyErr := observeBranchProtection(ctx, client, owner, repo, bp.Branch)
		if verifyErr != nil {
			if entry != nil {
				entry.status = "unchecked"
			}
			failures = errors.Join(failures, errors.New("could not verify branch protection update"))
			continue
		}
		remaining, _ := branchProtectionDiff(verified, bp)
		if verified == nil || remaining != "" || exceptions > 0 ||
			!reflect.DeepEqual(req.Restrictions, pushRestrictions(verified)) {
			if entry != nil {
				entry.status = "failed"
			}
			failures = errors.Join(failures, errors.New("branch protection differs after update"))
			continue
		}
		if entry != nil {
			entry.status = "corrected"
		}
		syncLogf(ctx, "✅ Branch protection %s on %s\n", action, bp.Branch)
	}
	return failures
}

// renderTriggers marshals the triggers map to an indented YAML block suitable
// for embedding under the `on:` key. When triggers is nil/empty it defaults to
// the canonical issues.closed + workflow_dispatch pair.
func renderTriggers(triggers map[string]interface{}) (string, error) {
	if len(triggers) == 0 {
		triggers = map[string]interface{}{
			"issues": map[string]interface{}{
				"types": []string{"closed"},
			},
			"workflow_dispatch": nil,
		}
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(triggers); err != nil {
		return "", err
	}
	_ = enc.Close()
	raw := strings.TrimRight(buf.String(), "\n")
	// yaml.v3 encodes nil values as "null"; GitHub Actions expects bare keys.
	raw = strings.ReplaceAll(raw, ": null", ":")
	// Indent every line by 2 spaces so it nests correctly under `on:`.
	lines := strings.Split(raw, "\n")
	for i, l := range lines {
		lines[i] = "  " + l
	}
	return strings.Join(lines, "\n"), nil
}

// renderMatrix marshals an optional strategy.matrix block for wrapper jobs.
// When matrix is nil/empty, the template omits the strategy block entirely.
func renderMatrix(matrix map[string]interface{}) (string, error) {
	if len(matrix) == 0 {
		return "", nil
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(matrix); err != nil {
		return "", err
	}
	_ = enc.Close()
	raw := strings.TrimRight(buf.String(), "\n")
	lines := strings.Split(raw, "\n")
	for i, l := range lines {
		lines[i] = "        " + l
	}
	return strings.Join(lines, "\n"), nil
}

// buildWorkflowTemplate parses the wrapper template from templatePath using the
// [[ ]] delimiters so GitHub Actions ${{ }} expressions inside param values are
// emitted verbatim.
//
// quoteForYAML wraps JSON arrays and objects in YAML single-quotes so they are
// parsed as strings rather than collections, and renders multiline values as
// an indented block scalar (|-).
func buildWorkflowTemplate(templatePath string) (*template.Template, error) {
	funcMap := template.FuncMap{
		"quoteYAMLScalar": func(s string) (string, error) {
			value, err := json.Marshal(s)
			return string(value), err
		},
		"quoteForYAML": func(s string) string {
			trimmed := strings.TrimSpace(s)
			if !strings.Contains(s, "\n") && (strings.HasPrefix(trimmed, "[") || strings.HasPrefix(trimmed, "{")) {
				return "'" + strings.ReplaceAll(s, "'", "''") + "'"
			}
			// Multiline values: render as an indented block scalar (|-).
			// The "with:" key is at 4-space indent, param keys at 6 spaces,
			// so block content sits at 8 spaces.
			if strings.Contains(s, "\n") {
				trimmed := strings.TrimRight(s, "\n")
				lines := strings.Split(trimmed, "\n")
				result := "|-"
				for _, line := range lines {
					result += "\n        " + line
				}
				return result
			}
			return s
		},
	}
	// The template's name has to match the base of the parsed file or Execute
	// finds nothing to run, so it is derived rather than hardcoded: this builder
	// serves both workflow.tmpl and pipeline.tmpl.
	name := templatePath
	if idx := strings.LastIndexAny(name, "/\\"); idx >= 0 {
		name = name[idx+1:]
	}
	return template.New(name).Delims("[[", "]]").Funcs(funcMap).ParseFiles(templatePath)
}

// groupPipelines splits a repository's workflows into the entries that render a
// wrapper file each, and the pipelines that render one combined file each.
// Pipeline order follows first appearance in the config, and job order within a
// pipeline follows the config too, so a generated file stays stable across runs.
func groupPipelines(
	workflows []WorkflowConfig,
) (standalone []WorkflowConfig, pipelines [][]WorkflowConfig) {
	index := make(map[string]int)
	for _, wf := range workflows {
		if wf.Pipeline == "" {
			standalone = append(standalone, wf)
			continue
		}
		if pos, ok := index[wf.Pipeline]; ok {
			pipelines[pos] = append(pipelines[pos], wf)
			continue
		}
		index[wf.Pipeline] = len(pipelines)
		pipelines = append(pipelines, []WorkflowConfig{wf})
	}
	return standalone, pipelines
}

// validatePipeline rejects a pipeline that could not run as written.
//
// Triggers are checked because a combined file has one `on:` block: members
// that disagree about when they run cannot share a file, and silently taking
// the first member's triggers would stop the others from running at all. Needs
// are checked because GitHub fails an entire workflow that names a job it
// cannot resolve, which would take out every job in the pipeline rather than
// the one that was misconfigured.
func validatePipeline(members []WorkflowConfig) error {
	if len(members) == 0 {
		return errors.New("pipeline has no members")
	}

	file := members[0].Pipeline
	if err := validatePipelinePathFilters(members); err != nil {
		return fmt.Errorf("pipeline %q: %w", file, err)
	}

	// A pipeline declares its `on:` block once, or every member declares the
	// same triggers. The second form is what a pipeline confined to one event
	// looks like, and predates pipeline_triggers.
	declared := 0
	for _, wf := range members {
		if len(wf.PipelineTriggers) > 0 {
			declared++
		}
	}
	if declared > 1 {
		return fmt.Errorf(
			"pipeline %q: %d members declare pipeline_triggers; a combined "+
				"workflow has one on: block, so exactly one member declares it",
			file,
			declared,
		)
	}

	concurrencyDeclared := 0
	for _, wf := range members {
		if wf.Concurrency != nil {
			concurrencyDeclared++
		}
	}
	if concurrencyDeclared > 1 {
		return fmt.Errorf(
			"pipeline %q: %d members declare concurrency; a combined "+
				"workflow has one concurrency block, so exactly one member declares it",
			file,
			concurrencyDeclared,
		)
	}
	if _, err := renderConcurrency(pipelineConcurrency(members)); err != nil {
		return fmt.Errorf("pipeline %q: %w", file, err)
	}

	merged := pipelineTriggers(members)
	if _, err := renderTriggers(merged); err != nil {
		return fmt.Errorf("renderTriggers for pipeline %q: %w", file, err)
	}

	ids := make(map[string]bool, len(members))
	for _, wf := range members {
		id := wf.jobID()
		if id == "" {
			return fmt.Errorf(
				"pipeline %q: entry %q resolves to an empty job id",
				file,
				wf.DestinationFile,
			)
		}
		if ids[id] {
			return fmt.Errorf("pipeline %q: duplicate job id %q", file, id)
		}
		ids[id] = true
		if err := validateSupersedes(file, wf); err != nil {
			return err
		}
	}

	conditions := make(map[string]string, len(members))
	for _, wf := range members {
		conditions[wf.jobID()] = wf.If
	}

	for _, wf := range members {
		// The pipeline's on: block is the union of its members', so a member
		// that used to run on fewer events now runs on all of them unless its
		// `if` says otherwise. That is the point for a check: widening lint and
		// the tests to a repository's pushes is what lets a release depend on
		// them.
		//
		// It is not the point for a job that writes. A publishing job whose
		// wrapper only ever ran on a tag would, on joining a pipeline that also
		// runs on pull requests, start publishing from pull requests -- with
		// its own write grant. Such a job has to say which events it belongs
		// to.
		if writesSomething(wf.Permissions) && wf.If == "" && triggersInclude(merged, "pull_request") {
			return fmt.Errorf(
				"pipeline %q: %q requests a write permission and declares no "+
					"`if`, but the pipeline runs on pull_request; give it an "+
					"`if` naming the events it belongs to, or leave it as a "+
					"separate wrapper",
				file,
				wf.DestinationFile,
			)
		}
		for _, need := range wf.Needs {
			if !ids[need] {
				return fmt.Errorf(
					"pipeline %q: job %q needs %q, which is not a job in this pipeline",
					file,
					wf.jobID(),
					need,
				)
			}
			if need == wf.jobID() {
				return fmt.Errorf("pipeline %q: job %q needs itself", file, need)
			}
			// A skipped job's dependents skip with it. A job guarded by a
			// narrower condition than the one it needs never runs, so a release
			// job gated on a pull-request-only build would silently never
			// publish -- a green run that did nothing.
			if conditions[need] != "" && conditions[need] != wf.If {
				return fmt.Errorf(
					"pipeline %q: job %q needs %q, which is conditional on "+
						"%q; a skipped job skips its dependents, so %q would "+
						"never run when %q is skipped",
					file,
					wf.jobID(),
					need,
					conditions[need],
					wf.jobID(),
					need,
				)
			}
		}
	}

	return validateNoCycle(file, members)
}

// validatePipelinePathFilters rejects event filters that would broaden when
// member workflows are combined into one file. Unlike job conditions, path
// filters cannot be restored per job after GitHub applies the pipeline-level
// trigger, so every member handling an event must use the same path filters.
func validatePipelinePathFilters(members []WorkflowConfig) error {
	filtersByEvent := make(map[string]map[string]interface{})
	for _, wf := range members {
		for eventName, rawFilter := range wf.Triggers {
			filter := make(map[string]interface{})
			if event, ok := rawFilter.(map[string]interface{}); ok {
				for _, key := range []string{"paths", "paths-ignore"} {
					if value, exists := event[key]; exists {
						filter[key] = value
					}
				}
			}
			if previous, exists := filtersByEvent[eventName]; exists && !reflect.DeepEqual(previous, filter) {
				return fmt.Errorf(
					"jobs sharing %s use different path filters; leave filtered workflows standalone or make the filters identical",
					eventName,
				)
			}
			filtersByEvent[eventName] = filter
		}
	}
	return nil
}

func validateSupersedes(destination string, wf WorkflowConfig) error {
	for _, name := range wf.Supersedes {
		if name == "" || strings.ContainsAny(name, `/\\`) ||
			(!strings.HasSuffix(name, ".yml") && !strings.HasSuffix(name, ".yaml")) {
			return fmt.Errorf(
				"workflow %q: superseded workflow %q must be a workflow file name ending in .yml or .yaml",
				destination,
				name,
			)
		}
		if name == wf.Pipeline || name == wf.DestinationFile {
			return fmt.Errorf("workflow %q: workflow cannot supersede its own destination", destination)
		}
	}
	return nil
}

// validateNoCycle rejects a dependency cycle among a pipeline's jobs.
//
// Every job in a cycle waits for another job in it, so none can ever start.
// GitHub rejects the workflow outright, which takes out the whole file rather
// than the jobs involved -- the same blast radius as an unresolvable `needs`,
// and not something the self-reference check catches: `a` needing `b` while `b`
// needs `a` contains no self-reference at all.
func validateNoCycle(file string, members []WorkflowConfig) error {
	needs := make(map[string][]string, len(members))
	order := make([]string, 0, len(members))
	for _, wf := range members {
		id := wf.jobID()
		needs[id] = wf.Needs
		order = append(order, id)
	}

	// Iterative depth-first search, colouring each job white (absent), grey
	// (on the current path) or black (fully explored). Meeting a grey job is a
	// back edge, which is a cycle.
	const (
		grey  = 1
		black = 2
	)
	state := make(map[string]int, len(needs))

	var visit func(id string, path []string) error
	visit = func(id string, path []string) error {
		switch state[id] {
		case black:
			return nil
		case grey:
			return fmt.Errorf(
				"pipeline %q: jobs %s form a dependency cycle; every job in "+
					"it waits for another, so none can start",
				file,
				strings.Join(append(path, id), " -> "),
			)
		}
		state[id] = grey
		for _, need := range needs[id] {
			if err := visit(need, append(path, id)); err != nil {
				return err
			}
		}
		state[id] = black
		return nil
	}

	for _, id := range order {
		if err := visit(id, nil); err != nil {
			return err
		}
	}
	return nil
}

// writesSomething reports whether a job asks for any write grant, which is what
// separates a check from a job that can change something outside the run.
func writesSomething(permissions map[string]string) bool {
	for _, level := range permissions {
		if strings.TrimSpace(level) == "write" {
			return true
		}
	}
	return false
}

// triggersInclude reports whether a merged `on:` block covers an event.
func triggersInclude(triggers map[string]interface{}, event string) bool {
	_, ok := triggers[event]
	return ok
}

// pipelineConcurrency returns the combined workflow's concurrency block: the one
// member that declares it, or nil.
func pipelineConcurrency(members []WorkflowConfig) *Concurrency {
	for _, wf := range members {
		if wf.Concurrency != nil {
			return wf.Concurrency
		}
	}
	return nil
}

// renderConcurrency renders a top-level `concurrency:` block, or "" when c is
// nil.
//
// The group is emitted as a double-quoted scalar so an expression such as
// `${{ github.workflow }}-${{ github.ref }}` is never read as YAML syntax.
// cancel_in_progress must be a boolean or a single expression: anything else
// would be written into the workflow unchecked and rejected by GitHub only
// when the file is loaded.
func renderConcurrency(c *Concurrency) (string, error) {
	if c == nil {
		return "", nil
	}
	if strings.TrimSpace(c.Group) == "" {
		return "", errors.New("concurrency requires a non-empty group")
	}
	// A newline would end the scalar and let the rest of the value be read as
	// further top-level workflow keys.
	if strings.ContainsAny(c.CancelInProgress, "\r\n") {
		return "", errors.New("concurrency cancel_in_progress must be a single line")
	}
	cancel := strings.TrimSpace(c.CancelInProgress)
	isExpression := strings.HasPrefix(cancel, "${{") && strings.HasSuffix(cancel, "}}") &&
		strings.Count(cancel, "${{") == 1
	if cancel != "" && cancel != "true" && cancel != "false" && !isExpression {
		return "", fmt.Errorf(
			"concurrency cancel_in_progress %q must be true, false or an expression",
			c.CancelInProgress,
		)
	}
	group, err := json.Marshal(c.Group)
	if err != nil {
		return "", fmt.Errorf("concurrency group: %w", err)
	}
	out := "concurrency:\n  group: " + string(group)
	if cancel != "" {
		out += "\n  cancel-in-progress: " + cancel
	}
	return out, nil
}

// pipelineTriggers returns the combined workflow's `on:` block: an explicit
// pipeline_triggers when a member declares one, otherwise the union of what the
// members would each have run on.
func pipelineTriggers(members []WorkflowConfig) map[string]interface{} {
	for _, wf := range members {
		if len(wf.PipelineTriggers) > 0 {
			return wf.PipelineTriggers
		}
	}
	merged := map[string]interface{}{}
	for _, wf := range members {
		for event, filter := range wf.Triggers {
			mergeTrigger(merged, event, filter)
		}
	}
	return merged
}

// mergeTrigger folds one member's trigger into the pipeline's `on:` block.
//
// The union has to be the more permissive of the two, or a member stops running
// on an event it used to run on. That makes a filter present on one member and
// absent on another collapse to no filter: a bare `pull_request:` means every
// pull request, so it cannot be narrowed by another member's branches or paths
// list without silencing the bare one. Each member's `if` is what narrows it
// back to the events that member belongs to.
//
// Path filters are unioned with the event, so a missing or different filter on
// one member broadens the trigger for every job. validatePipeline rejects that
// mismatch because job-level `if` conditions cannot restore path filtering.
func mergeTrigger(merged map[string]interface{}, event string, filter interface{}) {
	existing, seen := merged[event]
	if !seen {
		merged[event] = filter
		return
	}
	// Either side unfiltered wins: it is the broader of the two.
	if filter == nil || existing == nil {
		merged[event] = nil
		return
	}

	left, lok := existing.(map[string]interface{})
	right, rok := filter.(map[string]interface{})
	if !lok || !rok {
		merged[event] = nil
		return
	}

	// `branches` and `tags` select refs and GitHub ORs them: a push matches if
	// it matches either, and a filter naming only `tags` does not match a
	// branch push at all. So a side that names no ref key matches every ref,
	// and the union then names none either. Intersecting the keys instead is
	// what silently drops `branches` when merging a lint wrapper that runs on
	// main with a publish wrapper that runs on tags, leaving lint running on
	// tags only.
	//
	// `paths` is different: it ANDs with the ref selection, so a side without
	// one is again the broader, and the union carries no paths.
	refKeys := []string{"branches", "branches-ignore", "tags", "tags-ignore"}
	pathKeys := []string{"paths", "paths-ignore"}

	out := map[string]interface{}{}
	mergeGroup := func(keys []string) {
		leftHas, rightHas := false, false
		for _, k := range keys {
			if _, ok := left[k]; ok {
				leftHas = true
			}
			if _, ok := right[k]; ok {
				rightHas = true
			}
		}
		if !leftHas || !rightHas {
			return // one side is unfiltered in this dimension; so is the union
		}
		for _, k := range keys {
			lv, lok := left[k]
			rv, rok := right[k]
			switch {
			case lok && rok:
				out[k] = unionLists(lv, rv)
			case lok:
				out[k] = lv
			case rok:
				out[k] = rv
			}
		}
	}
	mergeGroup(refKeys)
	mergeGroup(pathKeys)

	// Anything neither group covers (inputs, types, ...) only survives when
	// both sides agree; a difference there is broadened away.
	for key := range left {
		if isIn(key, refKeys) || isIn(key, pathKeys) {
			continue
		}
		if rv, ok := right[key]; ok {
			out[key] = unionLists(left[key], rv)
		}
	}
	if event == "pull_request" {
		defaultTypes := []interface{}{"opened", "synchronize", "reopened"}
		if lv, lok := left["types"]; lok {
			if _, rok := right["types"]; !rok {
				out["types"] = unionLists(lv, defaultTypes)
			}
		} else if rv, rok := right["types"]; rok {
			out["types"] = unionLists(defaultTypes, rv)
		}
	}

	if len(out) == 0 {
		merged[event] = nil
		return
	}
	merged[event] = out
}

func isIn(key string, keys []string) bool {
	for _, k := range keys {
		if k == key {
			return true
		}
	}
	return false
}

// unionLists merges two YAML sequences, preserving order and dropping repeats.
func unionLists(a, b interface{}) interface{} {
	left, lok := a.([]interface{})
	right, rok := b.([]interface{})
	if !lok || !rok {
		return a
	}
	seen := map[string]bool{}
	var out []interface{}
	for _, v := range append(append([]interface{}{}, left...), right...) {
		key := fmt.Sprint(v)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, v)
	}
	return out
}

// pipelineWorkflowName picks the combined workflow's `name:`. The first member
// that sets pipeline_name wins; with none set the pipeline's file name stands
// in, so a misconfigured pipeline still renders something identifiable rather
// than an empty name.
func pipelineWorkflowName(members []WorkflowConfig) string {
	for _, wf := range members {
		if wf.PipelineName != "" {
			return wf.PipelineName
		}
	}
	name := members[0].Pipeline
	if idx := strings.LastIndex(name, "."); idx > 0 {
		name = name[:idx]
	}
	return name
}

// renderNeeds renders a job's needs list as an inline YAML sequence.
func renderNeeds(needs []string) string {
	if len(needs) == 0 {
		return ""
	}
	return "[" + strings.Join(needs, ", ") + "]"
}

// renderPipeline renders one combined workflow file whose jobs call the
// reusable workflows that were previously a wrapper file each.
func renderPipeline(tmpl *template.Template, members []WorkflowConfig) ([]byte, error) {
	if err := validatePipeline(members); err != nil {
		return nil, err
	}

	triggersYAML, err := renderTriggers(pipelineTriggers(members))
	if err != nil {
		return nil, fmt.Errorf("renderTriggers: %w", err)
	}

	concurrencyYAML, err := renderConcurrency(pipelineConcurrency(members))
	if err != nil {
		return nil, err
	}

	data := pipelineData{
		WorkflowName:    pipelineWorkflowName(members),
		TriggersYAML:    triggersYAML,
		ConcurrencyYAML: concurrencyYAML,
	}
	for _, wf := range members {
		reusableWorkflow, err := wf.renderedReusableWorkflow()
		if err != nil {
			return nil, fmt.Errorf("reusable workflow for %q: %w", wf.DestinationFile, err)
		}
		matrixYAML, merr := renderMatrix(wf.Matrix)
		if merr != nil {
			return nil, fmt.Errorf("renderMatrix for %q: %w", wf.DestinationFile, merr)
		}
		data.Jobs = append(data.Jobs, pipelineJobData{
			JobID:            wf.jobID(),
			NeedsYAML:        renderNeeds(wf.Needs),
			If:               wf.If,
			ReusableWorkflow: reusableWorkflow,
			Params:           wf.Params,
			Secrets:          wf.Secrets,
			Permissions:      wf.Permissions,
			MatrixYAML:       matrixYAML,
		})
	}

	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// supersededWorkflowPaths lists wrapper files replaced by configured workflows.
//
// Deleting them is not tidiness. A wrapper left behind keeps matching the same
// events and keeps starting its own run, so the repository would pay for both
// the pipeline and every wrapper it replaced -- more fan-out than before the
// change, and two check runs claiming the same name.
func supersededWorkflowPaths(workflows, configured []WorkflowConfig) []string {
	keep := make(map[string]bool, len(configured)*2)
	for _, wf := range configured {
		if wf.Pipeline != "" {
			keep[wf.Pipeline] = true
		} else if wf.DestinationFile != "" {
			keep[wf.DestinationFile] = true
		}
	}
	pathSet := make(map[string]bool)
	for _, wf := range workflows {
		if wf.Pipeline != "" && wf.DestinationFile != "" && !keep[wf.DestinationFile] {
			// A pipeline that reuses one of its members' file names replaces that
			// file rather than superseding it.
			pathSet[".github/workflows/"+wf.DestinationFile] = true
		}
		for _, name := range wf.Supersedes {
			if name != "" && !keep[name] {
				pathSet[".github/workflows/"+name] = true
			}
		}
	}
	paths := make([]string, 0, len(pathSet))
	for path := range pathSet {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return paths
}

func supersededStandaloneWorkflowPaths(wf WorkflowConfig, configured []WorkflowConfig) []string {
	keep := make(map[string]bool, len(configured)*2)
	for _, entry := range configured {
		if entry.DestinationFile != "" {
			keep[entry.DestinationFile] = true
		}
		if entry.Pipeline != "" {
			keep[entry.Pipeline] = true
		}
	}
	pathSet := make(map[string]bool)
	for _, name := range wf.Supersedes {
		if name != "" && !keep[name] {
			pathSet[".github/workflows/"+name] = true
		}
	}
	paths := make([]string, 0, len(pathSet))
	for path := range pathSet {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return paths
}

// renderWorkflow renders a single workflow wrapper file from the parsed template.
func renderWorkflow(tmpl *template.Template, wf WorkflowConfig) ([]byte, error) {
	if err := validateSupersedes(wf.DestinationFile, wf); err != nil {
		return nil, err
	}
	triggersYAML, err := renderTriggers(wf.Triggers)
	if err != nil {
		return nil, fmt.Errorf("renderTriggers: %w", err)
	}
	matrixYAML, err := renderMatrix(wf.Matrix)
	if err != nil {
		return nil, fmt.Errorf("renderMatrix: %w", err)
	}
	concurrencyYAML, err := renderConcurrency(wf.Concurrency)
	if err != nil {
		return nil, err
	}
	reusableWorkflow, err := wf.renderedReusableWorkflow()
	if err != nil {
		return nil, err
	}
	data := templateData{
		If:               wf.If,
		ConcurrencyYAML:  concurrencyYAML,
		WorkflowName:     wf.WorkflowName,
		ReusableWorkflow: reusableWorkflow,
		Params:           wf.Params,
		Secrets:          wf.Secrets,
		Permissions:      wf.Permissions,
		MatrixYAML:       matrixYAML,
		TriggersYAML:     triggersYAML,
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

const sharedWorkflowPrefix = "blinklabs-io/shared-actions/.github/workflows/"

var commitSHAPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

func (wf WorkflowConfig) renderedReusableWorkflow() (string, error) {
	if wf.PinToLatestChange {
		return "", errors.New("pin_to_latest_change must resolve before rendering")
	}
	if strings.HasPrefix(strings.ToLower(wf.ReusableWorkflow), sharedWorkflowPrefix) {
		_, ref, _ := strings.Cut(wf.ReusableWorkflow, "@")
		if !commitSHAPattern.MatchString(ref) && (ref != "main" || !wf.readOnlyWithoutSecrets()) {
			return "", errors.New("shared workflow requires a full commit SHA unless it uses @main with explicit read-only permissions and no secrets")
		}
	}
	return wf.ReusableWorkflow, nil
}

func (wf WorkflowConfig) readOnlyWithoutSecrets() bool {
	// Omitted permissions inherit repository defaults, which can grant writes.
	if len(wf.Secrets) != 0 || len(wf.Permissions) == 0 {
		return false
	}
	for _, access := range wf.Permissions {
		if access != "read" && access != "none" {
			return false
		}
	}
	return true
}

func latestWorkflowChange(path string) (string, []byte, error) {
	output, err := exec.Command("git", "log", "-1", "--format=%H", "--", path).Output()
	if err != nil {
		return "", nil, err
	}
	sha := strings.TrimSpace(string(output))
	contents, err := exec.Command("git", "show", sha+":"+path).Output()
	if err != nil {
		return "", nil, err
	}
	return sha, contents, nil
}

func resolvePinnedWorkflowRefs(cfg *Config, latestChange func(string) (string, []byte, error)) error {
	for i := range cfg.Repositories {
		for j := range cfg.Repositories[i].Workflows {
			wf := &cfg.Repositories[i].Workflows[j]
			if !wf.PinToLatestChange {
				continue
			}
			const prefix = "blinklabs-io/actions/"
			workflowPath := strings.TrimSuffix(wf.ReusableWorkflow, "@main")
			if !strings.HasPrefix(workflowPath, prefix+".github/workflows/") ||
				workflowPath == wf.ReusableWorkflow {
				return fmt.Errorf("%s %s: pin_to_latest_change requires an actions workflow at main",
					cfg.Repositories[i].Name, wf.DestinationFile)
			}
			if os.Getenv("GITHUB_REPOSITORY") != "blinklabs-io/actions" || os.Getenv("GITHUB_REF") != "refs/heads/main" {
				return errors.New("pin_to_latest_change requires governance on actions/main")
			}
			sha, contents, err := latestChange(strings.TrimPrefix(workflowPath, prefix))
			if err != nil {
				return fmt.Errorf("%s %s: find workflow revision: %w", cfg.Repositories[i].Name, wf.DestinationFile, err)
			}
			if !commitSHAPattern.MatchString(sha) {
				return fmt.Errorf("%s %s: workflow revision is not a full SHA", cfg.Repositories[i].Name, wf.DestinationFile)
			}
			var source struct {
				On yaml.Node `yaml:"on"`
			}
			if err := yaml.Unmarshal(contents, &source); err != nil {
				return fmt.Errorf("%s %s: parse pinned workflow: %w", cfg.Repositories[i].Name, wf.DestinationFile, err)
			}
			if !declaresWorkflowCall(source.On) {
				return fmt.Errorf("%s %s: pinned workflow does not declare workflow_call", cfg.Repositories[i].Name, wf.DestinationFile)
			}
			wf.ReusableWorkflow = workflowPath + "@" + sha
			wf.PinToLatestChange = false
		}
	}
	return nil
}

func declaresWorkflowCall(on yaml.Node) bool {
	switch on.Kind {
	case yaml.ScalarNode:
		return on.Value == "workflow_call"
	case yaml.SequenceNode:
		for _, event := range on.Content {
			if event.Kind == yaml.ScalarNode && event.Value == "workflow_call" {
				return true
			}
		}
	case yaml.MappingNode:
		for i := 0; i < len(on.Content); i += 2 {
			if on.Content[i].Value == "workflow_call" {
				return true
			}
		}
	}
	return false
}

var managedConfigName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

func validateManagedConfigs(configs map[string]string) error {
	for name, raw := range configs {
		var object map[string]json.RawMessage
		if !managedConfigName.MatchString(name) || json.Unmarshal([]byte(raw), &object) != nil || object == nil {
			return fmt.Errorf("managed config %q must have a safe name and a JSON object", name)
		}
	}
	return nil
}

func syncWorkflows(ctx context.Context, client *github.Client, owner, repo string, workflows []WorkflowConfig, dependabotConfig ...string) error {
	dependabot := ""
	if len(dependabotConfig) > 0 {
		dependabot = dependabotConfig[0]
	}
	return syncWorkflowsWithConfigs(ctx, client, owner, repo, workflows, dependabot, nil)
}

func syncWorkflowsWithConfigs(ctx context.Context, client *github.Client, owner, repo string, workflows []WorkflowConfig, dependabot string, configs map[string]string) error {
	if err := validateManagedConfigs(configs); err != nil {
		return err
	}
	// Fetch repo info once to get the actual default branch name.
	repoInfo, _, err := client.Repositories.Get(ctx, owner, repo)
	if err != nil || repoInfo == nil || repoInfo.GetDefaultBranch() == "" {
		syncLogf(ctx, "  Error getting repo info: %v\n", err)
		if report := reportFromContext(ctx); report != nil {
			report.change("managed files", "repository", "", "").status = "unchecked"
		}
		return errors.New("could not observe repository for managed files")
	}
	// Dingo skips the provisioning check, so verify the target with its scoped token.
	if isDingo(owner, repo) && !strings.EqualFold(repoInfo.GetFullName(), owner+"/"+repo) {
		return errors.New("unexpected Dingo workflow repository")
	}
	defaultBranch := repoInfo.GetDefaultBranch()

	tmpl, err := buildWorkflowTemplate("templates/workflow.tmpl")
	if err != nil {
		syncLogf(ctx, "  Template compilation error: %v\n", err)
		if report := reportFromContext(ctx); report != nil {
			report.change("managed files", "template", "", "").status = "unchecked"
		}
		return errors.New("could not load workflow template")
	}

	standalone, pipelines := groupPipelines(workflows)

	// Every managed file change this repository needs is staged here and written
	// as one commit, so a reconciliation that touches several files starts one
	// CI run instead of one run per file.
	ref, _, err := client.Git.GetRef(ctx, owner, repo, "heads/"+defaultBranch)
	if err != nil || ref == nil || ref.GetObject() == nil || ref.GetObject().GetSHA() == "" {
		if report := reportFromContext(ctx); report != nil {
			report.change("managed files", "default branch", "", "").status = "unchecked"
		}
		return errors.New("could not observe managed-file base revision")
	}
	batch := &commitBatch{baseCommitSHA: ref.GetObject().GetSHA(), repositoryID: repoInfo.GetNodeID()}

	for _, wf := range standalone {
		desiredContent, err := renderWorkflow(tmpl, wf)
		if err != nil {
			syncLogf(ctx, "  Render error for %s: %v\n", wf.DestinationFile, err)
			reportManagedFile(ctx, batch, wf.DestinationFile, "", "", "unchecked")
			batch.failed = true
			continue
		}
		stageWorkflowFile(ctx, client, owner, repo, batch, wf.DestinationFile, desiredContent)
		stageRemovals(ctx, client, owner, repo, batch, supersededStandaloneWorkflowPaths(wf, workflows))
	}

	if len(pipelines) > 0 {
		pipelineTmpl, perr := buildWorkflowTemplate("templates/pipeline.tmpl")
		if perr != nil {
			syncLogf(ctx, "  Pipeline template compilation error: %v\n", perr)
			reportManagedFile(ctx, batch, "pipeline template", "", "", "unchecked")
			batch.failed = true
			_ = flushBatch(ctx, client, owner, repo, defaultBranch, batch)
			return errors.New("could not load pipeline template")
		}
		for _, members := range pipelines {
			desiredContent, rerr := renderPipeline(pipelineTmpl, members)
			if rerr != nil {
				syncLogf(ctx, "  Render error for pipeline %s: %v\n", members[0].Pipeline, rerr)
				// Keep the batch atomic when any desired pipeline cannot render.
				reportManagedFile(ctx, batch, members[0].Pipeline, "", "", "unchecked")
				batch.failed = true
				continue
			}
			// Stage the pipeline and the removal of the wrappers it supersedes
			// together. They land in the same commit, so the wrappers can never
			// be dropped without the pipeline that replaces them being written
			// in the same push: the repository is never left with no CI.
			stageWorkflowFile(ctx, client, owner, repo, batch, members[0].Pipeline, desiredContent)
			stageRemovals(ctx, client, owner, repo, batch, supersededWorkflowPaths(members, workflows))
		}
	}

	// Dingo's two-file PR cannot include deletions or unrelated wrappers.
	if !isDingo(owner, repo) {
		stageRemovals(ctx, client, owner, repo, batch, obsoleteIssueCloseWorkflowPaths)
		stageObsoleteFanoutWrapper(ctx, client, owner, repo, batch, workflows)
	}
	if dependabot != "" {
		stageManagedFile(ctx, client, owner, repo, batch, ".github/dependabot.yml", []byte(dependabot))
	}
	configNames := make([]string, 0, len(configs))
	for name := range configs {
		configNames = append(configNames, name)
	}
	sort.Strings(configNames)
	for _, name := range configNames {
		var compact bytes.Buffer
		if err := json.Compact(&compact, []byte(configs[name])); err != nil {
			return fmt.Errorf("managed config %q: %w", name, err)
		}
		compact.WriteByte('\n')
		stageManagedFile(ctx, client, owner, repo, batch, ".github/governance/"+name+".json", compact.Bytes())
	}

	return flushBatch(ctx, client, owner, repo, defaultBranch, batch)
}

// stageManagedFile stages a managed file only when its contents differ from the
// repository's current version.
func stageManagedFile(
	ctx context.Context,
	client *github.Client,
	owner, repo string,
	batch *commitBatch,
	path string,
	desiredContent []byte,
) {
	fileContent, _, _, err := client.Repositories.GetContents(ctx, owner, repo, path, batch.contentOptions())
	if err == nil {
		if fileContent == nil {
			reportManagedFile(ctx, batch, path, "", "", "unchecked")
			syncLogf(ctx, "  Error reading managed file %s: path is not a file\n", path)
			batch.failed = true
			return
		}
		existingContent, decErr := fileContent.GetContent()
		if decErr != nil {
			reportManagedFile(ctx, batch, path, "", "", "unchecked")
			syncLogf(ctx, "  Error decoding %s: %v\n", path, decErr)
			batch.failed = true
			return
		}
		if existingContent == string(desiredContent) {
			reportManagedFile(ctx, batch, path, "", "", "matched")
			syncLogf(ctx, "✅ Managed file %s matches perfectly. Skipping push.\n", path)
			return
		}
		syncLogf(ctx, "  Drift detected in %s. Staging update...\n", path)
		reportManagedFile(ctx, batch, path, fileDigest([]byte(existingContent)), fileDigest(desiredContent), "pending")
		batch.upsert(path, desiredContent, fmt.Sprintf("update %s", path))
		return
	}
	if !isNotFound(err) {
		reportManagedFile(ctx, batch, path, "", "", "unchecked")
		syncLogf(ctx, "  Error reading managed file %s: %v\n", path, err)
		batch.failed = true
		return
	}

	syncLogf(ctx, "  Staging creation of missing managed file %s...\n", path)
	reportManagedFile(ctx, batch, path, "absent", fileDigest(desiredContent), "pending")
	batch.upsert(path, desiredContent, fmt.Sprintf("add %s", path))
}

// stageWorkflowFile stages one generated workflow file for the aggregated
// commit, skipping it when the repository already holds exactly that content so
// an unchanged run produces no commit at all.
func stageWorkflowFile(
	ctx context.Context,
	client *github.Client,
	owner, repo string,
	batch *commitBatch,
	destinationFile string,
	desiredContent []byte,
) {
	path := fmt.Sprintf(".github/workflows/%s", destinationFile)
	fileContent, _, _, err := client.Repositories.GetContents(ctx, owner, repo, path, batch.contentOptions())

	if err != nil && !isNotFound(err) {
		reportManagedFile(ctx, batch, path, "", "", "unchecked")
		syncLogf(ctx, "  Error reading workflow file %s: %v\n", path, err)
		batch.failed = true
		return
	}
	if err == nil {
		if fileContent == nil {
			reportManagedFile(ctx, batch, path, "", "", "unchecked")
			syncLogf(ctx, "  Error reading workflow file %s: path is not a file\n", path)
			batch.failed = true
			return
		}
		// File exists — GetContent() already returns the decoded string.
		existingContent, decErr := fileContent.GetContent()
		if decErr != nil {
			reportManagedFile(ctx, batch, path, "", "", "unchecked")
			syncLogf(ctx, "  Error decoding %s: %v\n", path, decErr)
			batch.failed = true
			return
		}
		if existingContent == string(desiredContent) {
			reportManagedFile(ctx, batch, path, "", "", "matched")
			syncLogf(ctx, "✅ Workflow file %s matches perfectly. Skipping push.\n", destinationFile)
			return
		}
		syncLogf(ctx, "  Drift detected in %s. Staging update...\n", destinationFile)
		reportManagedFile(ctx, batch, path, fileDigest([]byte(existingContent)), fileDigest(desiredContent), "pending")
		batch.upsert(path, desiredContent, fmt.Sprintf("update %s", destinationFile))
		return
	}

	// File does not exist — stage its creation.
	syncLogf(ctx, "  Staging creation of missing workflow file %s...\n", destinationFile)
	reportManagedFile(ctx, batch, path, "absent", fileDigest(desiredContent), "pending")
	batch.upsert(path, desiredContent, fmt.Sprintf("add %s", destinationFile))
}

// stageRemovals stages the deletion of generated files that are no longer
// wanted into the aggregated commit. A file that is already gone (404) is
// skipped, so this is safe to run on every reconciliation and adds nothing to
// the commit when there is nothing to remove.
func stageRemovals(
	ctx context.Context,
	client *github.Client,
	owner, repo string,
	batch *commitBatch,
	paths []string,
) {
	for _, workflowPath := range paths {
		fileContent, _, _, getErr := client.Repositories.GetContents(ctx, owner, repo, workflowPath, batch.contentOptions())
		if getErr != nil {
			if isNotFound(getErr) {
				continue
			}
			reportManagedFile(ctx, batch, workflowPath, "", "", "unchecked")
			syncLogf(ctx, "  Error checking %s for cleanup: %v\n", workflowPath, getErr)
			batch.failed = true
			return
		}
		if fileContent == nil || fileContent.SHA == nil {
			reportManagedFile(ctx, batch, workflowPath, "", "", "unchecked")
			syncLogf(ctx, "  Error checking %s for cleanup: path is not a file\n", workflowPath)
			batch.failed = true
			return
		}

		syncLogf(ctx, "  Staging removal of %s...\n", workflowPath)
		reportManagedFile(ctx, batch, workflowPath, "git blob: "+fileContent.GetSHA(), "absent", "pending")
		batch.remove(workflowPath, fmt.Sprintf(
			"remove %s", strings.TrimPrefix(workflowPath, ".github/workflows/"),
		))
	}
}

// obsoleteIssueCloseWorkflowPaths are legacy wrappers that are no longer
// needed in downstream repositories after reusable-workflow migration changes.
var obsoleteIssueCloseWorkflowPaths = []string{
	".github/workflows/update-issue-on-close.yml",
	".github/workflows/test-issue-on-close.yml",
}

// fileOp is one staged change to a repository's tree: a content write, or a
// deletion when remove is set.
type fileOp struct {
	path    string
	content []byte
	remove  bool
}

// commitBatch accumulates every file change the engine wants to make to one
// repository during a single reconciliation so they can be written as one
// commit. The Contents API commits per file, which turned a run that touched N
// files into N commits and N CI runs; batching to one commit per repo replaces
// that fan-out with a single run.
type commitBatch struct {
	failed        bool
	ops           []fileOp
	summary       []string
	reportEntries []*driftEntry
	baseCommitSHA string
	repositoryID  string
}

func (b *commitBatch) contentOptions() *github.RepositoryContentGetOptions {
	if b.baseCommitSHA == "" {
		return nil
	}
	return &github.RepositoryContentGetOptions{Ref: b.baseCommitSHA}
}

// upsert stages writing content to path. desc is a short line for the commit body.
func (b *commitBatch) upsert(path string, content []byte, desc string) {
	b.ops = append(b.ops, fileOp{path: path, content: content})
	b.summary = append(b.summary, desc)
}

// remove stages deleting path. desc is a short line for the commit body.
func (b *commitBatch) remove(path, desc string) {
	b.ops = append(b.ops, fileOp{path: path, remove: true})
	b.summary = append(b.summary, desc)
}

// message renders the aggregated commit message: a fixed title plus one bullet
// per staged change so the single commit still records what it touched.
func (b *commitBatch) message() string {
	const title = "chore: sync managed files"
	if len(b.summary) == 0 {
		return title
	}
	var sb strings.Builder
	sb.WriteString(title)
	sb.WriteString("\n")
	for _, s := range b.summary {
		sb.WriteString("\n- ")
		sb.WriteString(s)
	}
	return sb.String()
}

// flushBatch writes every staged change as one commit on the default branch
// using the Git Data API (one tree, one commit, one ref update), so a
// reconciliation that touches many files starts a single CI run. An empty batch
// is a no-op. A failed lookup invalidates the entire batch so a replacement
// cannot be committed without all of its required deletions.
func flushBatch(
	ctx context.Context,
	client *github.Client,
	owner, repo, defaultBranch string,
	batch *commitBatch,
) (result error) {
	defer func() {
		for _, entry := range batch.reportEntries {
			if batch.failed {
				entry.status = "skipped"
			} else if result != nil {
				entry.status = "failed"
			} else if isDingo(owner, repo) {
				entry.status = "pending"
			} else {
				entry.status = "corrected"
			}
		}
	}()
	if batch.failed {
		return errors.New("managed file observation failed")
	}
	if isDingo(owner, repo) {
		return syncDingoWorkflowPR(ctx, client, defaultBranch, batch)
	}
	if len(batch.ops) == 0 {
		return nil
	}

	ref, _, err := client.Git.GetRef(ctx, owner, repo, "heads/"+defaultBranch)
	if err != nil || ref == nil || ref.GetObject() == nil || ref.GetObject().GetSHA() == "" {
		syncLogf(ctx, "  Error reading %s ref: %v\n", defaultBranch, err)
		return errors.New("managed file update failed")
	}
	baseCommitSHA := ref.GetObject().GetSHA()
	if batch.baseCommitSHA != "" && baseCommitSHA != batch.baseCommitSHA {
		return errors.New("managed file base changed during reconciliation")
	}

	commitSHA, err := createManagedCommit(ctx, client, owner, repo, baseCommitSHA, batch, batch.message(), []*github.Commit{{SHA: github.String(baseCommitSHA)}})
	if err != nil {
		return err
	}

	// Recheck the default branch and publish only if its observed head is unchanged.
	latestRepo, _, err := client.Repositories.Get(ctx, owner, repo)
	if err != nil || latestRepo == nil || latestRepo.GetDefaultBranch() != defaultBranch {
		return errors.New("default branch changed during reconciliation")
	}
	repositoryID := batch.repositoryID
	if repositoryID == "" {
		repositoryID = latestRepo.GetNodeID()
	}
	if err := updateManagedRef(ctx, client, repositoryID, defaultBranch, baseCommitSHA, commitSHA); err != nil {
		if report := reportFromContext(ctx); report != nil {
			var statusErr *refHTTPError
			if errors.As(err, &statusErr) {
				report.diagnostic(fmt.Sprintf("atomic ref update returned HTTP %d", statusErr.status))
			} else {
				report.diagnostic("atomic ref update failed")
			}
		}
		syncLogf(ctx, "  Error updating branch ref: %v\n", err)
		return errors.New("managed file update failed")
	}

	if report := reportFromContext(ctx); report != nil && report.active.public {
		for _, entry := range batch.reportEntries {
			entry.commit = commitSHA
		}
	}
	syncLogf(ctx,
		"✅ Committed %d managed file change(s) to %s/%s@%s in one commit.\n",
		len(batch.ops), owner, repo, defaultBranch,
	)
	return nil
}

func createManagedCommit(ctx context.Context, client *github.Client, owner, repo, baseCommitSHA string, batch *commitBatch, message string, parents []*github.Commit) (string, error) {
	baseCommit, _, err := client.Git.GetCommit(ctx, owner, repo, baseCommitSHA)
	if err != nil || baseCommit.GetTree().GetSHA() == "" {
		if report := reportFromContext(ctx); report != nil {
			report.diagnostic("managed file base commit lookup failed")
		}
		syncLogf(ctx, "  Error reading base commit: %v\n", err)
		return "", errors.New("managed file update failed")
	}
	baseTreeSHA := baseCommit.GetTree().GetSHA()

	entries := make([]*github.TreeEntry, 0, len(batch.ops))
	for _, op := range batch.ops {
		entry := &github.TreeEntry{
			Path: github.String(op.path),
			Mode: github.String("100644"),
			Type: github.String("blob"),
		}
		if !op.remove {
			// Leaving both Content and SHA nil is how a deletion is expressed:
			// go-github's CreateTree turns such an entry into one that
			// serializes "sha":null, which the Git Data API reads as "remove
			// this path". Setting Content is what makes this a write instead.
			entry.Content = github.String(string(op.content))
		}
		entries = append(entries, entry)
	}

	if report := reportFromContext(ctx); report != nil {
		for _, entry := range batch.reportEntries {
			if err := report.checkpoint(entry); err != nil {
				batch.failed = true
				return "", errors.New("could not record planned managed file changes")
			}
		}
	}
	newTree, _, err := client.Git.CreateTree(ctx, owner, repo, baseTreeSHA, entries)
	if err != nil || newTree.GetSHA() == "" {
		if report := reportFromContext(ctx); report != nil {
			report.diagnostic("managed file tree creation failed")
		}
		syncLogf(ctx, "  Error creating tree: %v\n", err)
		return "", errors.New("managed file update failed")
	}

	commit := &github.Commit{
		Message: github.String(message),
		Tree:    newTree,
		Parents: parents,
	}
	newCommit, _, err := client.Git.CreateCommit(ctx, owner, repo, commit, nil)
	if err != nil || newCommit == nil || newCommit.GetSHA() == "" {
		if report := reportFromContext(ctx); report != nil {
			report.diagnostic("managed file commit creation failed")
		}
		syncLogf(ctx, "  Error creating commit: %v\n", err)
		return "", errors.New("managed file update failed")
	}

	return newCommit.GetSHA(), nil
}
