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

var pipeToShell = regexp.MustCompile(`(?i)\|\s*(?:sudo\s+)?(?:[a-z/]+/)?(?:bash|sh|zsh|powershell|pwsh|iex|python[0-9.]*)\b`)

var continuation = regexp.MustCompile(`\\\n[ \t]*`)

// Bind each transfer to its purpose. A new installer must not pass simply
// because it replaced an unrelated API call in the same file.
var transfers = map[string][]string{
	".github/scripts/check-supply-chain.sh":                   {`"https://github.com/$2"`},
	".github/workflows/reuseable-ci-docker-multiarch.yml":     {"https://github.com/aquasecurity/trivy/releases/download/"},
	"setup-cardano-up/action.yml":                             {`"repos/$CARDANO_UP_REPO/releases/assets/$id"`},
	"sign-windows/sign.ps1":                                   {"https://github.com/ebourg/jsign/releases/download/"},
	"sign-windows/token.ps1":                                  {"Invoke-RestMethod -Method Post -Uri $endpoint"},
	".github/workflows/reuseable-check-versions.yml":          {"urllib.request.urlopen(url)"},
	".github/workflows/reuseable-check-versions-packages.yml": {`curl -s "$NEXT_URL" || echo ""`},
	".github/workflows/reuseable-go-library-release.yml":      {"https://uploads.github.com/"},
	".github/workflows/reuseable-helm-publish.yml":            {"urlopen(token_request)", "urlopen(manifest_request)"},
	".github/workflows/reuseable-publish.yml":                 {"https://uploads.github.com/", `curl -fsSL "$tarball_url" | sha256sum`},
	".github/workflows/reuseable-publish-desktop.yml":         {"Invoke-RestMethod -Uri $uploadUrl -Method Post", "https://uploads.github.com/", "https://uploads.github.com/"},
	".github/workflows/reuseable-release-dispatch.yml":        {` https://api.github.com/repos/blinklabs-io/actions/dispatches -d "$payload"`},
	".github/workflows/test-common-go-ci.yml":                 {"http://127.0.0.1:18080/"},
	"linux-packages/publish.py":                               {`"curl",`},
}

func checkDownloads(file, body string) error {
	approved := transfers[file]
	for _, line := range strings.Split(continuation.ReplaceAllString(body, ""), "\n") {
		matches := transfer.FindAllStringIndex(line, -1)
		if len(matches) == 0 {
			continue
		}
		if len(matches) != 1 || len(approved) == 0 || !strings.Contains(line, approved[0]) || pipeToShell.MatchString(line) {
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
