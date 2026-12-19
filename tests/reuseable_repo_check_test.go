package workflows

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type repoCheckWorkflow struct {
	On struct {
		WorkflowCall struct {
			Inputs map[string]struct {
				Required bool   `yaml:"required"`
				Type     string `yaml:"type"`
				Default  any    `yaml:"default"`
			} `yaml:"inputs"`
		} `yaml:"workflow_call"`
	} `yaml:"on"`
	Permissions map[string]string `yaml:"permissions"`
	Jobs        map[string]struct {
		Steps []struct {
			Name string            `yaml:"name"`
			Uses string            `yaml:"uses"`
			With map[string]any    `yaml:"with"`
			Env  map[string]string `yaml:"env"`
			Run  string            `yaml:"run"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}

func readRepoCheckWorkflow(t *testing.T) repoCheckWorkflow {
	t.Helper()
	data, err := os.ReadFile("../.github/workflows/reuseable-repo-check.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow repoCheckWorkflow
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}
	return workflow
}

func TestRepoCheckDeclaresItsContract(t *testing.T) {
	t.Parallel()
	workflow := readRepoCheckWorkflow(t)
	command, ok := workflow.On.WorkflowCall.Inputs["command"]
	if !ok || !command.Required || command.Type != "string" {
		t.Fatalf("command input = %+v, want a required string", command)
	}
	timeout, ok := workflow.On.WorkflowCall.Inputs["timeout-minutes"]
	if !ok || timeout.Required || timeout.Type != "number" {
		t.Fatalf("timeout-minutes input = %+v, want an optional number", timeout)
	}
	if timeout.Default != 10 {
		t.Fatalf("timeout-minutes default = %v, want 10", timeout.Default)
	}
	checkedOut := false
	for _, step := range workflow.Jobs["repo-check"].Steps {
		if !strings.HasPrefix(step.Uses, "actions/checkout@") {
			continue
		}
		checkedOut = true
		if step.With["persist-credentials"] != false {
			t.Fatalf("checkout persist-credentials = %v, want false", step.With["persist-credentials"])
		}
	}
	if !checkedOut {
		t.Fatal("checkout step not found")
	}
	if len(workflow.Permissions) != 1 || workflow.Permissions["contents"] != "read" {
		t.Fatalf("permissions = %v, want contents read only", workflow.Permissions)
	}
}

func TestRepoCheckPassesCommandOnlyThroughTheEnvironment(t *testing.T) {
	t.Parallel()
	for _, step := range readRepoCheckWorkflow(t).Jobs["repo-check"].Steps {
		if step.Name != "Run check" {
			continue
		}
		if step.Env["CHECK_COMMAND"] != "${{ inputs.command }}" {
			t.Fatalf("CHECK_COMMAND = %q, want the command input", step.Env["CHECK_COMMAND"])
		}
		if strings.Contains(step.Run, "${{") {
			t.Fatalf("run script contains an expression: %s", step.Run)
		}
		return
	}
	t.Fatal("Run check step not found")
}

func TestRepoCheckRunsTheCommandAndFailsOnEmptyOrFailing(t *testing.T) {
	t.Parallel()
	var script string
	for _, step := range readRepoCheckWorkflow(t).Jobs["repo-check"].Steps {
		if step.Name == "Run check" {
			script = step.Run
		}
	}
	if script == "" {
		t.Fatal("Run check step not found")
	}
	for _, tc := range []struct {
		name, command string
		pass          bool
	}{
		{"succeeding command", "true", true},
		{"failing command", "false", false},
		{"failure inside a pipeline", "false | cat", false},
		{"unset variable", "echo \"$UNSET_CHECK_VARIABLE\"", false},
		{"empty command", "", false},
		{"blank command", " \t\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cmd := exec.CommandContext(t.Context(), "bash", "-e", "-c", script)
			cmd.Env = append(os.Environ(), "CHECK_COMMAND="+tc.command)
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.pass {
				t.Fatalf("pass=%t, want %t: %s", err == nil, tc.pass, out)
			}
		})
	}
}
