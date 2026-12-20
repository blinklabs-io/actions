package main

import (
	"maps"
	"strings"
	"testing"
)

// With no explicit permissions a caller inherits the repository default.
// With a partial block, missing scopes become none even for nested checkouts.
func TestConfiguredPermissionsGrantContents(t *testing.T) {
	cfg := loadRealConfig(t)
	for _, repo := range cfg.Repositories {
		for _, wf := range repo.Workflows {
			if repo.SyncPaused && len(wf.Permissions) == 0 {
				continue
			}
			if got := wf.Permissions["contents"]; got != "read" && got != "write" {
				t.Errorf("%s %s: permissions %v omit contents", repo.Name, wf.DestinationFile, wf.Permissions)
			}
		}
	}
}

func TestManagedWorkflowPermissionBoundaries(t *testing.T) {
	for _, repo := range loadRealConfig(t).Repositories {
		if repo.SyncPaused {
			continue
		}
		for _, wf := range repo.Workflows {
			path, _, _ := strings.Cut(wf.ReusableWorkflow, "@")
			want := map[string]string{"contents": "read"}
			switch {
			case strings.HasSuffix(path, "/reuseable-package-validate.yml"), strings.HasSuffix(path, "/reuseable-flutter.yml"):
			case strings.HasSuffix(path, "/reuseable-govulncheck.yml"):
				// The optional gosec job declares this scope even when skipped.
				want["security-events"] = "write"
			case strings.HasSuffix(path, "/reuseable-publish.yml"),
				strings.HasSuffix(path, "/reuseable-publish-docker-multiarch.yml"),
				strings.HasSuffix(path, "/reuseable-publish-desktop.yml"):
				want = map[string]string{
					"contents": "write", "attestations": "write", "packages": "write",
					"id-token": "write", "security-events": "write",
				}
			default:
				continue
			}
			if !maps.Equal(wf.Permissions, want) {
				t.Errorf("%s %s permissions %v, want %v", repo.Name, wf.DestinationFile, wf.Permissions, want)
			}
		}
	}
}
