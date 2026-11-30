package workflows

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type commonGoWorkflow struct {
	On struct {
		Call struct {
			Inputs map[string]struct {
				Type    string
				Default any
			}
		} `yaml:"workflow_call"`
	} `yaml:"on"`
	Jobs map[string]struct {
		RunsOn      string `yaml:"runs-on"`
		Uses, Needs string
		With        map[string]any
		Strategy    struct{ Matrix map[string]string }
		Steps       []struct {
			Name, Run string
			Env       map[string]string
		}
	}
}

func commonGoCI(t *testing.T) commonGoWorkflow {
	t.Helper()
	data, err := os.ReadFile("../.github/workflows/reuseable-go-ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	var w commonGoWorkflow
	if err := yaml.Unmarshal(data, &w); err != nil {
		t.Fatal(err)
	}
	return w
}

func TestCommonGoCINativeComposition(t *testing.T) {
	w := commonGoCI(t)
	if w.Jobs["validate"].RunsOn != "ubuntu-26.04" {
		t.Fatal("validation must use a versioned Ubuntu runner")
	}
	for _, name := range []string{"tests", "quality", "race"} {
		job := w.Jobs[name]
		if job.Needs != "validate" || job.Uses != "./.github/workflows/reuseable-go-test.yml" {
			t.Errorf("%s must independently call the same-commit Go implementation", name)
		}
		if job.Strategy.Matrix["module"] != "${{ fromJSON(inputs.module-directories) }}" {
			t.Errorf("%s lost the common module inventory", name)
		}
		if job.With["services"] != "${{ inputs.services }}" || job.With["pre-test-command"] != "${{ inputs.pre-test-command }}" {
			t.Errorf("%s dropped services required by module preparation", name)
		}
	}
	quality := w.Jobs["quality"].With
	if quality["go-arches"] != "${{ inputs.go-arches }}" {
		t.Error("quality checks lost target-architecture coverage")
	}
	for _, check := range []string{"run-golangci-lint", "check-format", "run-nilaway", "run-vet"} {
		if quality[check] != true {
			t.Errorf("quality baseline lost %s", check)
		}
	}
	if quality["run-tests"] != false || w.Jobs["tests"].With["run-nilaway"] != false || w.Jobs["race"].With["run-race-test"] != true {
		t.Error("test, quality and race stages lost their distinct operations")
	}
	if w.On.Call.Inputs["module-directories"].Type != "string" || w.On.Call.Inputs["race-enabled"].Type != "boolean" {
		t.Error("caller controls must use workflow input types")
	}
}

func TestCommonGoMatrixValidation(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq is needed for the workflow matrix validator")
	}
	script := commonGoCI(t).Jobs["validate"].Steps[0].Run
	defaults := map[string]string{
		"MODULES": `[".","openapi"]`, "VERSIONS": `["1.26.x","1.27.x"]`, "PLATFORMS": `["ubuntu-26.04","windows-latest"]`, "ARCHES": `[""]`,
		"ANALYSIS_PLATFORM": "ubuntu-26.04", "RACE_PLATFORM": "ubuntu-26.04", "ANALYSIS_VERSION": "1.26.x", "RACE_VERSION": "1.27.x",
		"MATRIX_REASON": "", "RACE_ENABLED": "true", "RACE_REASON": "", "PREPARATION_DIRECTORY": ".", "SERVICES": `{}`, "CROSS_TARGETS": `[]`, "MAX_PARALLEL": "2", "TIMEOUT": "360",
	}
	cases := []struct {
		name      string
		overrides map[string]string
		valid     bool
	}{
		{"normal", nil, true},
		{"moving-test-ubuntu", map[string]string{"PLATFORMS": `["ubuntu-latest"]`}, false},
		{"moving-analysis-ubuntu", map[string]string{"ANALYSIS_PLATFORM": "ubuntu-latest"}, false},
		{"moving-race-ubuntu", map[string]string{"RACE_PLATFORM": "ubuntu-latest"}, false},
		{"versioned-arm", map[string]string{"PLATFORMS": `["ubuntu-24.04-arm"]`}, true},
		{"traversal", map[string]string{"MODULES": `["../outside"]`}, false},
		{"git-metadata", map[string]string{"MODULES": `[".git/hooks"]`}, false},
		{"duplicate-modules", map[string]string{"MODULES": `[".","."]`}, false},
		{"invalid-json", map[string]string{"MODULES": `not json`}, false},
		{"single-version", map[string]string{"VERSIONS": `["1.27.x"]`}, false},
		{"explained-single-version", map[string]string{"VERSIONS": `["1.27.x"]`, "MATRIX_REASON": "module supports the newer toolchain only"}, true},
		{"disabled-race", map[string]string{"RACE_ENABLED": "false"}, false},
		{"explained-disabled-race", map[string]string{"RACE_ENABLED": "false", "RACE_REASON": "target does not support the detector"}, true},
		{"missing-race-version", map[string]string{"RACE_VERSION": "1.25.x"}, false},
		{"zero-concurrency", map[string]string{"MAX_PARALLEL": "0"}, false},
		{"invalid-services", map[string]string{"SERVICES": `[]`}, false},
		{"services-linux", map[string]string{"PLATFORMS": `["ubuntu-26.04"]`, "SERVICES": `{"http":{"image":"nginx:1.28-alpine"}}`}, true},
		{"services-windows", map[string]string{"SERVICES": `{"http":{"image":"nginx:1.28-alpine"}}`}, false},
		{"services-macos-analysis", map[string]string{"PLATFORMS": `["ubuntu-26.04"]`, "ANALYSIS_PLATFORM": "macos-15", "SERVICES": `{"http":{"image":"nginx:1.28-alpine"}}`}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "bash", "-e", "-c", script)
			cmd.Env = append(os.Environ(), "GITHUB_ACTIONS=true")
			for key, value := range defaults {
				if replacement, ok := tc.overrides[key]; ok {
					value = replacement
				}
				cmd.Env = append(cmd.Env, key+"="+value)
			}
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%t: %v\n%s", tc.valid, err, out)
			}
		})
	}
}

func TestNilAwaySharedOperation(t *testing.T) {
	data, err := os.ReadFile("../go-nilaway/action.yml")
	if err != nil {
		t.Fatal(err)
	}
	var action struct {
		Runs struct {
			Steps []struct {
				Name, Run, If string
				Env           map[string]string
			}
		}
	}
	if err := yaml.Unmarshal(data, &action); err != nil {
		t.Fatal(err)
	}
	if len(action.Runs.Steps) != 2 {
		t.Fatal("NilAway must install a native tool then analyze the module")
	}
	install, analyze := action.Runs.Steps[0], action.Runs.Steps[1]
	if install.Env["GOARCH"] != "" || analyze.Env["GOARCH"] != "${{ inputs.architecture }}" {
		t.Error("installation must be native while analysis honors the target")
	}
	if !strings.Contains(analyze.If, "!cancelled()") || !strings.Contains(analyze.If, "steps.install.outcome == 'success'") {
		t.Error("quality failures must not hide an available NilAway result")
	}
	t.Run("native-install", func(t *testing.T) {
		dir := t.TempDir()
		stub := `#!/bin/sh
if [ "$1" = env ] && [ "$2" = GOHOSTARCH ]; then
  printf 'arm64\n'
else
  printf '%s|%s|%s\n' "$GOARCH" "$GOTOOLCHAIN" "$*" >> "$GO_INSTALL_LOG"
fi
`
		if err := os.WriteFile(filepath.Join(dir, "go"), []byte(stub), 0o755); err != nil {
			t.Fatal(err)
		}
		for _, local := range []string{"true", "false"} {
			log := filepath.Join(dir, "install-"+local)
			cmd := exec.CommandContext(t.Context(), "bash", "-e", "-c", install.Run)
			cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "GOARCH=386", "GOTOOLCHAIN=auto", "INSTALL_WITH_LOCAL_TOOLCHAIN="+local, "NILAWAY_VERSION=example-version", "GO_INSTALL_LOG="+log)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("install: %v\n%s", err, out)
			}
			calls, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			toolchain := "auto"
			if local == "true" {
				toolchain = "local"
			}
			if want := "arm64|" + toolchain + "|install go.uber.org/nilaway/cmd/nilaway@example-version\n"; string(calls) != want {
				t.Fatalf("native install: got %q, want %q", calls, want)
			}
		}
	})
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "calls")
	stub := "#!/bin/sh\nprintf '%s|%s|%s\\n' \"$PWD\" \"$GOARCH\" \"$*\" >> \"$NILAWAY_LOG\"\n"
	if err := os.WriteFile(filepath.Join(dir, "nilaway"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "bash", "-e", "-c", analyze.Run)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "NILAWAY_LOG="+log, "GOARCH=386", "INCLUDE_PKGS=example.com/project", "EXCLUDE_PKGS=example.com/project/generated", "EXCLUDE_FILE_DOCSTRINGS=skip marker", "ADDITIONAL_WORKING_DIRECTORIES=nested")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("shared NilAway operation: %v\n%s", err, out)
	}
	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(calls), dir+"|386|-exclude-pkgs example.com/project/generated -include-pkgs example.com/project -exclude-file-docstrings skip marker ./...") || !strings.Contains(string(calls), filepath.Join(dir, "nested")+"|386|") {
		t.Fatalf("module arguments or architecture lost:\n%s", calls)
	}
	if err := os.WriteFile(filepath.Join(dir, "nilaway"), []byte("#!/bin/sh\nexit 42\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	failed := exec.CommandContext(t.Context(), "bash", "-e", "-c", analyze.Run)
	failed.Dir, failed.Env = cmd.Dir, cmd.Env
	if err := failed.Run(); err == nil {
		t.Fatal("NilAway findings must fail the operation")
	}
}
