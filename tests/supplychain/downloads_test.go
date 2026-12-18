package supplychain

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The repository also uses curl for API queries, uploads and local fixtures.
// Keep those distinct from installation sites, which must verify the bytes
// before extraction or execution. New direct fetches require review.
var transfer = regexp.MustCompile(`(?i)\b((curl|wget|iwr|invoke-webrequest|invoke-restmethod|downloadfile|urlretrieve)\b|urlopen\s*\(|requests\.(get|post)\s*\(|gh\s+release\s+download|gh\s+api[^\n]*application/octet-stream)`)

var pipeToShell = regexp.MustCompile(`(?i)\|\s*(?:(?:[a-z/]+/)?(?:sudo|env)\s+)*(?:[a-z/]+/)?(?:bash|sh|zsh|powershell|pwsh|iex|python[0-9.]*)\b`)

var continuation = regexp.MustCompile(`\\\n[ \t]*`)

// Compare complete transfer commands, including output destinations. This
// also catches an appended URL or pipeline on an otherwise reviewed line.
var pythonCurl = regexp.MustCompile(`(?s)run\(\s*"curl",.*?\n[ \t]+\)`)

var transfers = map[string][]string{
	".github/scripts/check-supply-chain.sh": {
		`curl --fail --silent --show-error --location --retry 3 --proto '=https' --proto-redir '=https' --output "$tools/$1" "https://github.com/$2"`,
	},
	".github/workflows/reuseable-ci-docker-multiarch.yml": {
		`curl --fail --silent --show-error --location --retry 3 "https://github.com/aquasecurity/trivy/releases/download/v0.72.0/$ARCHIVE" -o "$ARCHIVE"`,
	},
	"setup-cardano-up/action.yml": {
		`gh api -H 'Accept: application/octet-stream' "repos/$CARDANO_UP_REPO/releases/assets/$id" > "$asset"`,
	},
	"sign-windows/sign.ps1": {
		`Invoke-WebRequest -Uri 'https://github.com/ebourg/jsign/releases/download/6.0/jsign-6.0.jar' -OutFile $jar`,
	},
	"sign-windows/token.ps1": {
		`$response = Invoke-RestMethod -Method Post -Uri $endpoint -Body @{`,
	},
	".github/workflows/reuseable-check-versions.yml": {
		`with urllib.request.urlopen(url) as resp:`,
	},
	".github/workflows/reuseable-check-versions-packages.yml": {
		`PAGE=$(curl -s "$NEXT_URL" || echo "")`,
	},
	".github/workflows/reuseable-go-library-release.yml": {
		`curl --fail --silent --show-error -X POST -H "Authorization: Bearer ${GH_TOKEN}" -H "Content-Type: application/octet-stream" --data-binary @"$f" "https://uploads.github.com/repos/${GITHUB_REPOSITORY}/releases/${RELEASE_ID}/assets?name=${name}"`,
	},
	".github/workflows/reuseable-helm-publish.yml": {
		`with urlopen(token_request) as response:`,
		`with urlopen(manifest_request) as response:`,
	},
	".github/workflows/reuseable-publish.yml": {
		`curl --fail --silent --show-error -H "Authorization: Bearer $GH_TOKEN" -H "Content-Type: application/octet-stream" --data-binary "@$file" --url-query "name=$name" "https://uploads.github.com/repos/${GITHUB_REPOSITORY}/releases/${RELEASE_ID}/assets" >/dev/null`,
		`sha256="$(curl -fsSL "$tarball_url" | sha256sum | cut -d' ' -f1)"`,
	},
	".github/workflows/reuseable-publish-desktop.yml": {
		`Invoke-RestMethod -Uri $uploadUrl -Method Post -Headers $headers -InFile $msiPath`,
		`curl --fail --show-error --silent -H "Authorization: token ${GH_TOKEN}" -H "Content-Type: application/octet-stream" --data-binary @"${_path}" "https://uploads.github.com/repos/${GITHUB_REPOSITORY}/releases/${RELEASE_ID}/assets?name=${_filename}"`,
		`curl --fail --show-error --silent -H "Authorization: token ${GH_TOKEN}" -H "Content-Type: application/octet-stream" --data-binary @"${_filename}" "https://uploads.github.com/repos/${GITHUB_REPOSITORY}/releases/${RELEASE_ID}/assets?name=${_filename}"`,
	},
	".github/workflows/reuseable-release-dispatch.yml": {
		`curl -sSf -X POST -H "Authorization: Bearer $DISPATCH_TOKEN" -H "Accept: application/vnd.github+json" -H "X-GitHub-Api-Version: 2022-11-28" https://api.github.com/repos/blinklabs-io/actions/dispatches -d "$payload"`,
	},
	".github/workflows/test-common-go-ci.yml": {
		`curl --fail --retry 5 --retry-connrefused http://127.0.0.1:18080/ > "$RUNNER_TEMP/go-ci-preparation.html"`,
	},
	"linux-packages/publish.py": {
		`run( "curl", "--proto", "=https", "--fail", "--silent", "--show-error", "--max-time", "30", "--retry", "2", "--retry-all-errors", "--output", str(received), public_url + "/" + key, )`,
	},
}

func checkDownloads(file, body string) error {
	approved := transfers[file]
	if file == "linux-packages/publish.py" {
		body = pythonCurl.ReplaceAllStringFunc(body, func(s string) string { return strings.Join(strings.Fields(s), " ") })
	}
	for _, line := range strings.Split(continuation.ReplaceAllString(body, ""), "\n") {
		matches := transfer.FindAllStringIndex(line, -1)
		if len(matches) == 0 {
			continue
		}
		if len(matches) != 1 || len(approved) == 0 || strings.TrimSpace(line) != approved[0] || pipeToShell.MatchString(line) {
			return fmt.Errorf("unapproved transfer in %s", file)
		}
		approved = approved[1:]
	}
	if len(approved) > 0 {
		return fmt.Errorf("missing reviewed transfer in %s", file)
	}
	// Trivy and cardano-up also have executable tampering fixtures.
	var order []string
	switch file {
	case "sign-windows/sign.ps1":
		order = []string{"Invoke-WebRequest", "Get-FileHash -LiteralPath $jar -Algorithm SHA256", "throw 'jsign checksum mismatch.'", "java -jar"}
	case ".github/workflows/reuseable-ci-docker-multiarch.yml":
		order = []string{"curl --fail", "sha256sum -c -", "tar -xzf"}
	case "setup-cardano-up/action.yml":
		order = []string{"application/octet-stream", `sha256sum "$asset"`, `gh release verify-asset "$tag" "$asset"`, `chmod 700 "$asset"`}
	}
	for _, marker := range order {
		var found bool
		_, body, found = strings.Cut(body, marker)
		if !found {
			return fmt.Errorf("missing or out-of-order verification in %s at %q", file, marker)
		}
	}
	return nil
}

func TestScannerRejectsTamperedDownload(t *testing.T) {
	dir := t.TempDir()
	// Leave the actual hash checker in PATH. A fake archive must never
	// reach tar even if the network command succeeds.
	for name, script := range map[string]string{
		"uname": `case "$1" in -s) echo Linux ;; -m) echo x86_64 ;; esac`,
		"curl": `while [ "$#" -gt 0 ]; do
  if [ "$1" = --output ]; then echo corrupt > "$2"; exit 0; fi
  shift
done
exit 1`,
		"tar": `touch "$MARKER"; exit 1`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	marker := filepath.Join(dir, "extracted")
	cmd := exec.CommandContext(t.Context(), "bash", "../../.github/scripts/check-supply-chain.sh")
	cmd.Env = []string{"PATH=" + dir + ":" + os.Getenv("PATH"), "MARKER=" + marker, "TMPDIR=" + dir}
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "FAILED") {
		t.Fatalf("expected checksum rejection, got %v: %s", err, out)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("attempted to extract unverified archive")
	}
}
