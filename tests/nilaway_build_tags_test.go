package workflows

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestNilAwaySelectsTaggedSource(t *testing.T) {
	if os.Getenv("NILAWAY_BEHAVIOR_TEST") != "true" {
		t.Skip("set NILAWAY_BEHAVIOR_TEST=true to install and exercise the pinned analyzer")
	}
	data, err := os.ReadFile("../go-nilaway/action.yml")
	if err != nil {
		t.Fatal(err)
	}
	var action struct {
		Inputs map[string]struct{ Default string }
		Runs   struct{ Steps []struct{ Run string } }
	}
	if err := yaml.Unmarshal(data, &action); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	install := exec.CommandContext(t.Context(), "bash", "-e", "-c", action.Runs.Steps[0].Run)
	install.Env = append(os.Environ(), "GOBIN="+bin, "GOARCH=", "INSTALL_WITH_LOCAL_TOOLCHAIN=false", "NILAWAY_VERSION="+action.Inputs["version"].Default)
	if out, err := install.CombinedOutput(); err != nil {
		t.Fatalf("install pinned NilAway: %v\n%s", err, out)
	}
	dir := t.TempDir()
	for name, source := range map[string]string{
		"go.mod":    "module example.com/nilaway-tags\n\ngo 1.26.0\n",
		"base.go":   "package fixture\n\nfunc SafeValue() int { return 1 }\n",
		"tagged.go": "//go:build special && second\n\npackage fixture\n\nfunc TaggedDereference() int {\n\tvar p *int\n\treturn *p\n}\n",
		"safe.go":   "//go:build safe\n\npackage fixture\n\nfunc SafePointer() int { p := new(int); return *p }\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, tags string
		finding    bool
	}{
		{"untagged-control", "", false},
		{"comma-tags", "special,second", true},
		{"space-tags", "special second", true},
		{"safe-tagged-control", "safe", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "bash", "-e", "-c", action.Runs.Steps[1].Run)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "GOWORK=off", "GOFLAGS=-mod=readonly", "GOARCH=", "CGO_ENABLED=0", "BUILD_TAGS="+tc.tags, "INCLUDE_PKGS=example.com/nilaway-tags", "EXCLUDE_PKGS=", "EXCLUDE_FILE_DOCSTRINGS=", "ADDITIONAL_WORKING_DIRECTORIES=")
			out, err := cmd.CombinedOutput()
			if tc.finding {
				if err == nil || !strings.Contains(string(out), "tagged.go:7") || !strings.Contains(strings.ToLower(string(out)), "nil") {
					t.Fatalf("tagged nil dereference was not detected: %v\n%s", err, out)
				}
			} else if err != nil {
				t.Fatalf("safe control must pass: %v\n%s", err, out)
			}
		})
	}
}
