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

func TestLinuxBuildGraphIsReadOnly(t *testing.T) {
	data, err := os.ReadFile("../.github/workflows/reuseable-build-linux-packages.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Permissions map[string]string
		Jobs        map[string]struct{ Permissions map[string]string }
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}
	for permission, value := range workflow.Permissions {
		if value != "read" {
			t.Errorf("build workflow grants %s=%s", permission, value)
		}
	}
	for name, job := range workflow.Jobs {
		for permission, value := range job.Permissions {
			if value != "read" {
				t.Errorf("build job %s grants %s=%s", name, permission, value)
			}
		}
	}
	desktop := loadDesktopWorkflow(t)
	if permissions := desktop.Jobs["linux-packages"].Permissions; len(permissions) != 1 || permissions["contents"] != "read" {
		t.Fatalf("product package builds must remain read-only: %v", permissions)
	}
	attest := desktop.Jobs["linux-package-attest"]
	if attest.Permissions["id-token"] != "write" || attest.Permissions["attestations"] != "write" {
		t.Fatal("stable attestation stage must hold the signing permissions")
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
				"DEFAULT_BRANCH=main", "EVENT="+tc.event, "SOURCES=adder")
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.allowed {
				t.Fatalf("allowed=%t want %t: %s", err == nil, tc.allowed, out)
			}
		})
	}
}

func TestLinuxPublisherRejectsBlankSourceScope(t *testing.T) {
	data, err := os.ReadFile("../linux-packages/publish/action.yml")
	if err != nil {
		t.Fatal(err)
	}
	var action struct {
		Runs struct{ Steps []struct{ Run string } }
	}
	if err := yaml.Unmarshal(data, &action); err != nil {
		t.Fatal(err)
	}
	for _, sources := range []string{"", " ", ",", "\n"} {
		cmd := exec.CommandContext(t.Context(), "bash", "-euc", action.Runs.Steps[0].Run)
		cmd.Env = append(os.Environ(), "PRIVATE=true", "REF=refs/heads/main", "DEFAULT_BRANCH=main", "EVENT=workflow_dispatch", "SOURCES="+sources)
		if out, err := cmd.CombinedOutput(); err == nil {
			t.Fatalf("blank source scope accepted: %q %s", sources, out)
		}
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

func TestLinuxAttestationRequiresStableTag(t *testing.T) {
	data, err := os.ReadFile("../.github/workflows/reuseable-attest-linux-packages.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct{ Steps []struct{ Run string } }
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}
	steps := workflow.Jobs["attest"].Steps
	if len(steps) == 0 || steps[0].Run == "" {
		t.Fatal("attestation must validate the stable tag before downloading artifacts")
	}
	for _, tc := range []struct {
		ref     string
		allowed bool
	}{
		{"refs/tags/v1.2.3", true},
		{"refs/tags/v0.0.0", true},
		{"refs/tags/v1.2.3-rc.1", false},
		{"refs/heads/main", false},
		{"refs/tags/v01.2.3", false},
	} {
		t.Run(tc.ref, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "bash", "-euc", steps[0].Run)
			cmd.Env = append(os.Environ(), "REF="+tc.ref)
			output, err := cmd.CombinedOutput()
			if (err == nil) != tc.allowed {
				t.Fatalf("allowed=%t want %t: %s", err == nil, tc.allowed, output)
			}
		})
	}
}

func TestDesktopLinuxPackageFinalizationGate(t *testing.T) {
	workflow := loadDesktopWorkflow(t)
	job := workflow.Jobs["finalize-release"]
	type scenario struct {
		name                               string
		enabled, stable, tagged, cancelled bool
		packages, attestation, failed      string
		want                               bool
	}
	base := scenario{name: "stable success", enabled: true, stable: true, tagged: true, packages: "success", attestation: "success", want: true}
	cases := []scenario{base}
	change := func(name string, edit func(*scenario)) { c := base; c.name = name; edit(&c); cases = append(cases, c) }
	change("disabled", func(c *scenario) { c.enabled = false; c.packages = "skipped"; c.attestation = "skipped" })
	change("nonstable tag", func(c *scenario) { c.stable = false; c.attestation = "skipped" })
	change("branch", func(c *scenario) { c.tagged = false; c.want = false })
	change("cancelled", func(c *scenario) { c.cancelled = true; c.want = false })
	for _, result := range []string{"failure", "skipped", "cancelled"} {
		change("packages "+result, func(c *scenario) { c.packages = result; c.want = false })
		change("attestation "+result, func(c *scenario) { c.attestation = result; c.want = false })
	}
	for _, name := range []string{"create-draft-release", "build-binaries", "build-images", "build-image-manifest", "scan-images"} {
		change("failed "+name, func(c *scenario) { c.failed = name; c.want = false })
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			expression := strings.ReplaceAll(job.If, "!cancelled()", strconv.FormatBool(!tc.cancelled))
			expression = strings.ReplaceAll(expression, "startsWith(github.ref, 'refs/tags/')", strconv.FormatBool(tc.tagged))
			expression = strings.ReplaceAll(expression, "inputs.linux-package-config == ''", strconv.FormatBool(!tc.enabled))
			expression = strings.ReplaceAll(expression, "needs.linux-packages.outputs.publishable", strconv.Quote(strconv.FormatBool(tc.stable)))
			for name := range decodeNeeds(t, job.Needs) {
				result := "success"
				switch name {
				case "linux-packages":
					result = tc.packages
				case "linux-package-attest":
					result = tc.attestation
				default:
					if name == tc.failed {
						result = "failure"
					}
				}
				expression = strings.ReplaceAll(expression, "needs."+name+".result", strconv.Quote(result))
			}
			expression = strings.ReplaceAll(expression, "'", "\"")
			value, err := types.Eval(token.NewFileSet(), nil, token.NoPos, expression)
			if err != nil {
				t.Fatalf("evaluate release gate: %v", err)
			}
			if constant.BoolVal(value.Value) != tc.want {
				t.Fatalf("finalization=%t want %t", constant.BoolVal(value.Value), tc.want)
			}
		})
	}
}
