# Linux packages

Package builds run without repository publication credentials. A separate caller
owns the protected environment used for signing and repository publication.

## Build contract

Call `reuseable-build-linux-packages.yml` with a checkout-relative JSON `config`
path. It builds DEB/RPM packages natively on amd64 and arm64, using Debian 12 and
Rocky Linux 9 minimum environments. Official upstream base images are used
because these package-manager and ABI baselines are required; their resolved
image IDs are recorded in the manifest. Go follows the floating 1.26.x product
toolchain policy. nFPM 2.49.0 is installed separately and may select its newer
toolchain without changing the product compiler.

The product configuration has `schema: 1`, a `build_command` argument array,
`binaries`, `cli_binary`, `desktop_binary`, optional `state_directories` relative
to the user's home, optional numeric `revision` (default 1), and `packages` paths
to nFPM JSON definitions. JSON is accepted by nFPM as YAML. Build commands run in
a disposable source copy without host credentials. Source links must be relative
and remain within the checkout; they are preserved without copying host targets.
The builder supplies
`${PACKAGE_VERSION}`, `${PACKAGE_RELEASE}`, `${GOARCH}`, `${BINARY_DIR}`, and
`${SOURCE_DIR}` in definitions. `dependencies` maps `deb`/`rpm` to dependency
lists; `shared_library_dependencies: true` appends requirements derived inside
the baseline environment. Maintainer scripts and package signing are excluded
from product definitions.

The workflow uploads `linux-packages-<deb|rpm>-<amd64|arm64>` artifacts, each with
packages, lower-revision upgrade fixtures, and `manifest.json`. Build and test
jobs have read-only permissions. Its `publishable` output identifies stable tags;
the desktop publisher then calls `reuseable-attest-linux-packages.yml` in a
separate job that downloads and attests verified inputs without executing product
code. Non-tag CI uses version `0.0.0`; publication requires stable-tag provenance
rather than checking the version alone.
Installation tests exercise upgrades, reinstall/removal, preserved product state,
and a tray window under Xvfb and a session bus. Rocky Linux 10 uses a disposable
Debian Xvfb helper because its repositories do not supply that server; the
application and package transactions still run entirely in Rocky Linux 10.
The helper exposes only a local Unix display socket and window-observation files.
The desktop publisher's optional
`linux-package-config` input adds this build/test gate; empty preserves its prior
release contract. Unsigned inputs are not attached to GitHub releases.

## Publication contract

Call `reuseable-publish-linux-repositories.yml` from a **private** repository's
default branch on `schedule` or `workflow_dispatch`. Supply `environment`,
`source-repositories` (names in the caller organization readable by the App),
and `config` JSON. The workflow loads its signing, R2, and App credentials from
the selected caller environment. Public repositories and PR events cannot run
the publishing job. No source checkout or product build executes in that job.

Only public product source repositories are accepted because release inventory is
served by the public package bucket. Publication credentials stay in the private caller.
Configuration contains `bucket`, the R2 S3 `endpoint`, the HTTPS `public_url`,
the full uppercase OpenPGP primary `fingerprint`, and `repositories`. Each source
specifies `repository`, `producer_workflow` filename, `packages`, a UTC `since`
timestamp, `signer_workflow`, and its reviewed `signer_digest` commit. Both the
producer's tag commit and the attested reusable signer identity are verified.
Missing or expired artifacts fail publication rather than accepting older runs.

The environment requires variable `LINUX_PACKAGES_APP_ID` and secrets
`LINUX_PACKAGES_APP_PRIVATE_KEY`, `LINUX_PACKAGES_R2_ACCESS_KEY_ID`,
`LINUX_PACKAGES_R2_SECRET_ACCESS_KEY`, `LINUX_PACKAGES_SIGNING_KEY` (armored secret
signing subkey), and `LINUX_PACKAGES_SIGNING_PASSPHRASE`. The App needs Contents
read, Actions read, and Attestations read on the configured products only. R2 credentials must be
scoped to the package bucket. The primary key and revocation material stay offline.

Publication is serialized within the caller repository. Keep a single caller
repository per bucket; GitHub concurrency groups do not span repositories.
Each invocation reconciles all eligible releases and refreshes signed indexes,
including staged inventory left by a failed earlier run. Use a repeated caller
schedule because APT metadata expires after seven days.
Unavailable new release inputs are reported as failures after refreshing existing
authenticated releases. Release staging is removed after each attempt. Indexing
downloads one format and architecture at a time and removes package bytes after
generating metadata. A group must fit within three quarters of available scratch
space; provision a larger private runner if this capacity check fails.

Stored package metadata contains an OpenPGP binding between source and final
digests, source commit, and object key. Inventory is similarly authenticated.
The publisher verifies both before reuse, preserves package bytes and historical
hash-addressed indexes, retries root updates, and attempts each root rollback
independently on origin or public-readback failure. Failed restores are reported
alongside the original error. Because RPM's XML and detached signature are separate objects, clients
must retry a signature mismatch encountered across publication; never disable
signature checks. Public readback must match the roots just published.

## Validation

`python3 tests/linux_packages_test.py` runs storage and trust-boundary behavior
tests. `python3 tests/linux_repository_integration_test.py` requires Linux,
nFPM, GnuPG, RPM, createrepo_c, apt-ftparchive, and DNF. It uses disposable keys,
an isolated APT download cache, and a temporary DNF install root. It makes no
R2 requests. DNF requires root even with a temporary install root; run this test
in a disposable Linux environment. `test-linux-packages.yml` executes it in CI.
