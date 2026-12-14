package main

import (
	"strings"
	"testing"
)

func TestRenderSharedWorkflowRefPolicy(t *testing.T) {
	sha := strings.Repeat("a", 40)
	read := map[string]string{"contents": "read"}
	write := map[string]string{"contents": "read", "packages": "write"}
	secrets := map[string]string{"key": "PUBLISH_KEY"}
	for _, tc := range []struct {
		name, ref            string
		permissions, secrets map[string]string
		allowed              bool
	}{
		{"read only", "main", read, nil, true},
		{"read with disabled scope", "main", map[string]string{"contents": "read", "packages": "none"}, nil, true},
		{"no explicit permissions", "main", nil, nil, false},
		{"unknown access", "main", map[string]string{"contents": "unexpected"}, nil, false},
		{"mapped secret", "main", read, secrets, false},
		{"package write", "main", write, nil, false},
		{"token minting", "main", map[string]string{"id-token": "write"}, nil, false},
		{"pinned release", sha, write, secrets, true},
		{"pinned read", sha, read, nil, true},
		{"short pin", sha[:39], write, nil, false},
		{"non hex pin", strings.Repeat("z", 40), read, secrets, false},
		{"other branch", "next", read, nil, false},
		{"version tag", "v1", read, secrets, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wf := WorkflowConfig{
				DestinationFile: "verify.yml", WorkflowName: "verify",
				ReusableWorkflow: "blinklabs-io/shared-actions/.github/workflows/reuseable-flutter.yml@" + tc.ref,
				Triggers:         map[string]interface{}{"push": map[string]interface{}{"tags": []interface{}{"v*"}}},
				Permissions:      tc.permissions, Secrets: tc.secrets,
			}
			standalone, err := newWorkflowTemplate(t)
			if err != nil {
				t.Fatal(err)
			}
			_, singleErr := renderWorkflow(standalone, wf)
			wf.Pipeline = "ci.yml"
			wf.PipelineName = "CI"
			_, pipelineErr := renderPipeline(newPipelineTemplate(t), []WorkflowConfig{wf})
			for mode, got := range map[string]error{"workflow": singleErr, "pipeline": pipelineErr} {
				if tc.allowed && got != nil {
					t.Errorf("%s: %v", mode, got)
				}
				if !tc.allowed && (got == nil || !strings.Contains(got.Error(), "full commit SHA")) {
					t.Errorf("%s: expected refusal to render an unsafe shared workflow ref, got %v", mode, got)
				}
			}
		})
	}
}
