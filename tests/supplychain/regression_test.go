package supplychain

import (
	"os"
	"strings"
	"testing"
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
