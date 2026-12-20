package workflows

import (
	"gopkg.in/yaml.v3"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type compositeAction struct {
	Runs struct {
		Steps []struct {
			Name, Run string
			Env       map[string]string
		}
	}
}

func readCompositeAction(t *testing.T, path string) compositeAction {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var action compositeAction
	if err := yaml.Unmarshal(data, &action); err != nil {
		t.Fatal(err)
	}
	return action
}
func TestGoFormattingRejectsDiffAndToolFailure(t *testing.T) {
	action := readCompositeAction(t, "../go-format/action.yml")
	for _, tc := range []struct {
		name, output, status string
		pass                 bool
	}{
		{"clean", "", "0", true}, {"diff", "formatting difference", "0", false}, {"tool-failure", "invalid configuration", "2", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			stub := "#!/bin/sh\nprintf '%s' \"$FORMAT_OUTPUT\"\nexit \"$FORMAT_STATUS\"\n"
			if err := os.WriteFile(filepath.Join(dir, "golangci-lint"), []byte(stub), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), "bash", "-e", "-c", action.Runs.Steps[0].Run)
			cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "FORMAT_OUTPUT="+tc.output, "FORMAT_STATUS="+tc.status)
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.pass {
				t.Fatalf("formatter pass=%t, want %t: %s", err == nil, tc.pass, out)
			}
		})
	}
}
func TestGoVulnerabilityScanUsesNativeToolAndBuildTags(t *testing.T) {
	action := readCompositeAction(t, "../go-vulncheck/action.yml")
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	stub := "#!/bin/sh\nif [ \"$1\" = env ]; then printf 'amd64\\n'; else printf '%s|%s\\n' \"$GOARCH\" \"$*\" >> \"$SCAN_LOG\"; fi\n"
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	scanner := "#!/bin/sh\nprintf '%s|%s\\n' \"$GOARCH\" \"$*\" >> \"$SCAN_LOG\"\nexit \"$SCAN_STATUS\"\n"
	if err := os.WriteFile(filepath.Join(dir, "govulncheck"), []byte(scanner), 0o755); err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "GOARCH=386", "GOVULNCHECK_VERSION=v1.7.0", "BUILD_TAGS=fixture_generated", "SCAN_LOG="+log, "SCAN_STATUS=0", "CUSTOM_COMMAND= \t")
	for _, step := range action.Runs.Steps {
		cmd := exec.CommandContext(t.Context(), "bash", "-e", "-c", step.Run)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v %s", step.Name, err, out)
		}
	}
	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(calls), "amd64|install golang.org/x/vuln/cmd/govulncheck@v1.7.0") || !strings.Contains(string(calls), "386|-tags fixture_generated ./...") {
		t.Fatalf("scanner architecture, version or tags lost: %s", calls)
	}
	custom := exec.CommandContext(t.Context(), "bash", "-e", "-c", action.Runs.Steps[1].Run)
	custom.Env = append(env, `CUSTOM_COMMAND=printf 'custom-command' >> "$SCAN_LOG"`)
	if out, err := custom.CombinedOutput(); err != nil {
		t.Fatalf("custom scan: %v %s", err, out)
	}
	updated, err := os.ReadFile(log)
	if err != nil || !strings.HasSuffix(string(updated), "custom-command") {
		t.Fatalf("custom scanner was not preserved: %s %v", updated, err)
	}

	cmd := exec.CommandContext(t.Context(), "bash", "-e", "-c", action.Runs.Steps[1].Run)
	cmd.Env = append(env, "SCAN_STATUS=42")
	if err := cmd.Run(); err == nil {
		t.Fatal("vulnerability findings must fail the scan")
	}
}
