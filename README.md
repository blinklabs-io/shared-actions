# Shared Actions

Public reusable GitHub Actions workflows for Go CI, Docker and desktop releases,
Flutter, Helm, and dependency updates.

## Use a workflow

Call a workflow at the job level. Use `@main` to adopt changes on new runs or
use a reviewed full commit SHA for a fixed version.

```yaml
name: CI
on: [push, pull_request]
permissions:
  contents: read
jobs:
  test:
    uses: blinklabs-io/shared-actions/.github/workflows/reuseable-go-ci.yml@main
    with:
      module-directories: '["."]'
```

The [action lockfile](.github/workflows/actions.lock) records external action
dependencies in this repository, including actions used by composites. It does
not lock a caller's choice of reusable workflow revision. Same-repository
`$/` actions follow the running workflow's commit.

When dependencies change, run `gh actions-lock` from the repository root,
review the generated diff and run `gh actions-lock --verify`. Install the
[GitHub CLI extension](https://docs.github.com/en/actions/how-tos/secure-your-work/lock-workflow-dependencies)
with `gh extension install github/gh-actions-lock`. Keep changes to `main`
compatible with existing callers, including release and signing jobs.

Browse [workflow definitions](.github/workflows) for inputs, defaults, secrets,
and permissions. The caller controls triggers and supplies required permissions
and secrets. Filenames retain the `reuseable-` spelling for compatibility.
See [release and Helm requirements](docs/workflow-contracts.md) before publishing
or deploying.

The [common Go CI entry point](.github/workflows/reuseable-go-ci.yml) enables
formatting, module checks, vet, lint, tests, NilAway, vulnerability and race checks.
Cheap gates run before expensive stages; distinct binary builds are configured explicitly. Its
[configuration contract](docs/go-ci.md) uses typed inputs and a shared module
matrix. The caller chooses events, supported platforms and required extras.

## Contribute

Read [AGENTS.md](AGENTS.md) for compatibility, security, review, and validation
rules. For workflow changes, run `go test -race ./...`, `go vet ./...`, and
`actionlint`; Windows compiler fixtures also run in CI.
