package workflows

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestMultiarchScanCoversBothPublishedArchitectures(t *testing.T) {
	for _, tc := range []struct{ file, prefix, manifest, image string }{
		{"reuseable-publish-docker-multiarch.yml", "build-", "multi-arch-manifest", "${{ inputs.ghcr-image }}"},
		{"reuseable-publish.yml", "build-image-", "image-manifest", "${{ github.repository }}"},
	} {
		t.Run(tc.file, func(t *testing.T) {
			data, err := os.ReadFile("../.github/workflows/" + tc.file)
			if err != nil {
				t.Fatal(err)
			}
			var wf desktopWorkflow
			if err := yaml.Unmarshal(data, &wf); err != nil {
				t.Fatal(err)
			}
			job, ok := wf.Jobs["scan-images"]
			if !ok || !decodeNeeds(t, wf.Jobs[tc.manifest].Needs)["scan-images"] {
				t.Fatal("manifest promotion must depend on digest scans")
			}
			if !maps.Equal(job.Permissions, map[string]string{"contents": "read", "packages": "read", "security-events": "write"}) {
				t.Fatalf("scan permissions=%v", job.Permissions)
			}
			var rows []map[string]string
			if err := job.Strategy.Matrix.Include.Decode(&rows); err != nil {
				t.Fatal(err)
			}
			if len(rows) != 2 || job.RunsOn != "${{ matrix.runner }}" {
				t.Fatalf("invalid scan matrix %v", rows)
			}
			needs := decodeNeeds(t, job.Needs)
			runners := map[string]string{"amd64": "ubuntu-26.04", "arm64": "ubuntu-24.04-arm"}
			binary := tc.manifest == "image-manifest"
			for _, row := range rows {
				arch := row["arch"]
				build := tc.prefix + arch
				if !needs[build] || runners[arch] == "" || row["runner"] != runners[arch] || row["digest"] != "${{ needs."+build+".outputs.digest }}" {
					t.Fatalf("bad architecture or digest %+v", row)
				}
				delete(runners, arch)
				if binary && row["extra-digest"] != "${{ needs."+build+".outputs.extra-digest }}" {
					t.Fatalf("wrong variant %+v", row)
				}
			}
			if len(needs) != 2 {
				t.Fatalf("unexpected scan dependencies %v", needs)
			}
			input, ok := wf.On.WorkflowCall.Inputs["enable-trivy-scan"]
			if !ok {
				t.Fatal("missing enable-trivy-scan input")
			}
			var scan struct {
				Type     string
				Required bool
				Default  *bool
			}
			if err := input.Decode(&scan); err != nil {
				t.Fatal(err)
			}
			// The Go publisher is opt-in. The Docker-only publisher retains its enabled default.
			wantDefault := !binary
			if scan.Type != "boolean" || scan.Required || scan.Default == nil || *scan.Default != wantDefault {
				t.Fatalf("expected optional boolean enable-trivy-scan with default %t", wantDefault)
			}
			if binary {
				if job.If != "inputs.publish-container-image && inputs.enable-trivy-scan" || len(job.Steps) != 2 {
					t.Fatal("only start privileged scan runners when publishing images with scanning enabled")
				}
				want := map[string]bool{"build-image-amd64": true, "build-image-arm64": true, "scan-images": true}
				if !maps.Equal(decodeNeeds(t, wf.Jobs[tc.manifest].Needs), want) {
					t.Fatal("image promotion must wait for both builds and the scan decision")
				}
				if job.Steps[1].If != "inputs.enable-trivy-scan && inputs.extra-image-target != ''" {
					t.Fatal("extra scan requires both an enabled scan and an extra image")
				}
			} else if job.If != "" || len(job.Steps) != 1 || !decodeNeeds(t, wf.Jobs["github-release"].Needs)["scan-images"] {
				t.Fatal("scan opt-out or release gate changed")
			}
			if job.Steps[0].If != "inputs.enable-trivy-scan" {
				t.Fatal("primary image scan must respect enable-trivy-scan")
			}
			for i, s := range job.Steps {
				want := map[string]string{"image": tc.image, "arch": "${{ matrix.arch }}", "digest": "${{ matrix.digest }}"}
				if i == 1 {
					want["digest"] = "${{ matrix.extra-digest }}"
					want["variant"] = "extra"
				}
				if s.Uses != "$/docker-publish-scan" || !maps.Equal(s.With, want) {
					t.Fatalf("unexpected scan step %s %v", s.Uses, s.With)
				}
			}
		})
	}
}

func TestPublishScanTargets(t *testing.T) {
	data, err := os.ReadFile("../docker-publish-scan/action.yml")
	if err != nil {
		t.Fatal(err)
	}
	var action struct {
		Inputs map[string]struct{ Default string }
		Runs   struct {
			Steps []struct {
				ID, Run, Uses, If string
				With, Env         map[string]string
			}
		}
	}
	if err := yaml.Unmarshal(data, &action); err != nil {
		t.Fatal(err)
	}
	if action.Inputs["variant"].Default != "primary" {
		t.Fatal("callers omit variant for the primary image")
	}
	steps := action.Runs.Steps
	if len(steps) != 5 || steps[0].ID != "target" ||
		!strings.HasPrefix(steps[1].Uses, "docker/login-action@") ||
		!strings.HasPrefix(steps[2].Uses, "aquasecurity/trivy-action@") ||
		!strings.HasPrefix(steps[3].Uses, "github/codeql-action/upload-sarif@") {
		t.Fatal("expected validation, login, scan, upload and processing confirmation")
	}
	if !maps.Equal(steps[1].With, map[string]string{
		"registry": "ghcr.io", "username": "${{ github.actor }}", "password": "${{ github.token }}",
	}) {
		t.Fatal("scan login must authenticate to GHCR with the workflow actor and token")
	}
	scan, upload := steps[2], steps[3]
	want := map[string]string{
		"scan-type": "image", "scan-ref": "${{ steps.target.outputs.ref }}",
		"format": "sarif", "output": "${{ steps.target.outputs.report }}",
		"ignore-unfixed": "true", "limit-severities-for-sarif": "false", "exit-code": "0",
	}
	if !maps.Equal(scan.With, want) || scan.Env["TRIVY_PLATFORM"] != "linux/${{ inputs.arch }}" {
		t.Fatalf("invalid scan settings: %v, %v", scan.With, scan.Env)
	}
	if upload.If != "" || upload.ID != "upload" || upload.With["wait-for-processing"] != "false" ||
		upload.With["sarif_file"] != scan.With["output"] ||
		upload.With["category"] != "${{ steps.target.outputs.category }}" {
		t.Fatal("upload only the current report after a successful scan")
	}
	confirm := steps[4]
	if confirm.If != "" || confirm.Env["SARIF_ID"] != "${{ steps.upload.outputs.sarif-id }}" ||
		confirm.Env["GH_TOKEN"] != "${{ github.token }}" {
		t.Fatal("confirm processing for this upload using the workflow token")
	}
	digest := "sha256:" + strings.Repeat("a", 64)
	for _, tc := range []struct{ image, arch, digest, variant, category string }{
		{"Owner/App", "amd64", digest, "primary", "trivy-amd64"},
		{"owner/app", "arm64", digest, "primary", "trivy-arm64"},
		{"owner/app", "arm64", digest, "extra", "trivy-arm64-extra"},
		{"owner/app", "amd64", digest, "extra", "trivy-amd64-extra"},
		{"owner/app", "amd64", "", "primary", ""},
		{"owner/app", "amd64", digest + "1", "primary", ""},
		{"owner/app", "amd64", "latest", "primary", ""},
		{"owner/app", "x86", digest, "primary", ""},
		{"owner/app:latest", "amd64", digest, "primary", ""},
		{"owner/app\nother", "amd64", digest, "primary", ""},
		{"owner/app", "amd64", digest, "another", ""},
	} {
		dir := t.TempDir()
		output := filepath.Join(dir, "out")
		cmd := exec.CommandContext(t.Context(), "bash", "-c", steps[0].Run)
		cmd.Dir = dir
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GITHUB_OUTPUT=" + output}
		for key, value := range steps[0].Env {
			cmd.Env = append(cmd.Env, key+"="+strings.NewReplacer("${{ inputs.image }}", tc.image, "${{ inputs.arch }}", tc.arch, "${{ inputs.variant }}", tc.variant, "${{ inputs.digest }}", tc.digest).Replace(value))
		}
		out, err := cmd.CombinedOutput()
		if (err != nil) != (tc.category == "") {
			t.Fatalf("target %+v: %v %s", tc, err, out)
		}
		got, readErr := os.ReadFile(output)
		if tc.category == "" {
			if len(got) > 0 {
				t.Fatal("invalid target emitted outputs")
			}
			continue
		}
		want := "ref=ghcr.io/owner/app@" + digest + "\ncategory=" + tc.category + "\nreport=trivy-results-" + strings.TrimPrefix(tc.category, "trivy-") + ".sarif\n"
		if readErr != nil || string(got) != want {
			t.Fatalf("outputs %q want %q: %v", got, want, readErr)
		}
	}
}

func TestPublishRequiresConfirmedSARIF(t *testing.T) {
	action := readCompositeAction(t, "../docker-publish-scan/action.yml")
	if len(action.Runs.Steps) != 5 {
		t.Fatal("missing SARIF processing check")
	}
	run := action.Runs.Steps[4].Run
	const id = "47177e22-5596-11eb-80a1-c1e54ef945c6"
	for _, tc := range []struct {
		name, upload, status string
		pass                 bool
		calls                int
	}{
		{"complete", id, "complete", true, 1},
		{"eventual", id, "eventual", true, 2},
		{"failed", id, "failed", false, 1},
		{"deadline", id, "pending", false, 20},
		{"API error", id, "error", false, 1},
		{"unknown", id, "unknown", false, 1},
		{"no status", id, "", false, 1},
		{"missing ID", "", "complete", false, 0},
		{"invalid ID", "../other", "complete", false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, script := range map[string]string{
				"sleep": "exit 0",
				"gh": `set -eu
printf x >> calls
test "$*" = "api repos/owner/app/code-scanning/sarifs/$EXPECTED_ID --jq .processing_status"
test "$GH_TOKEN" = fixture
case "$STATUS" in
  error) echo complete; exit 1 ;;
  eventual) if [ -e seen ]; then echo complete; else touch seen; echo pending; fi ;;
  *) echo "$STATUS" ;;
esac`,
			} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.CommandContext(t.Context(), "bash", "-c", run)
			cmd.Dir = dir
			cmd.Env = []string{"PATH=" + dir + ":" + os.Getenv("PATH"), "GH_TOKEN=fixture", "GITHUB_REPOSITORY=owner/app", "EXPECTED_ID=" + id, "SARIF_ID=" + tc.upload, "STATUS=" + tc.status}
			out, err := cmd.CombinedOutput()
			calls, readErr := os.ReadFile(filepath.Join(dir, "calls"))
			if (readErr != nil && !os.IsNotExist(readErr)) || len(calls) != tc.calls {
				t.Fatalf("expected %d status queries, got %d: %v %s", tc.calls, len(calls), readErr, out)
			}
			if (err == nil) != tc.pass || (!tc.pass && !strings.Contains(string(out), "::error::")) {
				t.Fatalf("expected success=%v, got %v: %s", tc.pass, err, out)
			}
		})
	}
}
