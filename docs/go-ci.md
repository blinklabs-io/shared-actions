# Common Go CI

`reuseable-go-ci.yml` is a read-only CI entry point for Go libraries and
applications. Callers select events, permissions and a reviewed workflow commit.
Typed inputs describe maintained modules, supported platforms and necessary
preparation. Ordinary tests compile their own packages; binary builds run only
when distinct targets, build flags or cross-build targets are configured.

```yaml
jobs:
  ci:
    uses: blinklabs-io/shared-actions/.github/workflows/reuseable-go-ci.yml@<full-commit-sha>
    with:
      module-directories: '[".","openapi"]'
```

## Stage order

```mermaid
flowchart TD
  V[Validate settings] --> F[Formatting and module integrity]
  F --> B[Prepare source, check tidiness, vet, lint and baseline tests]
  B --> T[Remaining test matrix]
  B --> A[NilAway and vulnerability analysis]
  B --> R[Race tests]
  B --> I[Configured additional test suites]
  B --> P[Configured binary and cross-platform builds]
  T --> C[Go CI result]
  A --> C
  R --> C
  I --> C
  P --> C
```

A failed gate prevents later stages from starting. In the baseline, vet and
lint run before normal tests; failures prevent those tests from starting. Formatting and module integrity run without service containers or application
binary builds. The baseline uses one Go
version and Linux runner, covering the configured architectures. Its test
results count toward coverage: the remaining matrix excludes those completed
combinations, and an empty remainder is skipped.

Every maintained module must pass each gate before the next stage begins.
Deeper analysis, race, additional suites and binary builds can run concurrently
after the baseline. They share the service and preparation settings, rather
than inheriting generated files or binaries from another runner. The final
`Go CI` check requires the gates and every enabled stage to pass; an intentionally
unconfigured stage may be skipped. Publishing belongs to the caller and must
depend on CI success and its permitted release event.

## What the checks mean

| Check | Meaning |
|---|---|
| Formatting | Reject repository formatter and gofumpt differences without editing files. |
| Module integrity | Download dependencies and verify that cached archives and extracted files are intact. |
| Module tidiness | After source preparation, require `go mod tidy -diff` to find no changes. |
| Vet and lint | Check the supported source and tests for errors and configured static-analysis findings. |
| Baseline tests | Run normal tests on one supported Linux configuration; `go test` compiles the packages itself. |
| Remaining tests | Exercise the other configured Go versions, platforms and architectures. |
| NilAway | Analyze possible nil flows across the maintained module. |
| Vulnerability scan | Check all module packages for reachable known Go vulnerabilities. |
| Race tests | Run a separate Linux `go test -race` pass. |
| Binary builds | Validate actual command targets, build flags or cross-compilation targets after the baseline. |

Integrity, tidiness, formatting, vet, lint, NilAway, vulnerability scanning and
race detection default to enabled. Disabling a standard quality check requires
`baseline-exception-reason`; disabling race requires `race-reason`. Selecting a
single Go version requires `go-versions-reason`. Reasons describe a reviewed
platform or project constraint; they do not make a failed check pass.

Build flags and target packages enable a binary build automatically.
`run-build: true` without either requires `build-reason`. Library tests do not
need an additional identical `go build`. Preparation can still build an
executable when tests actually launch it; that requirement belongs in the
caller's preparation setting. Release artifacts are produced by the release
workflow; the CI build checks do not publish or upload binaries.

## Reading and rerunning checks

The workflow run summary lists stage results and identifies skipped gates.
Failing test jobs add the affected package, recognized failure details, and a
link to the job log. Job labels identify the stage, module, Go version,
architecture selection, and runner. Audit downstream requirements that depend
on individual job names before adopting a new revision. The aggregate check
keeps the `Go CI` name.

For the same commit, **Re-run failed jobs** reuses successful jobs from the
previous attempt and runs failed jobs and their dependents. New commits need
their own check results. The `setup-go-cache` input defaults to `true` and
controls Go module and build caching. Set it to `false` to run without
the shared cache. Cache hits can speed up fresh checks.

## Matrices and preparation

Defaults test Go 1.26.x and 1.27.x on `ubuntu-26.04`. The baseline uses
`analysis-go-version`, `analysis-platform` and the configured `go-arches`;
those combinations must be present in the test matrix. Race uses Go 1.27.x on a
versioned Ubuntu runner and its host architecture. Ubuntu labels must include
a release; moving `ubuntu-latest` labels are rejected.

`module-directories` is a JSON array shared by all stages. Group modules with
compatible test and build settings in one call. A module with different targets
can use another call to the same template. Firmware, documentation source
snapshots and native UI modules need an assessment of their supported checks
before entering the normal Go matrix.

`pre-test-command` runs from `preparation-directory` (repository root by
default), before the baseline's tidiness, vet, lint and tests. This permits
generated source to contribute its dependencies before tidiness is checked.
`golangci-cgo-enabled` and `nilaway-cgo-enabled` are boolean switches forcing
CGO on for analysis when the module needs it; otherwise Go chooses its default.
Service containers require Linux test runners and remain available in every
stage that runs preparation. They are not provisioned for formatting and
module-integrity checks.

Normal test flags cannot enable or disable the dedicated race pass; both
`-race` spellings are removed from normal tests and the race step enforces its
own instrumentation. `test-tags` selects the supported source for vet, tests,
lint, NilAway, vulnerability analysis and builds. Vulnerability analysis covers
all module packages, even when normal tests select a narrower package set.
NilAway selects tagged source through Go package loading with `GOFLAGS`,
preserving existing Go flags.

The `go-format`, `go-nilaway` and `go-vulncheck` actions contain the shared
operations. Standalone entry points remain available for compatible pinned
callers. Existing test callers retain their default matrix and preparation
order. The optional complete `test-matrix` input supports the common workflow's
remaining combinations without changing those legacy defaults.

Migrating changes check names. Inspect required checks and preserve merge-group
events, specialized suites, release gates and caller comments before adoption.
