package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/google/go-github/v60/github"
)

func driftSet(values []string) string {
	values = append([]string{}, values...)
	sort.Strings(values)
	encoded, _ := json.Marshal(values)
	return string(encoded)
}

// Refuse replacement updates if they could remove protection that is outside
// the configuration model. The API replaces the complete protection object.
func hasUnmanagedProtection(p *github.Protection) bool {
	if p == nil {
		return false
	}
	if p.BlockCreations != nil && p.BlockCreations.GetEnabled() || p.AllowForkSyncing != nil && p.AllowForkSyncing.GetEnabled() {
		return true
	}
	if r := p.RequiredPullRequestReviews; r != nil {
		if r.RequireLastPushApproval {
			return true
		}
		if d := r.DismissalRestrictions; d != nil && (len(d.Users) > 0 || len(d.Teams) > 0 || len(d.Apps) > 0) {
			return true
		}
	}
	if s := p.RequiredStatusChecks; s != nil && s.Checks != nil {
		for _, check := range *s.Checks {
			if check != nil && check.AppID != nil && *check.AppID != -1 {
				return true
			}
		}
	}
	return false
}

// An arbitrary 404 can also indicate missing access or a missing branch.
func branchIsUnprotected(err error) bool {
	if errors.Is(err, github.ErrBranchNotProtected) {
		return true
	}
	var response *github.ErrorResponse
	return errors.As(err, &response) && response.Response != nil &&
		response.Response.StatusCode == http.StatusNotFound && response.Message == "Branch not protected"
}

// branchProtectionDiff compares the fields governed by the branch configuration.
func branchProtectionDiff(current *github.Protection, desired BranchProtection) (string, string) {
	var before, after []string
	add := func(name, old, new string) {
		if old != new {
			before = append(before, name+": "+old)
			after = append(after, name+": "+new)
		}
	}
	if current == nil {
		add("protection", "absent", "configured")
		current = &github.Protection{}
	}
	checks, strict := []string(nil), false
	if c := current.GetRequiredStatusChecks(); c != nil {
		if c.Contexts != nil {
			checks = *c.Contexts
		} else if c.Checks != nil {
			for _, check := range *c.Checks {
				if check != nil {
					checks = append(checks, check.Context)
				}
			}
		}
		strict = c.Strict
	}
	add("required_status_checks", driftSet(checks), driftSet(desired.RequiredStatusChecks))
	add("require_up_to_date", strconv.FormatBool(strict), strconv.FormatBool(desired.RequireUpToDate))
	reviews := current.GetRequiredPullRequestReviews()
	wantReviews := !desired.BypassPullRequest
	add("require_pull_request_reviews", strconv.FormatBool(reviews != nil), strconv.FormatBool(wantReviews))
	if wantReviews {
		var approvals int
		var dismiss, codeOwners bool
		var users, teams, apps []string
		if reviews != nil {
			approvals = reviews.RequiredApprovingReviewCount
			dismiss = reviews.DismissStaleReviews
			codeOwners = reviews.RequireCodeOwnerReviews
			if b := reviews.BypassPullRequestAllowances; b != nil {
				for _, u := range b.Users {
					users = append(users, u.GetLogin())
				}
				for _, t := range b.Teams {
					teams = append(teams, t.GetSlug())
				}
				for _, a := range b.Apps {
					apps = append(apps, a.GetSlug())
				}
			}
		}
		add("required_approving_review_count", strconv.Itoa(approvals), strconv.Itoa(desired.RequiredApprovingReviewCount))
		add("dismiss_stale_reviews", strconv.FormatBool(dismiss), strconv.FormatBool(desired.DismissStaleReviews))
		add("require_code_owner_reviews", strconv.FormatBool(codeOwners), strconv.FormatBool(desired.RequireCodeOwnerReviews))
		addActors := func(name string, old, new []string) {
			if driftSet(old) != driftSet(new) {
				before = append(before, fmt.Sprintf("%s: %d previous actor(s), names redacted", name, len(old)))
				after = append(after, fmt.Sprintf("%s: %d desired actor(s), names redacted", name, len(new)))
			}
		}
		addActors("bypass_actors_users", users, desired.BypassActorsUsers)
		addActors("bypass_actors_teams", teams, desired.BypassActorsTeams)
		addActors("bypass_actors_apps", apps, desired.BypassActorsApps)
	}
	boolField := func(name string, old, new bool) { add(name, strconv.FormatBool(old), strconv.FormatBool(new)) }
	boolField("enforce_admins", current.GetEnforceAdmins() != nil && current.GetEnforceAdmins().Enabled, desired.EnforceAdmins)
	boolField("allow_force_pushes", current.GetAllowForcePushes() != nil && current.GetAllowForcePushes().Enabled, desired.AllowForcePushes)
	boolField("allow_deletions", current.GetAllowDeletions() != nil && current.GetAllowDeletions().Enabled, desired.AllowDeletions)
	boolField("require_linear_history", current.GetRequireLinearHistory() != nil && current.GetRequireLinearHistory().Enabled, desired.RequireLinearHistory)
	boolField("required_conversation_resolution", current.GetRequiredConversationResolution() != nil && current.GetRequiredConversationResolution().Enabled, desired.RequiredConversationResolution)
	boolField("lock_branch", current.GetLockBranch() != nil && current.GetLockBranch().GetEnabled(), desired.LockBranch)
	return strings.Join(before, "\n"), strings.Join(after, "\n")
}

// REST replaces the complete restriction set. A missing restriction and a
// configured restriction with no allowed actors have different meanings.
func pushRestrictions(p *github.Protection) *github.BranchRestrictionsRequest {
	if p == nil || p.Restrictions == nil {
		return nil
	}
	r := p.Restrictions
	out := &github.BranchRestrictionsRequest{
		Users: make([]string, 0, len(r.Users)),
		Teams: make([]string, 0, len(r.Teams)),
		Apps:  make([]string, 0, len(r.Apps)),
	}
	for _, u := range r.Users {
		out.Users = append(out.Users, u.GetLogin())
	}
	for _, t := range r.Teams {
		out.Teams = append(out.Teams, t.GetSlug())
	}
	for _, a := range r.Apps {
		out.Apps = append(out.Apps, a.GetSlug())
	}
	sort.Strings(out.Users)
	sort.Strings(out.Teams)
	sort.Strings(out.Apps)
	return out
}

// REST can report enabled when the general branch rule is disabled. Only
// request the count needed to guard replacement, never the actor identities.
const forcePushRuleQuery = `query ForcePushRule($owner: String!, $repo: String!, $ref: String!) {
  repository(owner: $owner, name: $repo) {
    ref(qualifiedName: $ref) {
      branchProtectionRule {
        allowsForcePushes
        bypassForcePushAllowances(first: 1) { totalCount }
      }
    }
  }
}`

func observeBranchProtection(ctx context.Context, client *github.Client, owner, repo, branch string) (*github.Protection, int, error) {
	path := fmt.Sprintf("repos/%s/%s/branches/%s/protection", url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(branch))
	req, err := client.NewRequest(http.MethodGet, path, nil)
	if err != nil {
		return nil, 0, errors.New("could not prepare branch protection observation")
	}
	// The SDK uses a bool, which cannot distinguish false from a missing value.
	var raw struct {
		github.Protection
		ForcePushes *struct {
			Enabled *bool `json:"enabled"`
		} `json:"allow_force_pushes"`
	}
	res, err := client.Do(ctx, req, &raw)
	if err != nil && res != nil && res.StatusCode == http.StatusNotFound && branchIsUnprotected(err) {
		return nil, 0, nil
	}
	if err != nil || raw.ForcePushes == nil || raw.ForcePushes.Enabled == nil {
		return nil, 0, errors.New("could not observe branch protection")
	}
	current := &raw.Protection
	current.AllowForcePushes = &github.AllowForcePushes{Enabled: *raw.ForcePushes.Enabled}
	if !current.AllowForcePushes.Enabled {
		return current, 0, nil
	}
	body := struct {
		Query     string            `json:"query"`
		Variables map[string]string `json:"variables"`
	}{forcePushRuleQuery, map[string]string{"owner": owner, "repo": repo, "ref": "refs/heads/" + branch}}
	req, err = client.NewRequest(http.MethodPost, "graphql", body)
	if err != nil {
		return nil, 0, errors.New("could not prepare force-push check")
	}
	req.Header.Set("Accept", "application/json")
	var result struct {
		Data struct {
			Repository struct {
				Ref struct {
					BranchProtectionRule struct {
						AllowsForcePushes         *bool
						BypassForcePushAllowances struct{ TotalCount *int }
					}
				}
			}
		}
		Errors []json.RawMessage
	}
	if _, err := client.Do(ctx, req, &result); err != nil || len(result.Errors) > 0 {
		return nil, 0, errors.New("could not verify branch protection")
	}
	rule := result.Data.Repository.Ref.BranchProtectionRule
	count := rule.BypassForcePushAllowances.TotalCount
	if rule.AllowsForcePushes == nil || count == nil || *count < 0 || (!*rule.AllowsForcePushes && *count == 0) {
		return nil, 0, errors.New("incomplete or inconsistent force-push rule")
	}
	current.AllowForcePushes.Enabled = *rule.AllowsForcePushes
	return current, *count, nil
}
