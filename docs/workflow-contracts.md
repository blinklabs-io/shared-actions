# Release and Helm requirements

## Docker PR validation

The [Docker CI workflow](../.github/workflows/reuseable-ci-docker-multiarch.yml)
builds AMD64 and ARM64 images on native Ubuntu 24.04 runners by default.
Set `check-dockerfile: true` to run the Dockerfile checks before each build.
An optional `pre-build-script` names a Bash file inside the checkout. It runs
once, and both architecture builds require it to pass. Use `max-parallel` to
limit simultaneous builds. Jobs need only `contents: read` and do not push images.
For branch protection, require the `build` check for each configured
architecture under the caller job. A failed pre-build check makes those checks
fail before checkout or image building.

Two optional checks use the image built on each runner. With both omitted,
the build skips loading the image. Enabling either check loads it once and
verifies its local ID and Linux architecture. No registry login is required.

- `scan-image: true` runs Trivy against that local image before any smoke
  script runs. HIGH and CRITICAL vulnerabilities fail the build.
- `smoke-test-script: .github/scripts/test-image.sh` runs a Bash script from
  the checkout with `IMAGE_ID` and `ARCH` (`amd64` or `arm64`) in its environment.
  For example, a CLI image can run `docker run --rm --pull=never "$IMAGE_ID" --help`.
  Include the script in any pull request path filters.

Both script inputs run with Bash error and pipeline failure handling. Use
read-only pull request jobs without secrets for scripts from the checkout.

## Docker publishing builds

The image-only and Go binary publishers use the same native image build
action on Ubuntu 26.04 AMD64 and Ubuntu 24.04 ARM64. It sets up Buildx, keeps the
architecture-specific publishing cache, and reports a validated image digest.
The common manifest action joins those digests under the registry tags supplied
by each publisher. Release triggers, authentication, attestations, and tag
promotion stay in the caller.

The Docker, Go and desktop publishers upload signed image provenance to
GitHub and the registry. They set `create-storage-record: false` to skip
optional [Linked Artifacts storage records](https://docs.github.com/en/code-security/how-tos/secure-your-supply-chain/establish-provenance-and-integrity/upload-linked-artifacts).
Callers do not need `artifact-metadata: write`.

The Go binary publisher (`reuseable-publish.yml`) defaults to
`enable-trivy-scan: false`. Set it to `true` to scan the primary and any
extra images. The Docker-only and desktop publishers default to `true`.
When scanning is off, the Go publisher skips the entire scan job on both
architectures. Manifest promotion still requires two successful builds.
With scanning enabled, a skipped or unsuccessful scan blocks promotion.

The [shared release scan](../docker-publish-scan/action.yml) checks each GHCR
build digest on its native Linux architecture before promoting manifest tags.
Builds push architecture tags before scanning. Reserve the `-amd64`,
`-arm64v8` and `-arm64` suffixes for those builds. If a branch or release
produces a manifest tag with the same name, a build can overwrite it before
scanning. The promotion check does not undo that write.

Trivy reports fixable findings of all severities to GitHub Security. Findings
are advisory.
Promotion requires a successful scan and a confirmed `complete` status for
each SARIF upload. A failed query, unsuccessful processing or timeout blocks
promotion. Extra Go image variants have separate reports. Binary-only releases
skip image scanning.
Callers must grant `security-events: write` for SARIF upload, including when a
scan is disabled, because GitHub validates the reusable workflow's permissions
before evaluating job conditions.

For a local OCI export, set `publish: false` and provide an `oci-archive`
path. The pilot workflow verifies the digest and Linux architecture of those
archives on both runners.

## Package validation and version updates

Both workflows use the [cardano-up installer](../setup-cardano-up/action.yml).
The runner needs Bash, jq, sha256sum and a GitHub CLI supporting
`gh release verify-asset`. Use `latest` or an immutable tag with exactly one
`cardano-up-<tag>-linux-amd64` asset. In filenames the publisher replaces
`+` with `_`. The installer verifies the SHA-256 digest and GitHub release
attestation against the original tag before running the CLI. A mutable release or
missing verification data stops the job.

Package validation uses the job token. The version updater uses its optional
`token` secret for release lookup, download and attestation verification,
falling back to the job token. For a private `cardano-up-repo`, grant the
updater token read access to the release. The installer clears both GitHub
token variables before running the downloaded CLI.

## Repository checks

The [repository check workflow](../.github/workflows/reuseable-repo-check.yml)
runs one check that is specific to a caller and has no shared workflow. The
required `command` input is a shell command run from the repository root with
Bash error and pipeline failure handling; a non-zero exit fails the check. The
command reaches the shell only through an environment variable, and an empty or
blank command fails the job instead of passing without running anything. The
optional `timeout-minutes` input, default 10, bounds the job. The job needs only
`contents: read`, checks out without persisting credentials, and uses no secrets.

## Flutter APK builds

The [Flutter workflow](../.github/workflows/reuseable-flutter.yml) accepts an
optional `java-version` major version for APK builds, such as `"17"`. It selects
that JDK from the runner's installed `JAVA_HOME_<major>_X64` runtime and configures
Flutter to use it before building. An invalid or unavailable runtime fails the
job. Leaving the input empty preserves Flutter's existing JDK selection;
non-APK jobs do not select Java. The workflow does not upgrade Flutter or Gradle.

## Linux packages

The [Linux package builder](../.github/workflows/reuseable-build-linux-packages.yml)
produces unsigned package inputs on both native architectures. A separate
stable-tag attestation stage follows successful installation checks. The
desktop publisher opts in with `linux-package-config`; its release stays a draft
until the package build and installation tests succeed. With that input empty,
the existing release gates apply.

The [repository publisher](../.github/workflows/reuseable-publish-linux-repositories.yml)
runs only from a private caller's default branch on a scheduled or manual event.
It uses a caller-owned environment for signing and R2 credentials, verifies
stable source provenance, and publishes final packages only to APT/YUM.
See the [package contracts](../linux-packages/README.md) for configuration,
credential names, immutable-content rules, and recovery guarantees.

## Binary releases

The [binary publisher](../.github/workflows/reuseable-publish.yml) reuses only a
draft marked for the same workflow run and binary. A retry skips an existing
asset only when its state, size, and SHA-256 match; mismatches fail for review.
These guarantees do not extend to every other publishing workflow.

Custom binary builds receive `BUILD_DATE` as the checked-out commit timestamp in
UTC. This stabilizes the embedded date only; identical retry binaries also
require a stable toolchain and other build inputs.

The [release-dispatch workflow](../.github/workflows/reuseable-release-dispatch.yml)
notifies the governance receiver in `blinklabs-io/actions`. Its `token` secret
must authorize dispatch to that repository. Calling a public workflow does not
grant access to the receiver.

## Helm charts

[Chart publication](../.github/workflows/reuseable-helm-publish.yml) accepts
checked-out source files, including tracked links to shared files inside the
repository. Git metadata, untracked files, links outside the checkout, and
symlink cycles are rejected before Helm loads chart content.

[Chart deployment](../.github/workflows/reuseable-helm-deploy.yml) requires
`chart-sha256` for the complete archive. For a local chart, use Helm 4.3.1 and
compute the digest with the same packaging settings as deployment:

```sh
# For charts with dependencies, use the committed Chart.lock.
helm dependency build ./charts/app
SOURCE_DATE_EPOCH=0 helm package ./charts/app --destination ./dist/charts
sha256sum ./dist/charts/app-1.2.3.tgz
```

The dependency build is needed only for charts with dependencies. The deployment
job does not configure Helm repositories; dependencies requiring `helm repo add`
cannot rely on repository configuration from a developer machine. Such charts
need repository setup that this workflow does not provide.

Timestamp normalization prevents checkout times from changing archive bytes. For OCI
charts, hash the archive pulled from the registry. Deployment obtains
`kubeconfig` from the selected caller environment; it rejects a caller-supplied
`kubeconfig` secret.

## Windows signing

Call the `sign-windows` composite action on a trusted Windows runner with Java,
after `google-github-actions/auth`. A service account key from that step is
exchanged for the Cloud KMS token directly, so no Google Cloud SDK is needed;
other credentials need an authenticated Google Cloud SDK. Pin the action to a
reviewed commit.
Pass one workspace-relative artifact path per line in `files`, the base64 PEM
`certificate-chain`, the Google Cloud KMS `keystore` and `key-name`, and the
`application-name`. The product URL defaults to the caller's repository URL. The `store-type` input
defaults to `GOOGLECLOUD`; changing the jsign store type does not change the
authentication method.

The action accepts unsigned inputs and verifies the embedded signature it adds.
It signs in place using SHA-256 and an RFC 3161 timestamp. It fails if
Windows rejects the signature or cannot find its timestamp certificate. Sign
the executable payloads before building an installer, then invoke the same
action on the finished MSI before uploading it.

## macOS notarization

The `macos-notarize` action submits a signed `pkg` or `zip` using an existing
notarytool keychain profile and its `keychain` path. It requires an accepted notarization result. For a
package, it staples and validates the ticket, retrying transient stapler
failures. ZIP archives are submitted without stapling. The caller must upload
and attest the same submitted artifact.

The `macos-signing-setup` action imports a Developer ID Application identity
and, for package releases, a Developer ID Installer identity. It creates a
private temporary keychain and notarytool profile. A caller must run
`macos-signing-cleanup` after successful setup, including when a later build,
notarization, verification or upload step fails. Pass the setup action's
`keychain` and `original-keychain` outputs to cleanup and guard that step with
`always()` and the setup step's success outcome. The cleanup restores the
original default keychain and search list, then deletes the temporary keychain.
If restoration fails, the helper keeps recovery data in its temporary directory. Application and
installer certificate passwords and the Apple credentials are supplied by the
caller as secrets.

The `macos-package` action assembles an installer from prebuilt binaries inside
the checked-out workspace. Its JSON `config` contains a `metadata` object,
a `binaries` mapping from each bundled executable name to a workspace-relative
source path, and an `icon` path. Metadata includes `application_name`,
`bundle_id`, `executable`, `icon_name`, `version`, `architecture`, and
`binary_names`. Optional settings include `cli_symlink`, `minimum_macos`,
`description`, `organization`, and `notification_alert_style`.

The default `signed` mode requires both Developer ID identities, signs the
binaries, bundle and package, and verifies their signatures. The `unsigned`
and `adhoc` modes support development builds. Assembly publishes the completed
package without overwriting an existing output. A signed release must pass the
result through notarization and package verification before upload and
attestation. The action emits the resulting absolute path as `package`.

The `macos-package/verify` action checks the package's Developer ID Installer
signature, Gatekeeper assessment, and stapled ticket. Its default installation
check is for disposable runners. It refuses to replace a pre-existing app or
receipt, checks each installed binary's signature and architecture, and removes
the installation, its receipt and any CLI link created by the test. Set
`install` to `false` when only signature and notarization checks are desired.

The `macos-package/sign-zip` action signs and verifies a workspace-contained CLI
executable, then creates a ZIP containing the signed copy under the configured
binary's name. It leaves the input unchanged and publishes the archive without
overwriting an existing file. Submit the resulting `archive` output to
`macos-notarize` with `format: zip`, and upload and attest that same ZIP.

The `macos-package/build` action builds configured Go executables and returns a
workspace-relative output directory for the package and CLI ZIP actions. Each
binary setting supplies its name, module directory, package, CGO requirement and
build tags. Version strings default to `git describe` and normally drop a
leading `v`; `version_prefix: preserve` keeps it when the product contract
requires it. An optional web setting builds the web project in a temporary copy
or reuses an existing bundle, rejects placeholder content, and temporarily stages
it for Go embedding. The original embed directory is restored after the build,
and concurrent builds targeting it are rejected.

Completed binary directories are published atomically without overwriting an
existing output. If a process stops after publication, the complete directory
remains and a retry refuses to replace it. The caller can inspect or remove its
own completed build output before retrying.

The `macos-release` composite action composes those helpers. Its JSON `config`
selects `artifact_type` (`pkg` or `zip`), `artifact_basename`, and the shared
binary `build` settings. A package also supplies `metadata` and an `icon` path;
a ZIP supplies `cli_binary` and `signing_identifier`. The builder supplies the
resolved version, architecture and binary names to the package metadata. Product
callers own the configuration and pass Apple credentials as secrets.

Signed packages are built, notarized, stapled and verified before the action
returns their path. Signed CLI ZIPs are built, signed and notarized before their
path is returned. The action restores signing keychain state even when a later
step fails. Tag runs require signed mode. `unsigned` and `adhoc` modes are for
package development builds. Callers must upload and attest the returned artifact
only after the action succeeds.

The desktop publisher accepts the optional `macos-release-config` input. When
set, the configuration must describe a package, its `artifact_basename` must
equal `application-name`, and `build.version_prefix` must be `strip` or omitted.
The publisher rejects incompatible settings before building or signing. An empty
input retains the existing desktop packaging contract.

The reusable `reuseable-test-macos-release.yml` workflow builds a signed test
artifact only on a manual dispatch from the caller's default branch. It uploads
the verified artifact to the workflow run and does not publish a release.
Governance configuration and generated caller workflows belong in
`blinklabs-io/actions`; this repository owns the reusable implementations and
their input, output, secret, and verification contracts. Product repositories
own their source and assets. Callers provide credentials as declared secrets.

Python helpers are checked with Ruff formatting and linting, mypy, and the
Python behavior tests invoked by the Go test suite. Tool versions are pinned in
`requirements-python-checks.txt`; `pyproject.toml` defines their scope and
settings.

## Credentialed jobs

Go, desktop and Docker release publishers accept push, release and manual
events. Tag and branch requirements still apply. The Linux repository publisher
requires a scheduled or manual run on a private repository’s default branch.
Release dispatch accepts a release event or a successful `workflow_run` from
a push. Version updaters accept scheduled, push and manual events. Helm
deployment requires a push or manual run on the default branch.
Use protected branches, tags and environments for trusted sources.

Flutter analysis and tests can run on pull requests. Requesting Google services
configuration requires a push or manual run and fails before checkout otherwise.
An empty `GOOGLE_SERVICES_JSON` fails the step before it creates the file.

With `run-gosec` enabled, scheduled, manual and push runs scan and upload
SARIF to GitHub code scanning in the same job. The job needs `contents: read`
and `security-events: write`. On other events, including pull requests, the
read-only `govulncheck` job runs gosec and prints findings in the log. Both
scans share the job’s `timeout-minutes` budget (10 minutes by default).
Increase it when the two scans together need more time.
