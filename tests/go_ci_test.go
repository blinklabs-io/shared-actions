package workflows

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
		Name     string
		RunsOn   string `yaml:"runs-on"`
		Uses     string
		Needs    any
		If       string
		With     map[string]any
		Strategy struct{ Matrix map[string]string }
		Steps    []struct {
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

func TestCommonGoCIStages(t *testing.T) {
	w := commonGoCI(t)
	if w.Jobs["complete"].Name != "Go CI" {
		t.Error("the aggregate Go CI check name must stay stable")
	}
	want := map[string][]string{
		"preflight": {"validate"}, "baseline": {"validate", "preflight"}, "tests": {"validate", "baseline"},
		"analysis": {"baseline"}, "race": {"baseline"}, "integration": {"baseline"}, "build": {"baseline"},
	}
	for name, expected := range want {
		raw := w.Jobs[name].Needs
		got := []string{}
		switch v := raw.(type) {
		case string:
			got = append(got, v)
		case []any:
			for _, n := range v {
				got = append(got, n.(string))
			}
		}
		if !slices.Equal(got, expected) {
			t.Errorf("%s dependencies = %v, want %v", name, got, expected)
		}
		if w.Jobs[name].Strategy.Matrix["module"] != "${{ fromJSON(inputs.module-directories) }}" {
			t.Errorf("%s lost module coverage", name)
		}
		if name == "preflight" {
			continue
		}
		job := w.Jobs[name]
		if label, _ := job.With["stage-label"].(string); label == "" {
			t.Errorf("%s must label its Go jobs by stage", name)
		}
		if job.Uses != "./.github/workflows/reuseable-go-test.yml" {
			t.Errorf("%s must use the same-commit Go implementation", name)
		}
		if job.With["services"] != "${{ inputs.services }}" || job.With["pre-test-command"] != "${{ inputs.pre-test-command }}" {
			t.Errorf("%s dropped service-backed preparation", name)
		}
		if name != "build" && job.With["run-build"] != false {
			t.Errorf("%s performs an unnecessary standalone build", name)
		}
	}
	if w.Jobs["baseline"].With["run-tests"] != true || w.Jobs["tests"].With["test-matrix"] != "${{ needs.validate.outputs.test-matrix }}" {
		t.Error("baseline or remaining matrix lost test coverage")
	}
	if w.Jobs["analysis"].With["run-tests"] != false || w.Jobs["race"].With["run-race-test"] != true {
		t.Error("deep analysis and race must not repeat normal tests")
	}
	for _, key := range []string{"verify-modules", "run-vet", "run-golangci-lint", "check-format", "check-mod-tidy", "run-nilaway", "run-govulncheck", "race-enabled"} {
		if w.On.Call.Inputs[key].Default != true {
			t.Errorf("quality default %s must be true", key)
		}
	}
	for _, key := range []string{"golangci-cgo-enabled", "nilaway-cgo-enabled"} {
		if w.On.Call.Inputs[key].Type != "boolean" {
			t.Errorf("%s must accept a typed boolean from callers", key)
		}
	}
	if w.On.Call.Inputs["run-build"].Default != false {
		t.Error("explicit binary builds must be opt-in")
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
		"MATRIX_REASON": "", "RACE_ENABLED": "true", "RACE_REASON": "", "PREPARATION_DIRECTORY": ".", "SERVICES": `{}`, "CROSS_TARGETS": `[]`, "MAX_PARALLEL": "2", "TIMEOUT": "360", "BASELINE_CHECKS": "[true,true,true,true,true,true,true]", "EXCEPTION_REASON": "", "TEST_FLAGS": "-v --race=false -race -timeout 10m", "RUN_BUILD": "false", "BUILD_PACKAGES": "", "BUILD_FLAGS": "", "BUILD_REASON": "",
	}
	cases := []struct {
		name      string
		overrides map[string]string
		valid     bool
	}{
		{"normal", nil, true},
		{"empty-flags", map[string]string{"TEST_FLAGS": ""}, true},
		{"race-only-flags", map[string]string{"TEST_FLAGS": "-race --race=false"}, true},
		{"moving-test-ubuntu", map[string]string{"PLATFORMS": `["ubuntu-latest"]`}, false},
		{"moving-analysis-ubuntu", map[string]string{"ANALYSIS_PLATFORM": "ubuntu-latest"}, false},
		{"moving-race-ubuntu", map[string]string{"RACE_PLATFORM": "ubuntu-latest"}, false},
		{"multiple-arches", map[string]string{"PLATFORMS": `["ubuntu-26.04"]`, "ARCHES": `["amd64","386"]`}, true},
		{"versioned-arm", map[string]string{"PLATFORMS": `["ubuntu-24.04-arm"]`, "ANALYSIS_PLATFORM": "ubuntu-24.04-arm"}, true},
		{"traversal", map[string]string{"MODULES": `["../outside"]`}, false},
		{"git-metadata", map[string]string{"MODULES": `[".git/hooks"]`}, false},
		{"duplicate-modules", map[string]string{"MODULES": `[".","."]`}, false},
		{"invalid-json", map[string]string{"MODULES": `not json`}, false},
		{"single-version", map[string]string{"VERSIONS": `["1.27.x"]`}, false},
		{"explained-single-version", map[string]string{"VERSIONS": `["1.27.x"]`, "MATRIX_REASON": "module supports the newer toolchain only", "ANALYSIS_VERSION": "1.27.x"}, true},
		{"baseline-only", map[string]string{"VERSIONS": `["1.26.x"]`, "PLATFORMS": `["ubuntu-26.04"]`, "RACE_VERSION": "1.26.x", "MATRIX_REASON": "single supported toolchain"}, true},
		{"disabled-race", map[string]string{"RACE_ENABLED": "false"}, false},
		{"explained-disabled-race", map[string]string{"RACE_ENABLED": "false", "RACE_REASON": "target does not support the detector"}, true},
		{"missing-race-version", map[string]string{"RACE_VERSION": "1.25.x"}, false},
		{"redundant-build", map[string]string{"RUN_BUILD": "true"}, false},
		{"explained-build", map[string]string{"RUN_BUILD": "true", "BUILD_REASON": "validate command linking outside the selected test packages"}, true},
		{"distinct-build", map[string]string{"BUILD_PACKAGES": "./cmd/tool", "RUN_BUILD": "true"}, true},
		{"zero-concurrency", map[string]string{"MAX_PARALLEL": "0"}, false},
		{"reduced-baseline", map[string]string{"BASELINE_CHECKS": "[true,true,false,true,true,true,true]"}, false},
		{"explained-baseline", map[string]string{"BASELINE_CHECKS": "[true,true,false,true,true,true,true]", "EXCEPTION_REASON": "documented target limitation"}, true},
		{"invalid-services", map[string]string{"SERVICES": `[]`}, false},
		{"services-linux", map[string]string{"PLATFORMS": `["ubuntu-26.04"]`, "SERVICES": `{"http":{"image":"nginx:1.28-alpine"}}`}, true},
		{"services-windows", map[string]string{"SERVICES": `{"http":{"image":"nginx:1.28-alpine"}}`}, false},
		{"services-macos-analysis", map[string]string{"PLATFORMS": `["ubuntu-26.04"]`, "ANALYSIS_PLATFORM": "macos-15", "SERVICES": `{"http":{"image":"nginx:1.28-alpine"}}`}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "bash", "-e", "-c", script)
			output := filepath.Join(t.TempDir(), "outputs")
			cmd.Env = append(os.Environ(), "GITHUB_ACTIONS=true", "GITHUB_OUTPUT="+output)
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
			if tc.valid {
				data, err := os.ReadFile(output)
				if err != nil {
					t.Fatal(err)
				}
				values := map[string]string{}
				for _, line := range strings.Split(string(data), "\n") {
					k, v, ok := strings.Cut(line, "=")
					if ok {
						values[k] = v
					}
				}
				wantFlags := "-v -timeout 10m"
				if tc.name == "empty-flags" || tc.name == "race-only-flags" {
					wantFlags = ""
				}
				if values["test-flags"] != wantFlags {
					t.Errorf("normal tests retain race instrumentation or lose flags: %v", values)
				}
				var matrix struct{ Include []map[string]string }
				if err := json.Unmarshal([]byte(values["test-matrix"]), &matrix); err != nil {
					t.Fatal(err)
				}
				for _, combo := range matrix.Include {
					if combo["go-version"] == defaults["ANALYSIS_VERSION"] && combo["platform"] == defaults["ANALYSIS_PLATFORM"] && combo["go-arch"] == "" {
						t.Error("baseline is duplicated in the remaining matrix")
					}
				}
				if tc.name == "multiple-arches" && len(matrix.Include) != 2 {
					t.Errorf("architectures lost from remaining matrix: %v", matrix.Include)
				}
				if tc.name == "normal" && len(matrix.Include) != 3 {
					t.Errorf("remaining combinations: %v", matrix.Include)
				}
				if tc.name == "baseline-only" && (len(matrix.Include) != 0 || values["has-tests"] != "false") {
					t.Errorf("baseline-only matrix should skip the remaining job: %v", values)
				}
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
	stub := "#!/bin/sh\nprintf '%s|%s|%s|%s\\n' \"$PWD\" \"$GOARCH\" \"$GOFLAGS\" \"$*\" >> \"$NILAWAY_LOG\"\n"
	if err := os.WriteFile(filepath.Join(dir, "nilaway"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "bash", "-e", "-c", analyze.Run)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "NILAWAY_LOG="+log, "GOARCH=386", "BUILD_TAGS=special second", "GOFLAGS=-mod=readonly", "INCLUDE_PKGS=example.com/project", "EXCLUDE_PKGS=example.com/project/generated", "EXCLUDE_FILE_DOCSTRINGS=skip marker", "ADDITIONAL_WORKING_DIRECTORIES=nested")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("shared NilAway operation: %v\n%s", err, out)
	}
	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(calls), dir+"|386|-mod=readonly -tags=special,second|-exclude-pkgs example.com/project/generated -include-pkgs example.com/project -exclude-file-docstrings skip marker ./...") || !strings.Contains(string(calls), filepath.Join(dir, "nested")+"|386|-mod=readonly -tags=special,second|") {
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

func TestCommonGoCompletionRejectsFailedOrSkippedGates(t *testing.T) {
	script := commonGoCI(t).Jobs["complete"].Steps[0].Run
	for _, tc := range []struct {
		name, job, result string
		pass              bool
	}{
		{"all-pass", "tests", "success", true}, {"optional-skipped", "tests", "skipped", true},
		{"baseline-failed", "baseline", "failure", false}, {"baseline-skipped", "baseline", "skipped", false},
		{"preflight-skipped", "preflight", "skipped", false}, {"analysis-failed", "analysis", "failure", false},
		{"race-cancelled", "race", "cancelled", false},
		{"analysis-skipped", "analysis", "skipped", false},
		{"race-skipped", "race", "skipped", false},
		{"build-skipped", "build", "skipped", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			values := map[string]map[string]string{}
			for _, n := range []string{"validate", "preflight", "baseline", "tests", "analysis", "race", "integration", "build"} {
				values[n] = map[string]string{"result": "success"}
			}
			values[tc.job]["result"] = tc.result
			data, err := json.Marshal(values)
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), "bash", "-e", "-c", script)
			hasTests := "true"
			if tc.name == "optional-skipped" {
				hasTests = "false"
			}
			cmd.Env = append(os.Environ(), "RESULTS="+string(data), "HAS_TESTS="+hasTests, "ANALYSIS_ENABLED=true", "RACE_ENABLED=true", "INTEGRATION_ENABLED=true", "BUILD_ENABLED=true")
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.pass {
				t.Fatalf("aggregate pass=%t, want %t: %s", err == nil, tc.pass, out)
			}
		})
	}
}

func TestGoCIStageSummaryExplainsSkippedJobs(t *testing.T) {
	workflow := commonGoCI(t)
	script := workflow.Jobs["complete"].Steps[1].Run
	output := filepath.Join(t.TempDir(), "summary")
	cmd := exec.CommandContext(t.Context(), "bash", "-e", "-c", script)
	cmd.Env = append(os.Environ(),
		"GITHUB_STEP_SUMMARY="+output,
		`RESULTS={"validate":{"result":"success"},"preflight":{"result":"failure"},"baseline":{"result":"skipped"},"tests":{"result":"skipped"},"analysis":{"result":"skipped"},"race":{"result":"skipped"},"integration":{"result":"skipped"},"build":{"result":"skipped"}}`,
		"HAS_TESTS=false", "ANALYSIS_ENABLED=true", "RACE_ENABLED=true", "INTEGRATION_ENABLED=false", "BUILD_ENABLED=false",
	)
	if data, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("run CI stage summary: %v\n%s", err, data)
	}
	summary, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"| Formatting and module integrity | failure |",
		"| Race tests | skipped (blocked by Formatting and module integrity) |",
		"| Additional Go tests | skipped (disabled) |",
		"| " + workflow.Jobs["baseline"].With["stage-label"].(string) + " | skipped (blocked by Formatting and module integrity) |",
		"| " + workflow.Jobs["tests"].With["stage-label"].(string) + " | skipped (no remaining matrix entries) |",
	} {
		if !strings.Contains(string(summary), want) {
			t.Errorf("summary is missing %q:\n%s", want, summary)
		}
	}
}

func TestGoCIFailureSummaryPreservesFailureAndNamesPackage(t *testing.T) {
	workflow := readReusableWorkflow(t, "../.github/workflows/reuseable-go-test.yml")
	var unitTest, raceTest, report string
	for _, step := range workflow.Jobs["go-test"].Steps {
		switch step.Name {
		case "go-test":
			unitTest = step.Run
		case "go-test-race":
			raceTest = step.Run
		case "Summarize failed Go checks":
			report = step.Run
		}
	}
	if unitTest == "" || raceTest == "" || report == "" {
		t.Fatal("Go test or failure reporter is missing")
	}
	capture, err := filepath.Abs("../go-ci-capture/capture.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		body     string
		want     []string
		exitCode int
		blockLog bool
		wantTail string
		flags    string
		console  string
	}{
		{
			name: "plain timeout",
			body: `for test in 1 2 3 4 5 6 7 8 9 10 11 12 13; do printf '%s\n' "--- FAIL: Test$test"; done
printf '%s\n' 'panic: test timed out after 10m0s' 'FAIL example.com/project/conformance 600s' '<img src=untrusted>'
exit 7`,
			want:     []string{"Go test timed out", "example.com/project/conformance"},
			exitCode: 7,
		},
		{
			name: "JSON race report",
			body: `printf '%s\n' '{"Action":"output","Package":"example.com/project/conformance","Output":"WARNING: DATA RACE\n"}' '{"Action":"fail","Package":"example.com/project/conformance","Test":"TestReader/subtest"}' '{"Action":"fail","Package":"example.com/project/conformance"}' '<img src=untrusted>'
exit 7`,
			want:     []string{"Go detected a data race", "example.com/project/conformance", "TestReader/subtest"},
			exitCode: 7,
		},
		{
			name:     "unterminated package failure",
			body:     "printf '%s' 'FAIL example.com/project/unterminated 1s'\nexit 7",
			want:     []string{"example.com/project/unterminated"},
			exitCode: 7,
			wantTail: "FAIL example.com/project/unterminated 1s",
		},
		{
			name:     "plain compile failure",
			want:     []string{"Package: `example.com/compile-failure`", "Test package failed to compile."},
			exitCode: 1,
			console:  "FAIL\texample.com/compile-failure [build failed]",
		},
		{
			name:     "JSON compile failure",
			want:     []string{"Package: `example.com/compile-failure`", "Test package failed to compile."},
			exitCode: 1,
			flags:    "-json",
			console:  `"Action":"build-fail"`,
		},
		{
			name:     "passing test with unavailable diagnostics",
			body:     `printf '%s\n' 'ok example.com/project 1s'`,
			blockLog: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			if tc.blockLog {
				if err := os.Mkdir(filepath.Join(tmp, "go-ci-test.log"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			script, outcome, failure := raceTest, "RACE_RESULT=failure", "Go race tests failed."
			if tc.body != "" {
				if err := os.WriteFile(filepath.Join(tmp, "go"), []byte("#!/bin/sh\n"+tc.body+"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			} else {
				script, outcome, failure = unitTest, "UNIT_RESULT=failure", "Go tests failed."
				for name, contents := range map[string]string{
					"go.mod":    "module example.com/compile-failure\n\ngo 1.26\n",
					"broken.go": "package fixture\n\nvar _ = missingSymbol\n",
				} {
					if err := os.WriteFile(filepath.Join(tmp, name), []byte(contents), 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			run := exec.CommandContext(t.Context(), "bash", "-e", "-c", script)
			run.Dir = tmp
			run.Env = append(os.Environ(),
				"PATH="+tmp+string(os.PathListSeparator)+os.Getenv("PATH"),
				"RUNNER_TEMP="+tmp, "GO_CI_CAPTURE="+capture, "TEST_PACKAGES=./...",
				"GOWORK=off", "GOTOOLCHAIN=local", "GOFLAGS=", "TEST_FLAGS="+tc.flags,
			)
			data, err := run.CombinedOutput()
			code := 0
			if err != nil {
				exit, ok := err.(*exec.ExitError)
				if !ok {
					t.Fatal(err)
				}
				code = exit.ExitCode()
			}
			if code != tc.exitCode {
				t.Fatalf("go test exit code %d, want %d:\n%s", code, tc.exitCode, data)
			}
			if tc.console != "" && !strings.Contains(string(data), tc.console) {
				t.Fatalf("go test did not emit the expected compile diagnostic %q:\n%s", tc.console, data)
			}
			if tc.wantTail != "" && !strings.HasSuffix(string(data), tc.wantTail) {
				t.Fatalf("capture changed the unterminated console output: %q", data)
			}
			if code == 0 {
				if !strings.Contains(string(data), "ok example.com/project") {
					t.Fatalf("unavailable capture hid Go output:\n%s", data)
				}
				return
			}

			output := filepath.Join(tmp, "summary")
			summarize := exec.CommandContext(t.Context(), "bash", "-e", "-c", report)
			summarize.Env = append(os.Environ(), "RUNNER_TEMP="+tmp, outcome,
				"GITHUB_STEP_SUMMARY="+output, "GITHUB_SERVER_URL=https://github.com",
				"GITHUB_REPOSITORY=example/project", "GITHUB_RUN_ID=123", "CHECK_RUN_ID=456",
			)
			if data, err := summarize.CombinedOutput(); err != nil {
				t.Fatalf("run CI failure summary: %v\n%s", err, data)
			}
			summary, err := os.ReadFile(output)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range append(tc.want, failure, "/actions/runs/123/job/456") {
				if !strings.Contains(string(summary), want) {
					t.Errorf("summary is missing %q:\n%s", want, summary)
				}
			}
			if strings.Contains(string(summary), "untrusted") {
				t.Fatalf("Go test output escaped into the summary:\n%s", summary)
			}
		})
	}
}

func TestGoCIFailureSummaryNamesOptionalChecks(t *testing.T) {
	workflow := readReusableWorkflow(t, "../.github/workflows/reuseable-go-test.yml")
	steps := workflow.Jobs["go-test"].Steps
	stepIDs := make(map[string]string, len(steps))
	for _, step := range steps {
		stepIDs[step.Name] = step.ID
	}
	for _, report := range steps {
		if report.Name != "Summarize failed Go checks" {
			continue
		}
		for _, tc := range []struct {
			step, env, detail string
		}{
			{"Check go.mod is tidy", "TIDY_LEGACY_RESULT", "Module tidiness check failed."},
			{"Check prepared module tidiness", "TIDY_RESULT", "Module tidiness check failed."},
			{"Check formatting", "FORMAT_RESULT", "Go formatting check failed."},
			{"go-test-extra", "EXTRA_TEST_RESULT", "Additional Go tests failed."},
			{"Test additional Go modules", "MODULE_TEST_RESULT", "Go tests in an additional module failed."},
		} {
			t.Run(tc.step, func(t *testing.T) {
				id := stepIDs[tc.step]
				if id == "" || report.Env[tc.env] != "${{ steps."+id+".outcome }}" {
					t.Errorf("reporter does not read the outcome of %s", tc.step)
				}
				tmp := t.TempDir()
				output := filepath.Join(tmp, "summary")
				cmd := exec.CommandContext(t.Context(), "bash", "-e", "-c", report.Run)
				cmd.Env = append(os.Environ(), "RUNNER_TEMP="+tmp, "GITHUB_STEP_SUMMARY="+output, tc.env+"=failure")
				if data, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("run CI failure summary: %v\n%s", err, data)
				}
				summary, err := os.ReadFile(output)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(string(summary), tc.detail) {
					t.Errorf("summary is missing %q:\n%s", tc.detail, summary)
				}
			})
		}
		return
	}
	t.Fatal("failure reporter is missing")
}
