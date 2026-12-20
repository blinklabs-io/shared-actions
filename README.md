# Shared Actions

Public reusable GitHub Actions workflows for Go CI, Docker and desktop releases,
Flutter, Helm, and dependency updates.

## Use a workflow

Call a workflow at the job level and pin it to a reviewed full commit SHA:

```yaml
name: CI
on: [push, pull_request]
permissions:
  contents: read
jobs:
  test:
    uses: blinklabs-io/shared-actions/.github/workflows/reuseable-go-ci.yml@<full-commit-sha>
    with:
      module-directories: '["."]'
```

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

### Supply chain security

The [security check](.github/workflows/supply-chain.yml) runs here on pull
requests, pushes to main, and weekly. It uses a read-only token and no caller
secrets. GitHub Dependency Review checks newly introduced dependencies on PRs.
Run the other checks from the repository root on Linux x86-64 or macOS arm64.

```sh
go test -count=1 ./tests/supplychain
bash .github/scripts/check-supply-chain.sh
```

The [policy tests](tests/supplychain) check external action sources and full
commit pins, job write scopes, credential destinations, event gates and
direct downloads. Review policy changes alongside the affected workflow.
The download checks cover known transfer commands and installation paths.
Review new scripts and upstream action code for indirect downloads as well.

The script verifies both scanner downloads before use. Zizmor audits local
workflows and composite actions offline at medium severity or higher. The
check uses no GitHub token for zizmor. Reviewers must verify that each SHA
belongs to the upstream repository and matches any version comment. OSV
queries its service for dependencies in supported manifests, including
fixture modules. A scanner failure fails the check.
