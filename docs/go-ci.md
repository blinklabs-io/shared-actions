# Common Go CI

`reuseable-go-ci.yml` can be called by any repository. Its typed inputs configure
Go versions, versioned runner labels, maintained modules and required extras.
The caller owns events, filters, permissions and release dependencies.

```yaml
jobs:
  ci:
    uses: blinklabs-io/shared-actions/.github/workflows/reuseable-go-ci.yml@<full-commit-sha>
    with:
      module-directories: '[".","openapi"]'
```

The default tests Go 1.26.x and 1.27.x and runs an independent Linux race pass
on Go 1.27.x. One quality job per module and target architecture uses Go 1.26.x
for full vet, lint, formatting and NilAway. Those operations run sequentially and report
results even if an earlier quality operation fails, provided Go setup and source
preparation succeeded. The quality job does not depend on the test result.
Any failed operation fails the job.

Matrices express differences in Go version, platform, architecture and module.
Routine quality operations share one setup rather than expanding into a matrix
of tools. The standalone NilAway entry point and Go CI use the same
`go-nilaway` action for tool installation and analysis.

## Caller settings

`module-directories` is a JSON array of repository-relative module paths, shared
by the test, quality and race jobs. Normal build/test flags and extra test suites
apply to each listed module. Group modules with compatible preparation and test
requirements in the same call; use another call to this same template when a
module actually requires a different build environment.

Services and system dependencies remain available in every stage that runs
`pre-test-command`. Preparation runs from `preparation-directory` (the repository
root by default), before build/vet, so one root preparation can support nested
modules. Separate preparation is a caller setting when a module needs it.
Service containers require Linux runners; incompatible platform selections are
rejected before the matrices start.

Do not blindly discover and run every `go.mod`. Firmware, downloadable source
snapshots and native web applications require their supported environment and
checks. Account for their coverage before removing an existing workflow.

Ubuntu runner labels must include a release, such as `ubuntu-26.04` or
`ubuntu-24.04-arm`; moving `ubuntu-latest` labels are rejected. Other native
platforms can be selected explicitly for tests. Analysis defaults to
`ubuntu-26.04`, and race testing requires a versioned Ubuntu runner.

Formatting and NilAway are part of the quality baseline. A caller selecting a
single Go version must provide `go-versions-reason`; a target that cannot run
the race detector must provide `race-reason` when disabling `race-enabled`.
Recorded explanations belong in the calling repository's configuration and
review. A newly reported code failure is a finding to fix, not an automatic
reason to disable a check.

## Compatibility

The common workflow calls implementations at the same commit. Existing test,
lint, NilAway and security entry points remain available for pinned callers.
Existing test callers retain their defaults and preparation order. The common
entry point opts into early preparation and the stronger baseline.

Migrating changes check names. Inspect branch protection and run a pilot before
changing a required check. Preserve merge-group events, release gates and any
specialized checks in the caller. Publish and deployment credentials do not
belong in this read-only CI workflow.

Security scanning remains available through `reuseable-govulncheck.yml` and can
be scheduled independently. Go library and Go module releases currently have
separate entry points. Docker CI, Docker publication, commit policy and release
dispatch also retain their existing entry points.
