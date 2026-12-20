package workflows

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPackageWorkflowsUseVerifiedCLI(t *testing.T) {
	for file, job := range map[string]string{"reuseable-package-validate.yml": "validate", "reuseable-check-versions-packages.yml": "check-versions"} {
		wf := readReusableWorkflow(t, "../.github/workflows/"+file)
		installed, validated := false, false
		for _, step := range wf.Jobs[job].Steps {
			if step.Uses == "$/setup-cardano-up" && step.ID == "cli" && step.With["repository"] == "${{ inputs.cardano-up-repo }}" && step.With["version"] == "${{ inputs.cardano-up-version }}" {
				wantToken := "${{ github.token }}"
				if job == "check-versions" {
					wantToken = "${{ secrets.token || github.token }}"
				}
				if step.With["token"] != wantToken {
					t.Errorf("%s must use its authorized download token", file)
				}
				installed = true
			}
			if strings.Contains(step.Run, " validate ") {
				validated = installed && step.Env["CARDANO_UP"] == "${{ steps.cli.outputs.path }}" && strings.Contains(step.Run, `"$CARDANO_UP" validate`)
			}
		}
		if !validated {
			t.Errorf("%s must use the verified tool outside the checkout", file)
		}
	}
}

func TestPackageValidationPreservesArguments(t *testing.T) {
	for file, job := range map[string]string{"reuseable-package-validate.yml": "validate", "reuseable-check-versions-packages.yml": "check-versions"} {
		wf := readReusableWorkflow(t, "../.github/workflows/"+file)
		var parse string
		for _, step := range wf.Jobs[job].Steps {
			for _, line := range strings.Split(step.Run, "\n") {
				if strings.Contains(line, "read -r -a args") {
					parse = line
				}
			}
		}
		for _, input := range []string{"-D --offline *", "-D\n--offline\t*", "-D\r\n--offline  *"} {
			cmd := exec.CommandContext(t.Context(), "bash", "-eu", "-c", parse+"\n"+`printf '<%s>' "${args[@]}"`)
			cmd.Env = []string{"VALIDATE_ARGS=" + input}
			if out, err := cmd.CombinedOutput(); err != nil || string(out) != "<-D><--offline><*>" {
				t.Errorf("%s arguments %q: got %q (%v)", file, input, out, err)
			}
		}
	}
}

func TestPackageUpdaterDownloadRejectsErrors(t *testing.T) {
	action := readCompositeAction(t, "../setup-cardano-up/action.yml")
	if len(action.Runs.Steps) != 1 || action.Runs.Steps[0].Env["GH_TOKEN"] != "${{ inputs.token }}" {
		t.Fatal("expected only the installer to receive the selected token")
	}
	const valid = "#!/bin/sh\n[ \"$1\" = --help ] && [ -z \"${GH_TOKEN-}${GITHUB_TOKEN-}\" ] && touch \"$MARKER\"\n"
	for _, tc := range []struct {
		name, version string
		pass          bool
	}{
		{"latest", "latest", true}, {"specific", "v1.2.3", true}, {"build metadata", "v1.2.3+build", true}, {"missing digest", "latest", false},
		{"bad digest", "latest", false}, {"tampered", "latest", false}, {"wrong architecture", "latest", false},
		{"two assets", "latest", false}, {"unavailable", "latest", false}, {"invalid executable", "latest", false},
		{"wrong tag", "v1.2.4", false}, {"invalid tag", "../latest", false}, {"mutable", "latest", false}, {"unverified", "latest", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write := func(name, content string, mode os.FileMode) {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), mode); err != nil {
					t.Fatal(err)
				}
			}
			body := valid
			if tc.name == "invalid executable" {
				body = "invalid-binary-content\n"
			}
			sum := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(body)))
			tag, assetName := "v1.2.3", "cardano-up-v1.2.3-linux-amd64"
			if tc.name == "build metadata" {
				tag, assetName = "v1.2.3+build", "cardano-up-v1.2.3_build-linux-amd64"
			}
			asset := map[string]any{"name": assetName, "id": 42, "digest": sum}
			assets := []any{asset}
			switch tc.name {
			case "missing digest":
				delete(asset, "digest")
			case "bad digest":
				asset["digest"] = "sha256:123"
			case "tampered":
				body += "# changed\n"
			case "wrong architecture":
				asset["name"] = "cardano-up-v1.2.3-linux-arm64"
			case "two assets":
				assets = append(assets, asset)
			}
			meta, err := json.Marshal(map[string]any{"immutable": tc.name != "mutable", "draft": false, "tag_name": tag, "assets": assets})
			if err != nil {
				t.Fatal(err)
			}
			write("release.json", string(meta), 0o600)
			write("asset", body, 0o600)
			write("gh", `#!/bin/sh
set -eu
test "$GH_TOKEN" = fixture
case "$*" in
  "api repos/owner/tool/releases/$LOOKUP") cat "$RUNNER_TEMP/release.json" ;;
  "api -H Accept: application/octet-stream repos/owner/tool/releases/assets/42")
    test "$SCENARIO" != unavailable
    cat "$RUNNER_TEMP/asset" ;;
  "release verify-asset $TAG "*" -R owner/tool")
    test "${4##*/}" = "$ASSET_NAME"
    test "$SCENARIO" != unverified
    cmp "$4" "$RUNNER_TEMP/asset" ;;
  *) exit 7 ;;
esac
`, 0o700)
			lookup := "latest"
			if tc.version != "latest" {
				lookup = "tags/" + tc.version
			}
			output := filepath.Join(dir, "output")
			marker := filepath.Join(dir, "executed")
			cmd := exec.CommandContext(t.Context(), "bash", "-c", action.Runs.Steps[0].Run)
			cmd.Dir = dir
			cmd.Env = []string{"PATH=" + dir + ":" + os.Getenv("PATH"), "RUNNER_TEMP=" + dir, "GITHUB_OUTPUT=" + output, "MARKER=" + marker, "SCENARIO=" + tc.name, "CARDANO_UP_REPO=owner/tool", "CARDANO_UP_VERSION=" + tc.version, "GH_TOKEN=fixture", "GITHUB_TOKEN=fallback", "LOOKUP=" + lookup, "TAG=" + tag, "ASSET_NAME=" + assetName}
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.pass {
				t.Fatalf("success=%v want %t: %s", err == nil, tc.pass, out)
			}
			got, _ := os.ReadFile(output)
			_, ran := os.Stat(marker)
			if tc.pass {
				if ran != nil || !strings.HasPrefix(string(got), "path="+dir+"/cardano-up.") {
					t.Fatalf("no verified CLI output %q: %v", got, ran)
				}
			} else if len(got) != 0 || ran == nil {
				t.Fatal("executed or exported an unverified asset")
			}
		})
	}
}

func TestPackageUpdatePreservesRemoteBranch(t *testing.T) {
	workflow := readReusableWorkflow(t, "../.github/workflows/reuseable-check-versions-packages.yml")
	var script string
	for _, step := range workflow.Jobs["check-versions"].Steps {
		if step.Name == "Check and create PRs for new versions" {
			script = step.Run
		}
	}
	if script == "" {
		t.Fatal("package updater step missing")
	}
	for _, scenario := range []string{"new branch", "existing branch", "blocked then eligible", "unavailable remote"} {
		t.Run(scenario, func(t *testing.T) {
			root := t.TempDir()
			remote := filepath.Join(t.TempDir(), "origin.git")
			env := append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0")
			git := func(args ...string) string {
				t.Helper()
				cmd := exec.Command("git", args...)
				cmd.Dir, cmd.Env = root, env
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
				return strings.TrimSpace(string(out))
			}
			write := func(name, body string, mode os.FileMode) {
				t.Helper()
				path := filepath.Join(root, name)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(body), mode); err != nil {
					t.Fatal(err)
				}
			}
			git("init", "--bare", remote)
			git("init", "-b", "main")
			git("config", "user.name", "Updater")
			git("config", "user.email", "updater@example.com")
			git("config", "commit.gpgsign", "false")
			git("remote", "add", "origin", remote)
			upstream := `{"service":{"repo":"example/service","tag_pattern":"v"}}`
			if scenario == "blocked then eligible" {
				upstream = `{"service":{"repo":"example/service","tag_pattern":"v"},"worker":{"repo":"example/worker","tag_pattern":"v"}}`
				write("packages/worker/worker-1.2.3.yaml", "version: 1.2.3\n", 0o644)
			}
			write("upstream.json", upstream, 0o644)
			write("packages/service/service-1.2.3.yaml", "version: 1.2.3\n", 0o644)
			git("add", "upstream.json", "packages")
			git("commit", "-s", "-m", "test: initial package")
			git("push", "origin", "main")
			branch := "chore/service-1.2.4"
			var before string
			if scenario == "existing branch" || scenario == "blocked then eligible" {
				git("checkout", "-b", branch)
				write("packages/service/service-1.2.4.yaml", "version: 1.2.4\nmanual: keep\n", 0o644)
				git("add", "packages")
				git("commit", "-s", "-m", "test: preserve manual update")
				git("push", "origin", branch)
				before = git("rev-parse", "HEAD")
				git("checkout", "main")
				git("branch", "-D", branch)
			}
			if scenario == "unavailable remote" {
				git("remote", "set-url", "origin", filepath.Join(t.TempDir(), "missing.git"))
			}
			write("bin/gh", `#!/bin/sh
case "$1 $2" in
  "auth setup-git") exit 0;;
  "api repos/example/service/releases/latest"|"api repos/example/worker/releases/latest") echo v1.2.4;;
  "pr list") exit 0;;
  "pr create") printf '%s\n' "$@" > "$FAKE_PR_CREATED_FILE";;
  *) exit 1;;
esac
`, 0o755)
			write("add-version.sh", "#!/bin/sh\necho \"$1\" >> generated\nprintf 'version: %s\\n' \"$2\" > \"packages/$1/$1-$2.yaml\"\n", 0o755)
			write("cardano-up", "#!/bin/sh\n[ \"$1\" = validate ] && [ -z \"${GH_TOKEN+x}${GITHUB_TOKEN+x}\" ]\n", 0o755)
			cmd := exec.Command("bash", "-e", "-o", "pipefail", "-c", script)
			cmd.Dir = root
			cmd.Env = append(env, "PATH="+filepath.Join(root, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"),
				"GH_TOKEN=fixture", "GITHUB_TOKEN=fallback",
				"CARDANO_UP="+filepath.Join(root, "cardano-up"), "UPSTREAM_CONFIG=upstream.json", "PACKAGES_DIR=packages", "ADD_VERSION_SCRIPT=./add-version.sh",
				"BASE_BRANCH=main", "GIT_USER_NAME=Updater", "GIT_USER_EMAIL=updater@example.com", "VALIDATE_ARGS=-D",
				"FAKE_PR_CREATED_FILE="+filepath.Join(root, "pr-created"))
			out, err := cmd.CombinedOutput()
			if scenario == "new branch" {
				if err != nil {
					t.Fatalf("new update failed: %v\n%s", err, out)
				}
				if _, err := os.Stat(filepath.Join(root, "pr-created")); err != nil {
					t.Fatalf("new branch did not create PR: %v\n%s", err, out)
				}
				if body := git("show", "-s", "--format=%B", "origin/"+branch); !strings.Contains(body, "Signed-off-by: Updater <updater@example.com>") {
					t.Fatal("update commit lacks signoff")
				}
				return
			}
			if before != "" && git("ls-remote", "--heads", "origin", "refs/heads/"+branch) != before+"\trefs/heads/"+branch {
				t.Fatal("existing remote branch was replaced")
			}
			if err == nil {
				t.Fatalf("unsafe remote state succeeded:\n%s", out)
			}
			if scenario == "blocked then eligible" {
				if !strings.Contains(string(out), "Remote branch "+branch+" exists without an open PR") {
					t.Fatalf("blocked package did not report its existing branch:\n%s", out)
				}
				generated, err := os.ReadFile(filepath.Join(root, "generated"))
				if err != nil || string(generated) != "worker\n" {
					t.Fatalf("only the later package should be generated: %v, %q", err, generated)
				}
				pr, err := os.ReadFile(filepath.Join(root, "pr-created"))
				if err != nil || !strings.Contains(string(pr), "--head\nchore/worker-1.2.4\n") {
					t.Fatalf("later package PR missing: %v, %q", err, pr)
				}
				if body := git("show", "-s", "--format=%B", "origin/chore/worker-1.2.4"); !strings.Contains(body, "Signed-off-by: Updater <updater@example.com>") {
					t.Fatal("later package update commit lacks signoff")
				}
				if contents := git("show", "origin/chore/worker-1.2.4:packages/worker/worker-1.2.4.yaml"); contents != "version: 1.2.4" {
					t.Fatalf("later package version = %q", contents)
				}
				return
			}
			for _, path := range []string{"generated", "pr-created"} {
				if _, err := os.Stat(filepath.Join(root, path)); !os.IsNotExist(err) {
					t.Fatalf("unsafe remote state reached %s: %v\n%s", path, err, out)
				}
			}
		})
	}
}
