package workflows

import (
	"go/constant"
	"go/token"
	"go/types"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestLinuxPackageContracts(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "python3", "linux_packages_test.py")
	cmd.Env = append(os.Environ(), "PYTHONDONTWRITEBYTECODE=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Linux package tests failed: %v\n%s", err, output)
	}
}

func TestLinuxPublisherRejectsPublicAndUntrustedEvents(t *testing.T) {
	data, err := os.ReadFile("../linux-packages/publish/action.yml")
	if err != nil {
		t.Fatal(err)
	}
	var action struct {
		Runs struct{ Steps []struct{ Name, Run string } }
	}
	if err := yaml.Unmarshal(data, &action); err != nil {
		t.Fatal(err)
	}
	if len(action.Runs.Steps) == 0 || action.Runs.Steps[0].Run == "" {
		t.Fatal("publication must guard the caller before loading credentials or tools")
	}
	guard := action.Runs.Steps[0].Run
	for _, tc := range []struct {
		name, private, ref, event string
		allowed                   bool
	}{
		{"private manual", "true", "refs/heads/main", "workflow_dispatch", true},
		{"private schedule", "true", "refs/heads/main", "schedule", true},
		{"public manual", "false", "refs/heads/main", "workflow_dispatch", false},
		{"private branch", "true", "refs/heads/feature", "workflow_dispatch", false},
		{"private PR", "true", "refs/pull/1/merge", "pull_request", false},
		{"private push", "true", "refs/heads/main", "push", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "bash", "-euc", guard)
			cmd.Env = append(os.Environ(), "PRIVATE="+tc.private, "REF="+tc.ref,
				"DEFAULT_BRANCH=main", "EVENT="+tc.event)
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.allowed {
				t.Fatalf("allowed=%t want %t: %s", err == nil, tc.allowed, out)
			}
		})
	}
}

func TestLinuxPackageVersionSelection(t *testing.T) {
	data, err := os.ReadFile("../.github/workflows/reuseable-build-linux-packages.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct{ Steps []struct{ ID, Run string } }
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}
	var script string
	for _, step := range workflow.Jobs["build"].Steps {
		if step.ID == "version" {
			script = step.Run
		}
	}
	if script == "" {
		t.Fatal("missing version resolver")
	}
	for _, tc := range []struct{ ref, version, publishable string }{
		{"refs/tags/v1.2.3", "1.2.3", "true"},
		{"refs/tags/v0.0.0", "0.0.0", "true"},
		{"refs/tags/v1.2.3-rc.1", "0.0.0", "false"},
		{"refs/heads/main", "0.0.0", "false"},
		{"refs/tags/v01.2.3", "0.0.0", "false"},
	} {
		t.Run(tc.ref, func(t *testing.T) {
			output := filepath.Join(t.TempDir(), "output")
			cmd := exec.CommandContext(t.Context(), "bash", "-euc", script)
			cmd.Env = append(os.Environ(), "REF="+tc.ref, "GITHUB_OUTPUT="+output)
			if data, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, data)
			}
			data, err := os.ReadFile(output)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != "version="+tc.version+"\npublishable="+tc.publishable+"\n" {
				t.Fatalf("unexpected resolver result: %s", data)
			}
		})
	}
}

func TestDesktopLinuxPackageFinalizationGate(t *testing.T) {
	workflow := loadDesktopWorkflow(t)
	job := workflow.Jobs["finalize-release"]
	for _, enabled := range []bool{false, true} {
		for _, packageResult := range []string{"success", "skipped", "failure", "cancelled"} {
			for _, failed := range []string{"", "create-draft-release", "build-binaries", "build-images", "build-image-manifest", "scan-images"} {
				expression := strings.ReplaceAll(job.If, "!cancelled()", "true")
				expression = strings.ReplaceAll(expression, "startsWith(github.ref, 'refs/tags/')", "true")
				expression = strings.ReplaceAll(expression, "inputs.linux-package-config == ''", strconv.FormatBool(!enabled))
				for name := range decodeNeeds(t, job.Needs) {
					result := "success"
					if name == "linux-packages" {
						result = packageResult
					} else if name == failed {
						result = "failure"
					}
					expression = strings.ReplaceAll(expression, "needs."+name+".result", strconv.Quote(result))
				}
				expression = strings.ReplaceAll(expression, "'", "\"")
				value, err := types.Eval(token.NewFileSet(), nil, token.NoPos, expression)
				if err != nil {
					t.Fatalf("evaluate release gate: %v", err)
				}
				want := failed == "" && (!enabled || packageResult == "success")
				if constant.BoolVal(value.Value) != want {
					t.Fatalf("enabled=%t packages=%s failed=%s: want finalization=%t", enabled, packageResult, failed, want)
				}
			}
		}
	}
}
