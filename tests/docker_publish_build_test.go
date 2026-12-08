package workflows

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestDockerPublishBuildValidation(t *testing.T) {
	action := readCompositeAction(t, "../docker-publish-build/action.yml")
	scripts := make(map[string]string)
	for _, step := range action.Runs.Steps {
		scripts[step.Name] = step.Run
	}
	tests := []struct {
		name, script, publish, archive, digest string
		pass                                   bool
	}{
		{"publish", "Validate image export mode", "true", "", "", true},
		{"archive", "Validate image export mode", "false", "/tmp/image.oci", "", true},
		{"invalid mode", "Validate image export mode", "yes", "", "", false},
		{"publish with archive", "Validate image export mode", "true", "/tmp/image.oci", "", false},
		{"missing archive", "Validate image export mode", "false", "", "", false},
		{"valid digest", "Verify image digest", "", "", "sha256:" + strings.Repeat("a", 64), true},
		{"missing digest", "Verify image digest", "", "", "", false},
		{"invalid digest", "Verify image digest", "", "", "sha256:not-a-digest", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			script := scripts[tc.script]
			if script == "" {
				t.Fatal("validation step is missing")
			}
			cmd := exec.CommandContext(t.Context(), "bash", "-e", "-o", "pipefail", "-c", script)
			cmd.Env = append(os.Environ(), "PUBLISH="+tc.publish, "ARCHIVE="+tc.archive, "DIGEST="+tc.digest)
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.pass {
				t.Fatalf("pass=%t, want %t: %s", err == nil, tc.pass, out)
			}
		})
	}
}
