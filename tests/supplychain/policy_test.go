package supplychain

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Only these entry points may execute third-party code. Revisions stay in the
// workflows so an upgrade has a single source of truth.
var actions = strings.Fields(`
actions/attest actions/attest-build-provenance actions/cache actions/checkout
actions/create-github-app-token actions/dependency-review-action actions/download-artifact actions/github-script
actions/setup-go actions/setup-java actions/setup-node actions/setup-python actions/upload-artifact
andrewslotin/go-proxy-pull-action aquasecurity/trivy-action azure/setup-helm
blinklabs-io/shared-actions/sign-windows bufbuild/buf-action codecov/codecov-action
docker/build-push-action docker/login-action docker/metadata-action docker/setup-buildx-action
github/codeql-action/upload-sarif golangci/golangci-lint-action google-github-actions/auth
msys2/setup-msys2 peter-evans/dockerhub-description securego/gosec subosito/flutter-action
`)

const (
	imageBuild  = "attestations id-token packages"
	binaryBuild = "attestations contents id-token"
)

// Omitted jobs have no write access, including OIDC.
var writeScopes = map[string]string{
	"attest-linux-packages/attest":                 "attestations id-token",
	"check-versions/check-versions":                "contents pull-requests",
	"check-versions-packages/check-versions":       "contents pull-requests",
	"go-library-release/create-release":            "contents",
	"go-library-release/publish-examples":          binaryBuild,
	"go-library-release/publish-release":           "contents",
	"go-module-release/create-release":             "contents",
	"govulncheck/gosec":                            "security-events",
	"helm-publish/publish":                         "packages",
	"publish/build-binaries":                       binaryBuild,
	"publish/build-image-amd64":                    imageBuild,
	"publish/build-image-arm64":                    imageBuild,
	"publish/checksum-assets":                      "contents",
	"publish/create-draft-release":                 "contents",
	"publish/finalize-release":                     "contents",
	"publish/image-manifest":                       "packages",
	"publish/scan-images":                          "security-events",
	"publish-desktop/build-binaries":               binaryBuild,
	"publish-desktop/build-images":                 imageBuild,
	"publish-desktop/build-image-manifest":         "packages",
	"publish-desktop/create-draft-release":         "contents",
	"publish-desktop/finalize-release":             "contents",
	"publish-desktop/linux-package-attest":         "attestations id-token",
	"publish-desktop/scan-images":                  "security-events",
	"publish-docker-multiarch/build-amd64":         imageBuild,
	"publish-docker-multiarch/build-arm64":         imageBuild,
	"publish-docker-multiarch/github-release":      "contents",
	"publish-docker-multiarch/multi-arch-manifest": "packages",
	"publish-docker-multiarch/scan-images":         "security-events",
}

var fullSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

func checkUses(ref string, reusable, workflow bool) error {
	if strings.HasPrefix(ref, "$/") || strings.HasPrefix(ref, "./") {
		target := ref[2:]
		if !fs.ValidPath(target) || target == "." || strings.ContainsAny(target, "@\\:$") {
			return fmt.Errorf("unsafe local reference %q", ref)
		}
		if workflow != strings.HasPrefix(target, ".github/workflows/") {
			return fmt.Errorf("unexpected local target %q", ref)
		}
		// A relative action step resolves to code in the caller's checkout.
		if reusable && !workflow && strings.HasPrefix(ref, "./") {
			return fmt.Errorf("use $/ for actions owned by this repository")
		}
		return nil
	}
	source, sha, _ := strings.Cut(ref, "@")
	if !fullSHA.MatchString(sha) {
		return fmt.Errorf("full commit SHA required for %q", source)
	}
	if workflow || !slices.Contains(actions, source) {
		return fmt.Errorf("unapproved dependency %q", source)
	}
	return nil
}

type object = map[string]any

func checkPermissions(raw any, allowed string) error {
	grants, ok := raw.(object)
	if !ok {
		return fmt.Errorf("declare an explicit permissions map")
	}
	for scope, access := range grants {
		if access == "none" || access == "read" {
			continue
		}
		if access != "write" || !slices.Contains(strings.Fields(allowed), scope) {
			return fmt.Errorf("unapproved permission %s: %v", scope, access)
		}
	}
	return nil
}

func checkFile(file string, data []byte, seen map[string]bool) error {
	var doc object
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return err
	}
	if strings.HasPrefix(file, ".github/workflows/") {
		if err := checkPermissions(doc["permissions"], ""); err != nil {
			return err
		}
		events, _ := doc["on"].(object)
		_, reusable := events["workflow_call"]
		if len(events) == 0 || (reusable && len(events) != 1) {
			return fmt.Errorf("expected an event map or workflow_call alone")
		}
		for event := range events {
			switch event {
			case "workflow_call", "pull_request", "push", "schedule", "workflow_dispatch":
			default:
				return fmt.Errorf("unapproved trigger %q", event)
			}
		}
		jobs, _ := doc["jobs"].(object)
		if len(jobs) == 0 {
			return fmt.Errorf("missing jobs")
		}
		name := strings.TrimSuffix(path.Base(file), path.Ext(file))
		if reusable {
			if !strings.HasPrefix(name, "reuseable-") || path.Ext(file) != ".yml" {
				return fmt.Errorf("unexpected reusable workflow path")
			}
			name = strings.TrimPrefix(name, "reuseable-")
		} else {
			name = "ci:" + name
		}
		for id, value := range jobs {
			job, ok := value.(object)
			if !ok {
				return fmt.Errorf("invalid job %s", id)
			}
			key := name + "/" + id
			seen[key] = true
			if err := checkEvent(key, job); err != nil {
				return fmt.Errorf("%s: %w", id, err)
			}
			if err := checkJob(key, job, reusable); err != nil {
				return fmt.Errorf("%s: %w", id, err)
			}
		}
		delete(doc, "jobs")
	} else {
		runs, ok := doc["runs"].(object)
		if !ok || runs["using"] != "composite" {
			return fmt.Errorf("only composite actions are approved")
		}
		if err := checkSteps(file, runs["steps"], true); err != nil {
			return err
		}
		delete(runs, "steps")
	}
	return checkExpressions(doc)
}

func checkJob(key string, job object, reusable bool) error {
	if p, ok := job["permissions"]; ok {
		allowed := ""
		if reusable {
			allowed = writeScopes[key]
		}
		if err := checkPermissions(p, allowed); err != nil {
			return err
		}
	}
	if _, ok := job["secrets"]; ok {
		return fmt.Errorf("nested secret forwarding is not approved")
	}
	if key == "helm-deploy/deploy" || key == "publish-linux-repositories/publish" {
		if job["environment"] != "${{ inputs.environment }}" {
			return fmt.Errorf("missing caller-selected protected environment")
		}
	} else if _, ok := job["environment"]; ok {
		return fmt.Errorf("unapproved environment")
	}
	if _, ok := job["container"]; ok {
		return fmt.Errorf("unapproved job container")
	}
	if services, ok := job["services"]; ok && (key != "go-test/go-test" || services != "${{ fromJson(inputs.services) }}") {
		return fmt.Errorf("unapproved services")
	}
	if ref, ok := job["uses"]; ok {
		if err := checkUses(fmt.Sprint(ref), reusable, true); err != nil {
			return err
		}
	} else if err := checkSteps(key, job["steps"], reusable); err != nil {
		return err
	}
	delete(job, "steps")
	return checkExpressions(job)
}

func checkSteps(key string, raw any, reusable bool) error {
	steps, ok := raw.([]any)
	if !ok || len(steps) == 0 {
		return fmt.Errorf("missing steps")
	}
	if key == "flutter/flutter" {
		guard, _ := steps[0].(object)
		if guard["if"] != "inputs.create-google-services && !"+pushOrManual || guard["continue-on-error"] != nil {
			return fmt.Errorf("expected Google services guard before checkout")
		}
	}
	for i, v := range steps {
		step, ok := v.(object)
		if !ok {
			return fmt.Errorf("invalid step %d", i+1)
		}
		if err := checkStep(key, step, reusable); err != nil {
			return fmt.Errorf("step %d (%v): %w", i+1, step["name"], err)
		}
	}
	return nil
}

func TestSupplyChain(t *testing.T) {
	root := os.DirFS("../..")
	var workflows, composites int
	seen := make(map[string]bool)
	err := fs.WalkDir(root, ".", func(file string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if file == ".git" || file == ".worktrees" {
				return fs.SkipDir
			}
			return nil
		}
		definition := true
		switch {
		case path.Dir(file) == ".github/workflows" && (path.Ext(file) == ".yml" || path.Ext(file) == ".yaml"):
			workflows++
		case entry.Name() == "action.yml" || entry.Name() == "action.yaml":
			composites++
		case !strings.HasPrefix(file, "tests/") && slices.Contains(strings.Fields(".sh .bash .py .ps1 .js .ts .mjs .rb"), path.Ext(file)):
			definition = false
		default:
			return nil
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("unexpected file type %s", file)
		}
		data, err := fs.ReadFile(root, file)
		if err != nil {
			return err
		}
		t.Run(file, func(t *testing.T) {
			if err := checkDownloads(file, string(data)); err != nil {
				t.Error(err)
			}
			if !definition {
				return
			}
			if err := checkFile(file, data, seen); err != nil {
				t.Error(err)
			}
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := checkGateCoverage(seen); err != nil {
		t.Error(err)
	}
	if workflows == 0 || composites == 0 {
		t.Fatal("no workflows or composite actions found")
	}
	t.Logf("checked %d workflows and %d composite actions", workflows, composites)
}
