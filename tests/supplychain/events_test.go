package supplychain

import (
	"fmt"
	"regexp"
	"slices"
)

const (
	releaseEvents     = "(github.event_name == 'push' || github.event_name == 'workflow_dispatch' || github.event_name == 'release')"
	maintenanceEvents = "(github.event_name == 'schedule' || github.event_name == 'workflow_dispatch' || github.event_name == 'push')"
	defaultBranch     = "github.ref == format('refs/heads/{0}', github.event.repository.default_branch)"
	pushOrManual      = "(github.event_name == 'push' || github.event_name == 'workflow_dispatch')"
	deployEvents      = pushOrManual + " && " + defaultBranch
)

// The caller's event reaches workflow_call. Gate the entry jobs and preserve
// their dependencies so skipping a root also skips downstream credentials.
var eventGates = map[string]string{
	"attest-linux-packages/attest":           "github.event_name == 'push' && github.ref_type == 'tag'",
	"check-versions/check-versions":          maintenanceEvents,
	"check-versions-packages/check-versions": maintenanceEvents,
	"go-library-release/create-release":      releaseEvents + " && startsWith(github.ref, 'refs/tags/')",
	"go-module-release/create-release":       releaseEvents + " && startsWith(github.ref, 'refs/tags/')",
	"govulncheck/gosec":                      maintenanceEvents + " && inputs.run-gosec",
	"helm-deploy/check-credentials":          deployEvents,
	"helm-deploy/prepare-chart":              deployEvents,
	"helm-deploy/deploy":                     deployEvents,
	"helm-publish/publish":                   "github.event_name == 'push' && " + defaultBranch + " && !github.event.deleted",
	"publish/create-draft-release":           releaseEvents,
	"publish/build-image-amd64":              releaseEvents + " && inputs.publish-container-image",
	"publish/build-image-arm64":              releaseEvents + " && inputs.publish-container-image",
	"publish-desktop/create-draft-release":   releaseEvents,
	"publish-docker-multiarch/build-amd64":   releaseEvents,
	"publish-docker-multiarch/build-arm64":   releaseEvents,
	"publish-linux-repositories/publish":     "github.event.repository.private == true && " + defaultBranch + " && (github.event_name == 'schedule' || github.event_name == 'workflow_dispatch')",
	"release-dispatch/dispatch":              "${{ github.event_name == 'release' || (github.event_name == 'workflow_run' && github.event.workflow_run.conclusion == 'success' && github.event.workflow_run.event == 'push') }}",
}

var guardedBy = map[string]string{
	"helm-deploy/prepare-chart":                    "check-credentials",
	"helm-deploy/deploy":                           "prepare-chart",
	"go-library-release/publish-examples":          "create-release",
	"go-library-release/publish-release":           "create-release",
	"publish/build-binaries":                       "create-draft-release",
	"publish/checksum-assets":                      "create-draft-release",
	"publish/scan-images":                          "build-image-amd64",
	"publish/image-manifest":                       "build-image-amd64",
	"publish/finalize-release":                     "create-draft-release",
	"publish/update-homebrew":                      "finalize-release",
	"publish-desktop/build-binaries":               "create-draft-release",
	"publish-desktop/build-images":                 "create-draft-release",
	"publish-desktop/build-image-manifest":         "build-images",
	"publish-desktop/scan-images":                  "build-images",
	"publish-desktop/finalize-release":             "create-draft-release",
	"publish-docker-multiarch/scan-images":         "build-amd64",
	"publish-docker-multiarch/multi-arch-manifest": "build-amd64",
	"publish-docker-multiarch/github-release":      "multi-arch-manifest",
	"test-macos-release/signed-artifact":           "validate-dispatch",
}

// These conditions deliberately override implicit success for optional stages.
// Check the entire expression so an OR cannot bypass a required dependency.
var statusGates = map[string]string{
	"publish/image-manifest":             `!cancelled() && inputs.publish-container-image && needs.build-image-amd64.result == 'success' && needs.build-image-arm64.result == 'success' && ((inputs.enable-trivy-scan && needs.scan-images.result == 'success') || (!inputs.enable-trivy-scan && needs.scan-images.result == 'skipped'))`,
	"publish/finalize-release":           `always() && needs.create-draft-release.result == 'success' && needs.build-binaries.result == 'success' && (needs.checksum-assets.result == 'success' || needs.checksum-assets.result == 'skipped') && (!inputs.publish-container-image || needs.image-manifest.result == 'success')`,
	"publish/update-homebrew":            `always() && startsWith(github.ref, 'refs/tags/') && inputs.homebrew-tap-repository != '' && needs.finalize-release.result == 'success'`,
	"go-library-release/publish-release": `!cancelled() && needs.create-release.result == 'success' && (needs.publish-examples.result == 'success' || needs.publish-examples.result == 'skipped')`,
	"publish-desktop/finalize-release":   `!cancelled() && startsWith(github.ref, 'refs/tags/') && needs.create-draft-release.result == 'success' && needs.build-binaries.result == 'success' && needs.build-images.result == 'success' && needs.build-image-manifest.result == 'success' && needs.scan-images.result == 'success' && (inputs.linux-package-config == '' || (needs.linux-packages.result == 'success' && (needs.linux-packages.outputs.publishable != 'true' || needs.linux-package-attest.result == 'success')))`,
}
var statusFunction = regexp.MustCompile(`(?i)\b(always|cancelled|failure|success)\s*\(`)

func checkGateCoverage(seen map[string]bool) error {
	for _, gates := range []map[string]string{eventGates, guardedBy, statusGates} {
		for key := range gates {
			if !seen[key] {
				return fmt.Errorf("missing gated job %s", key)
			}
		}
	}
	for key := range statusGates {
		if _, ok := guardedBy[key]; !ok {
			return fmt.Errorf("status gate without prerequisite for %s", key)
		}
	}
	return nil
}

func checkEvent(key string, job object) error {
	condition, _ := job["if"].(string)
	if gate, ok := eventGates[key]; ok && condition != gate {
		return fmt.Errorf("expected trusted event gate %q", gate)
	}
	if parent, ok := guardedBy[key]; ok {
		needs, _ := job["needs"].([]any)
		if job["needs"] != parent && !slices.Contains(needs, any(parent)) {
			return fmt.Errorf("missing dependency on %s", parent)
		}
		if expected, ok := statusGates[key]; (ok && condition != expected) || (!ok && statusFunction.MatchString(condition)) {
			return fmt.Errorf("unapproved prerequisite override")
		}
	}
	return nil
}
