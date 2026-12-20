package supplychain

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// A credential may reach only its intended job and step parameter. Never
// interpolate a secret (or any other expression) into executable source.
const (
	signWindows = "blinklabs-io/shared-actions/sign-windows:"
	macJobs     = "publish-desktop/build-binaries test-macos-release/signed-artifact"
	buildJobs   = "publish/build-binaries publish/build-image-amd64 publish/build-image-arm64"
	dockerJobs  = "publish/build-image-amd64 publish/build-image-arm64 publish/image-manifest " +
		"publish-desktop/build-images publish-desktop/build-image-manifest " +
		"publish-docker-multiarch/build-amd64 publish-docker-multiarch/build-arm64 publish-docker-multiarch/multi-arch-manifest"
)

type binding struct{ jobs, targets string }

var credentials = map[string]binding{
	"token || github.token":                   {"check-versions/check-versions check-versions-packages/check-versions", "actions/checkout:token env:GH_TOKEN"},
	"token":                                   {"release-dispatch/dispatch", "env:DISPATCH_TOKEN"},
	"GOOGLE_SERVICES_JSON":                    {"flutter/flutter", "env:GOOGLE_SERVICES_JSON"},
	"kubeconfig":                              {"helm-deploy/check-credentials helm-deploy/deploy", "env:KUBECONFIG_CONTENT"},
	"homebrew-tap-token":                      {"publish/update-homebrew", "env:HOMEBREW_TAP_GITHUB_TOKEN env:GH_TOKEN"},
	"maxmind-api-credentials":                 {buildJobs, "env:MAXMIND_API_CREDENTIALS"},
	"docker-password":                         {dockerJobs, "docker/login-action:password peter-evans/dockerhub-description:password"},
	"certificate-sa-credentials":              {"publish-desktop/build-binaries", "google-github-actions/auth:credentials_json"},
	"certificate-chain":                       {"publish-desktop/build-binaries", signWindows + "certificate-chain"},
	"certificate-key-name":                    {"publish-desktop/build-binaries", signWindows + "key-name"},
	"certificate-keystore":                    {"publish-desktop/build-binaries", signWindows + "keystore"},
	"certificate-store-type || 'GOOGLECLOUD'": {"publish-desktop/build-binaries", signWindows + "store-type"},
	"apple-app-specific-password":             {macJobs, "$/macos-release:apple-password env:APPLE_APP_SPECIFIC_PASSWORD"},
	"apple-certificate":                       {macJobs, "$/macos-release:application-certificate env:APPLE_CERTIFICATE"},
	"apple-certificate-password":              {macJobs, "$/macos-release:application-password env:APPLE_CERTIFICATE_PASSWORD"},
	"apple-id":                                {macJobs, "$/macos-release:apple-id env:APPLE_ID"},
	"apple-installer-certificate":             {macJobs, "$/macos-release:installer-certificate env:APPLE_INSTALLER_CERTIFICATE"},
	"apple-installer-certificate-password":    {macJobs, "$/macos-release:installer-password env:APPLE_INSTALLER_CERTIFICATE_PASSWORD"},
	"apple-keychain-password":                 {macJobs, "$/macos-release:keychain-password env:APPLE_KEYCHAIN_PASSWORD"},
	"apple-team-id":                           {macJobs, "$/macos-release:team-id env:APPLE_TEAM_ID"},
}

// Both spellings of the built-in token have the same job and destination rules.
// Composite steps use the action file path as their policy key.
var tokenJobs = map[string]string{
	"actions/github-script:github-token": "go-library-release/create-release go-library-release/publish-release go-module-release/create-release " +
		"publish/create-draft-release publish/finalize-release publish-desktop/create-draft-release publish-desktop/finalize-release " +
		"publish-docker-multiarch/github-release",
	"docker/login-action:password": dockerJobs + " docker-publish-scan/action.yml",
	"env:GH_TOKEN": "go-library-release/publish-examples publish/build-binaries publish/checksum-assets " +
		"publish-desktop/build-binaries release-dispatch/dispatch docker-publish-scan/action.yml",
	"$/setup-cardano-up:token": "package-validate/validate",
	"env:FETCH_TOKEN":          "helm-publish/publish",
	"env:REGISTRY_TOKEN":       "helm-publish/publish",
}

var sensitive = regexp.MustCompile(`(?i)\bsecrets\b|\bgithub\s*(?:\.\s*(?:token\b|\*)|\[)|\btoJSON\s*\(\s*github\s*\)`)

// Literal text around a template does not access a context. Inside a GitHub
// expression, two closing braces in a single-quoted string are ordinary text.
func containsCredential(value string) bool {
	for {
		_, expr, ok := strings.Cut(value, "${{")
		if !ok {
			return false
		}
		quoted := false
		i := 0
		for ; i < len(expr); i++ {
			if expr[i] == '\'' {
				quoted = !quoted // Escaped quotes occur in pairs.
			} else if !quoted && strings.HasPrefix(expr[i:], "}}") {
				break
			}
		}
		if sensitive.MatchString(expr[:i]) {
			return true
		}
		if i == len(expr) {
			return false
		}
		value = expr[i+2:]
	}
}

func checkBinding(job, target, value string) bool {
	if job == "check-versions-packages/check-versions" && target == "$/setup-cardano-up:token" {
		return value == "${{ secrets.token || github.token }}"
	}
	switch value {
	case "${{ github.token }}", "${{ secrets.GITHUB_TOKEN }}":
		return slices.Contains(strings.Fields(tokenJobs[target]), job)
	}
	name := strings.TrimSuffix(strings.TrimPrefix(value, "${{ secrets."), " }}")
	if value != "${{ secrets."+name+" }}" {
		return false
	}
	if job == "publish-linux-repositories/publish" && strings.HasPrefix(target, "$/linux-packages/publish:") {
		key := strings.TrimPrefix(target, "$/linux-packages/publish:")
		return slices.Contains(strings.Fields("app-private-key r2-access-key-id r2-secret-access-key signing-key signing-passphrase"), key) &&
			name == "LINUX_PACKAGES_"+strings.ToUpper(strings.ReplaceAll(key, "-", "_"))
	}
	b := credentials[name]
	return slices.Contains(strings.Fields(b.jobs), job) && slices.Contains(strings.Fields(b.targets), target)
}

func checkStep(key string, step object, reusable bool) error {
	source := "env"
	if ref, exists := step["uses"]; exists {
		value := fmt.Sprint(ref)
		if err := checkUses(value, reusable, false); err != nil {
			return err
		}
		source, _, _ = strings.Cut(value, "@")
	}
	inputs, _ := step["with"].(object)
	if source == "actions/checkout" && inputs["persist-credentials"] != false {
		return fmt.Errorf("checkout must disable credential persistence")
	}
	for _, script := range []any{step["run"], step["shell"], inputs["script"]} {
		if strings.Contains(fmt.Sprint(script), "${{") {
			return fmt.Errorf("expression in executable source")
		}
	}
	for _, field := range []string{"env", "with"} {
		m, _ := step[field].(object)
		for k, v := range m {
			value, ok := v.(string)
			if !ok || !containsCredential(value) {
				continue
			}
			if (field == "env") != (source == "env") || !checkBinding(key, source+":"+k, value) {
				return fmt.Errorf("unapproved credential destination %s.%s", field, k)
			}
			if k == "GOOGLE_SERVICES_JSON" && step["if"] != "inputs.create-google-services && "+pushOrManual {
				return fmt.Errorf("Google services require a trusted event")
			}
			delete(m, k)
		}
	}
	return checkExpressions(step)
}

// Inspect the remaining scalar fields as well, including outputs, matrices,
// job-level env, nested workflow inputs and composite action metadata.
func checkExpressions(value any) error {
	switch v := value.(type) {
	case object:
		for k, x := range v {
			if err := checkExpressions(x); err != nil {
				return fmt.Errorf("%s: %w", k, err)
			}
		}
	case []any:
		for _, x := range v {
			if err := checkExpressions(x); err != nil {
				return err
			}
		}
	case string:
		if containsCredential(v) {
			return fmt.Errorf("credential outside a step binding")
		}
	}
	return nil
}
