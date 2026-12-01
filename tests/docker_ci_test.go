package workflows

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type dockerCIWorkflow struct {
	Jobs map[string]struct {
		Needs []string
		If    string
		Steps []struct {
			Name string
			Run  string
			Env  map[string]string
		}
	}
}

func loadDockerCIWorkflow(t *testing.T) dockerCIWorkflow {
	t.Helper()
	data, err := os.ReadFile("../.github/workflows/reuseable-ci-docker-multiarch.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow dockerCIWorkflow
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}
	return workflow
}

func TestDockerCIPreBuildScript(t *testing.T) {
	workflow := loadDockerCIWorkflow(t)
	var script string
	for _, step := range workflow.Jobs["pre-build"].Steps {
		if step.Run != "" {
			script = step.Run
		}
	}
	if script == "" {
		t.Fatal("pre-build job must run the configured script")
	}

	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	if err := os.Mkdir(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	for path, body := range map[string]string{
		"workspace/check image.sh":   `printf 'checked image'`,
		"workspace/fail.sh":          `exit 17`,
		"workspace/command-fails.sh": "false\nprintf 'masked failure'",
		"workspace/pipe-fails.sh":    "false | true\nprintf 'masked failure'",
		"outside.sh":                 `printf 'escaped checkout'`,
	} {
		if err := os.WriteFile(filepath.Join(root, path), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("../outside.sh", filepath.Join(workspace, "outside-link.sh")); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, path, output string
		status             int
	}{
		{"workspace script", "check image.sh", "checked image", 0},
		{"manifest failure", "fail.sh", "", 17},
		{"failed command before success", "command-fails.sh", "", 1},
		{"failed pipeline before success", "pipe-fails.sh", "", 1},
		{"missing script", "missing.sh", "must resolve to a file inside the checkout", 1},
		{"parent traversal", "../outside.sh", "must resolve to a file inside the checkout", 1},
		{"symlink escape", "outside-link.sh", "must resolve to a file inside the checkout", 1},
		{"absolute path", filepath.Join(workspace, "fail.sh"), "must resolve to a file inside the checkout", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "bash", "-euo", "pipefail", "-c", script)
			cmd.Dir = workspace
			cmd.Env = append(os.Environ(), "GITHUB_WORKSPACE="+workspace, "PRE_BUILD_SCRIPT="+tc.path)
			out, err := cmd.CombinedOutput()
			status := 0
			if err != nil {
				exit, ok := err.(*exec.ExitError)
				if !ok {
					t.Fatalf("run Bash: %v", err)
				}
				status = exit.ExitCode()
			}
			if status != tc.status || !strings.Contains(string(out), tc.output) || strings.Contains(string(out), "escaped checkout") {
				t.Fatalf("status = %d, output = %q, want %d and %q", status, out, tc.status, tc.output)
			}
		})
	}
}

func TestDockerCIBuildChecksGateOnPreBuild(t *testing.T) {
	workflow := loadDockerCIWorkflow(t)
	if condition := workflow.Jobs["pre-build"].If; condition != "inputs.pre-build-script != ''" {
		t.Fatalf("pre-build condition = %q, want the job to run only when a script is configured", condition)
	}
	build := workflow.Jobs["build"]
	if len(build.Needs) != 1 || build.Needs[0] != "pre-build" {
		t.Fatalf("build dependencies = %v, want [pre-build]", build.Needs)
	}
	if build.If != "${{ !cancelled() }}" {
		t.Fatalf("build condition = %q, want build checks to run after a failure or skip", build.If)
	}
	if len(build.Steps) == 0 || build.Steps[0].Name != "Require successful pre-build check" {
		t.Fatal("build must check the pre-build result before checkout or Docker setup")
	}
	gate := build.Steps[0]
	if gate.Env["PRE_BUILD_RESULT"] != "${{ needs.pre-build.result }}" ||
		gate.Env["PRE_BUILD_SCRIPT"] != "${{ inputs.pre-build-script }}" {
		t.Fatal("build gate must use the pre-build result and configured script")
	}
	for _, tc := range []struct {
		name, script, result string
		pass                 bool
	}{
		{"successful pre-build", "check.sh", "success", true},
		{"optional pre-build omitted", "", "skipped", true},
		{"failed pre-build", "check.sh", "failure", false},
		{"configured pre-build skipped", "check.sh", "skipped", false},
		{"unexpected failure without a script", "", "failure", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "bash", "-euo", "pipefail", "-c", gate.Run)
			cmd.Env = append(os.Environ(), "PRE_BUILD_RESULT="+tc.result, "PRE_BUILD_SCRIPT="+tc.script)
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.pass || (!tc.pass && !strings.Contains(string(out), "pre-build check must succeed")) {
				t.Fatalf("build gate pass = %t, want %t (%v)\n%s", err == nil, tc.pass, err, out)
			}
		})
	}
}
