package workflows

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type dockerCIStep struct {
	Name, ID, If, Uses, Run string
	Env, With               map[string]string
}

type dockerCIWorkflow struct {
	On struct {
		Call struct {
			Inputs map[string]struct {
				Type     string
				Default  any
				Required bool
			}
		} `yaml:"workflow_call"`
	} `yaml:"on"`
	Jobs map[string]struct {
		Needs []string
		If    string
		Steps []dockerCIStep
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

func TestDockerCIScripts(t *testing.T) {
	for _, tc := range []struct{ job, step, input string }{
		{"pre-build", "Run pre-build check", "pre-build-script"},
		{"build", "Smoke test image", "smoke-test-script"},
	} {
		t.Run(tc.input, func(t *testing.T) { testDockerCIScript(t, tc.job, tc.step, tc.input) })
	}
}

func testDockerCIScript(t *testing.T, job, name, input string) {
	t.Helper()
	workflow := loadDockerCIWorkflow(t)
	var script string
	for _, step := range workflow.Jobs[job].Steps {
		if step.Name == name {
			if step.Env["CHECK_SCRIPT"] != "${{ inputs."+input+" }}" {
				t.Fatalf("missing script binding for %s", input)
			}
			script = step.Run
		}
	}
	if script == "" {
		t.Fatal("job must run the configured script")
	}

	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	if err := os.MkdirAll(filepath.Join(workspace, "trivy"), 0o700); err != nil {
		t.Fatal(err)
	}
	for path, body := range map[string]string{
		"workspace/trivy/smoke.sh":   `printf 'caller script'`,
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
		{"installer directory", "trivy/smoke.sh", "caller script", 0},
		{"workspace script", "check image.sh", "checked image", 0},
		{"manifest failure", "fail.sh", "", 17},
		{"failed command before success", "command-fails.sh", "", 1},
		{"failed pipeline before success", "pipe-fails.sh", "", 1},
		{"directory", ".", "must resolve to a file inside the checkout", 1},
		{"missing script", "missing.sh", "must resolve to a file inside the checkout", 1},
		{"parent traversal", "../outside.sh", "must resolve to a file inside the checkout", 1},
		{"symlink escape", "outside-link.sh", "must resolve to a file inside the checkout", 1},
		{"absolute path", filepath.Join(workspace, "fail.sh"), "must resolve to a file inside the checkout", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "bash", "-euo", "pipefail", "-c", script)
			cmd.Dir = workspace
			cmd.Env = append(os.Environ(), "GITHUB_WORKSPACE="+workspace, "CHECK_SCRIPT="+tc.path)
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

func TestDockerCIOptionalImageChecks(t *testing.T) {
	workflow := loadDockerCIWorkflow(t)
	for _, tc := range []struct {
		name, kind string
		disabled   any
	}{
		{"smoke-test-script", "string", ""},
		{"scan-image", "boolean", false},
	} {
		input := workflow.On.Call.Inputs[tc.name]
		if input.Required || input.Default != tc.disabled || input.Type != tc.kind {
			t.Fatalf("%s must default to disabled, got %+v", tc.name, input)
		}
	}
	const enabled = "inputs.smoke-test-script != '' || inputs.scan-image"
	const image = "${{ steps.image.outputs.imageid }}"
	var order []string
	for _, step := range workflow.Jobs["build"].Steps {
		switch {
		case strings.HasPrefix(step.Uses, "actions/checkout@"):
			if step.With["persist-credentials"] != "false" {
				t.Fatal("caller checkout must not retain credentials")
			}
			order = append(order, "Checkout")
			continue
		case step.Name == "Install Trivy":
			if step.If != "inputs.scan-image" || step.Uses != "" ||
				step.Env["ARCHIVE"] != "${{ steps.scan-cache.outputs.archive }}" ||
				step.Env["CHECKSUM"] != "${{ steps.scan-cache.outputs.checksum }}" {
				t.Fatalf("unexpected Trivy install: %+v", step)
			}
			testTrivyInstall(t, step.Run)
		case strings.HasPrefix(step.Uses, "docker/build-push-action@"):
			if step.ID != "image" ||
				step.With["load"] != "${{ "+enabled+" }}" ||
				step.With["push"] != "false" ||
				step.With["platforms"] != "linux/${{ matrix.arch }}" {
				t.Fatalf("unexpected build contract: %+v", step)
			}
		case step.Name == "Verify local image":
			if step.If != enabled ||
				step.Env["IMAGE_ID"] != image ||
				step.Env["ARCH"] != "${{ matrix.arch }}" {
				t.Fatalf("verification must bind the current local build: %+v", step)
			}
			testLocalImageID(t, step.Run)
		case step.ID == "scan-cache" || strings.HasPrefix(step.Uses, "actions/cache@"):
			if step.If != "inputs.scan-image" {
				t.Fatalf("unexpected unconditional scanner cache: %+v", step)
			}
			continue
		case step.Name == "Scan image":
			if step.If != "inputs.scan-image" || step.Env["IMAGE_ID"] != image {
				t.Fatalf("unexpected Trivy gate: %+v", step)
			}
			testDockerCIScan(t, step.Run)
		case step.Name == "Smoke test image":
			if step.If != "inputs.smoke-test-script != ''" ||
				step.Env["IMAGE_ID"] != image ||
				step.Env["ARCH"] != "${{ matrix.arch }}" {
				t.Fatalf("smoke test must use the current local build: %+v", step)
			}
		default:
			continue
		}
		order = append(order, step.Name)
	}
	if got := strings.Join(order, ","); got != "Checkout,Build Docker image,Verify local image,Install Trivy,Scan image,Smoke test image" {
		t.Fatalf("image checks out of order or missing: %s", got)
	}
}

func testLocalImageID(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	docker := `#!/bin/bash
set -eu
[[ $# == 5 && "$1" == image && "$2" == inspect && "$3" == --format &&
   "$4" == '{{.Id}} {{.Os}}/{{.Architecture}}' && "$5" == "$IMAGE_ID" ]] || exit 2
echo "$INSPECT"
`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(docker), 0o700); err != nil {
		t.Fatal(err)
	}
	id := "sha256:" + strings.Repeat("a", 64)
	for _, arch := range []string{"amd64", "arm64"} {
		other := "arm64"
		if arch == "arm64" {
			other = "amd64"
		}
		for _, tc := range []struct {
			name, id, inspect string
			pass              bool
		}{
			{"local", id, id + " linux/" + arch, true},
			{"empty", "", " linux/" + arch, false},
			{"mutable tag", "ci:latest", "ci:latest linux/" + arch, false},
			{"other image", id, "sha256:" + strings.Repeat("b", 64) + " linux/" + arch, false},
			{"wrong platform", id, id + " linux/" + other, false},
		} {
			t.Run(arch+"/"+tc.name, func(t *testing.T) {
				cmd := exec.CommandContext(t.Context(), "bash", "-euo", "pipefail", "-c", script)
				cmd.Env = []string{"PATH=" + dir, "ARCH=" + arch, "IMAGE_ID=" + tc.id, "INSPECT=" + tc.inspect}
				out, err := cmd.CombinedOutput()
				if (err == nil) != tc.pass {
					t.Fatalf("verification: %v %s", err, out)
				}
			})
		}
	}
}

func testDockerCIScan(t *testing.T, script string) {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "trivy.yaml"), []byte("db:\n  download-only: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stub := `#!/bin/bash
[[ "$PWD" == "$RUNNER_TEMP"/trivy-scan.* && ! -f trivy.yaml ]] || exit 3
printf '%s\n' "$@"
exit 17
`
	if err := os.WriteFile(filepath.Join(root, "trivy"), []byte(stub), 0o700); err != nil {
		t.Fatal(err)
	}
	id := "sha256:" + strings.Repeat("b", 64)
	cmd := exec.CommandContext(t.Context(), "bash", "-eo", "pipefail", "-c", script)
	cmd.Dir = root
	cmd.Env = []string{"PATH=" + root + ":/usr/bin:/bin", "RUNNER_TEMP=" + t.TempDir(), "IMAGE_ID=" + id}
	out, err := cmd.CombinedOutput()
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 17 {
		t.Fatalf("expected scanner failure to propagate, got %v: %s", err, out)
	}
	want := []string{"image", "--image-src", "docker", "--scanners", "vuln", "--severity", "HIGH,CRITICAL", "--exit-code", "1", id}
	if string(out) != strings.Join(want, "\n")+"\n" {
		t.Fatalf("unexpected scan arguments: %s", out)
	}
}

func testTrivyInstall(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	archive := "scanner.tar.gz"
	if err := os.WriteFile(filepath.Join(dir, archive), []byte("corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tar"), []byte("#!/bin/bash\necho extracted\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "bash", "-eo", "pipefail", "-c", script)
	cmd.Env = []string{"PATH=" + dir + ":" + os.Getenv("PATH"), "RUNNER_TEMP=" + dir, "ARCHIVE=" + archive, "CHECKSUM=" + strings.Repeat("0", 64), "GITHUB_PATH=" + filepath.Join(dir, "path")}
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "FAILED") || strings.Contains(string(out), "extracted") {
		t.Fatalf("must verify cached archive before extraction: %v %s", err, out)
	}
}
