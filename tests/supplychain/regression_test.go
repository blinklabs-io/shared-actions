package supplychain

import (
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Mutate real entry points, so parsing failures and unrelated policy failures
// cannot satisfy a regression case.
func TestPolicyRejections(t *testing.T) {
	for _, tc := range []struct{ name, file, from, to, want string }{
		{"floating action", "validate", "actions/checkout@", "actions/checkout@v7-", "full commit SHA"},
		{"unknown source", "validate", "actions/checkout@", "example/checkout@", "unapproved dependency"},
		{"PR target", "validate", "pull_request:", "pull_request_target:", "unapproved trigger"},
		{"persist token", "validate", "persist-credentials: false", "persist-credentials: true", "disable credential persistence"},
		{"extra permissions", "validate", "contents: read", "contents: write", "unapproved permission"},
		{"broad permission", "validate", "permissions:\n  contents: read", "permissions: write-all", "explicit permissions map"},
		{"script expression", "validate", "go vet ./...", "echo ${{ github.event.pull_request.title }}", "expression in executable source"},
		{"composite pin", "docker-publish-build/action.yml", "docker/build-push-action@", "docker/build-push-action@main-", "full commit SHA"},
		{"nested secret", "test-common-go-ci", "  fixture:", "  fixture:\n    secrets: inherit", "secret forwarding"},
		{"ordinary input", "test-common-go-ci", "go-arches:", "unrelated: ${{ secrets.key }}\n      go-arches:", "credential outside"},
		{"missing event gate", "reuseable-check-versions", maintenanceEvents, "true", "trusted event gate"},
		{"ungated gosec upload", "reuseable-govulncheck", maintenanceEvents + " &&", "true &&", "trusted event gate"},
		{"extra job write", "reuseable-govulncheck", "      security-events: write", "      security-events: write\n      checks: write", "unapproved permission"},
		{"checkout context", "reuseable-go-ci", "$/go-format", "./go-format", "use $/"},
		{"unexpected secret", "reuseable-check-versions", "secrets.token || github.token", "secrets.unknown", "unapproved credential"},
		{"dynamic secret", "reuseable-check-versions", "secrets.token || github.token", "secrets[inputs.name]", "unapproved credential"},
		{"wrong binding", "reuseable-check-versions", "token: ${{ secrets.token", "name: ${{ secrets.token", "unapproved credential"},
		{"unguarded secret", "reuseable-flutter", "inputs.create-google-services && (github.event_name == 'push' || github.event_name == 'workflow_dispatch')", "inputs.create-google-services", "Google services require"},
		{"environment change", "reuseable-helm-deploy", "environment: ${{ inputs.environment }}", "environment: other", "protected environment"},
		{"environment removal", "reuseable-publish-linux-repositories", "environment: ${{ inputs.environment }}", "", "protected environment"},
		{"missing gate", "reuseable-helm-deploy", "needs: check-credentials", "", "missing dependency"},
		{"status bypass", "reuseable-publish", "always() && needs.create-draft-release", "always() || needs.create-draft-release", "prerequisite override"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := tc.file
			if !strings.HasSuffix(file, ".yml") {
				file = ".github/workflows/" + file + ".yml"
			}
			data, err := os.ReadFile("../../" + file)
			if err != nil {
				t.Fatal(err)
			}
			if err := checkFile(file, data); err != nil {
				t.Fatalf("invalid original: %v", err)
			}
			mutated := strings.Replace(string(data), tc.from, tc.to, 1)
			if mutated == string(data) {
				t.Fatal("mutation no longer matches workflow")
			}
			if err := checkFile(file, []byte(mutated)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q; got %v", tc.want, err)
			}
		})
	}
}

func TestNewDownloadRequiresReview(t *testing.T) {
	const installer = ".github/scripts/check-supply-chain.sh"
	current := transfers[installer][0]
	for _, edit := range []string{current + " | env bash", current + " | /usr/bin/env sh", current + " https://example.org/other -o tool", strings.Replace(current, "$tools/$1", "./tool", 1)} {
		if err := checkDownloads(installer, edit); err == nil {
			t.Error("modified transfer accepted")
		}
	}
	if err := checkDownloads(".github/workflows/reuseable-release-dispatch.yml", `curl -sSf -X POST https://example.org/dispatches -d "$payload"`); err == nil {
		t.Error("replacement of an approved request went undetected")
	}
	for _, script := range []string{"curl -o tool https://example.org/tool", "wget https://example.org/tool", "Invoke-WebRequest -OutFile tool", "urllib.request.urlopen(url)", "gh release download"} {
		if err := checkDownloads("tools/install.sh", script); err == nil {
			t.Errorf("unexpected transfer accepted: %s", script)
		}
	}
}

func TestGosecPublishesInPlace(t *testing.T) {
	data, err := os.ReadFile("../../.github/workflows/reuseable-govulncheck.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct {
			If          string
			Permissions map[string]string
			Steps       []struct {
				If, Uses string
				With     map[string]string
			}
		}
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}
	scan := workflow.Jobs["gosec"]
	if len(workflow.Jobs) != 2 || len(scan.Steps) != 3 {
		t.Fatal("expected checkout, gosec and direct SARIF upload in one job alongside govulncheck")
	}
	run, upload := scan.Steps[1], scan.Steps[2]
	if scan.If != maintenanceEvents+" && inputs.run-gosec" || scan.Permissions["security-events"] != "write" ||
		!strings.HasPrefix(scan.Steps[0].Uses, "actions/checkout@") ||
		!strings.HasPrefix(run.Uses, "securego/gosec@") || run.If != "" || run.With["args"] != "-no-fail -fmt sarif -out results.sarif ./..." ||
		!strings.HasPrefix(upload.Uses, "github/codeql-action/upload-sarif@") || upload.If != "" || upload.With["sarif_file"] != "results.sarif" {
		t.Fatal("trusted gosec must scan once and publish its own report")
	}
	readonly := workflow.Jobs["govulncheck"]
	count := 0
	for i, s := range readonly.Steps {
		if strings.HasPrefix(s.Uses, "securego/gosec@") {
			count++
			if i != 1 || !strings.HasPrefix(readonly.Steps[0].Uses, "actions/checkout@") {
				t.Fatal("read-only gosec must scan the checkout before any caller command")
			}
			if s.Uses != run.Uses || s.If != "inputs.run-gosec && !"+maintenanceEvents || s.With["args"] != "-no-fail ./..." {
				t.Fatal("expected the same scanner in log-only mode on non-publishing events")
			}
		}
		if strings.Contains(s.Uses, "artifact@") || strings.Contains(s.Uses, "upload-sarif@") {
			t.Fatal("unexpected report transfer in read-only job")
		}
	}
	if count != 1 {
		t.Fatalf("expected one read-only gosec step, got %d", count)
	}
}
