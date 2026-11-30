# Common Go CI

`reuseable-go-ci.yml` is the common entry point for maintained Go modules.
Governance owns the caller, events, rollout pin and JSON `config` in
`blinklabs-io/actions/repos-config.yaml`. It grants only `contents: read` and
does not accept publishing credentials.

The default configuration tests Go 1.26.x and 1.27.x, explicitly builds and
verifies modules, runs full vet, checks formatting and lint, runs NilAway, and
runs an independent Linux race pass on Go 1.27.x. Static checks and NilAway
each run once using Go 1.26.x. They have no dependency on the test result, so a
test failure does not hide their results. A failed stage still fails the caller.

The scanner versions remain the existing implementation defaults. Upgrading a
scanner is a separate compatibility change. NilAway's analysis toolchain is
selected centrally instead of repeating a setting in every repository.

## Module inventory

An empty configuration selects the root module. A maintained nested module is
declared once, and the same inventory drives tests, lint, formatting, vet,
NilAway and race checks:

```json
{
  "modules": [
    {"working-directory": "."},
    {"working-directory": "openapi"}
  ]
}
```

Common settings are inherited by each module. A module can override required
platforms, dependencies, packages, build tags, services, preparation and extra
test suites. These settings describe a capability, not a repository name.
Module-specific preparation runs from that module's working directory, before
build and vet. A root preparation command that does not apply to a nested
module must be overridden there.

Do not blindly discover every `go.mod` and run it. Firmware, downloadable
documentation snapshots and native web applications need their supported build
environment and checks. Classify those modules during governance migration and
account for their coverage before removing any old workflow.

`go-ci/settings.json` defines accepted settings, types and common defaults.
Go matrices and services use JSON strings as in the existing implementation.
Unknown keys, invalid module paths, duplicate modules, ambiguous per-tool
selectors and excessive matrices are rejected before any module stage starts.
Use `analysis-go-version` and `analysis-platform` instead of distinct linter and
NilAway selectors. Existing per-tool additional-module lists are replaced by
`modules`.

Turning off a baseline check, or changing the standard Go version matrix,
requires a nonempty explanation under `exceptions` for that setting. Such
exceptions must be justified in governance review; a newly reported code
failure is a finding to fix, not an automatic exemption. Checks cannot be
silently disabled with false strings or a race flag that overrides the race
stage. Each JSON configuration is limited to 64 KiB and sixteen modules.

## Compatibility and rollout

The common workflow delegates to `reuseable-go-test.yml` at the same commit.
The existing test, lint, NilAway and security entry points remain available for
pinned callers. Existing test callers retain their input defaults and their
preparation order. Only the new common entry point selects the stronger defaults
and early preparation.

Callers own merge-group triggers and release dependencies. Migrating changes
check names; inspect branch protection and run a pilot before changing a
required check. Preserve release gates and replace superseded workflow files
atomically through governance. Keep paused repositories in the comparison and
render verification without enabling their sync.

Go security remains `reuseable-govulncheck.yml`; its scheduled scanning can be
governed independently of normal PR checks. Go library release and Go module
release are currently separate entry points. Docker CI, Docker publication,
commit policy and release dispatch each retain their existing single entry
point. Their contracts and possible release consolidation are separate from
enabling this Go CI baseline.
