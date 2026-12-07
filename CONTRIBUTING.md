# Contributing to cardinalityd

Thanks for taking the time. Bug reports, false positives and false
negatives of the heuristics, and reports of a backend that behaves
differently from what [docs/API_CALLS.md](docs/API_CALLS.md) expects are
as welcome as code.

## Before you start

- For a bug, open an issue with the command, the backend and its version,
  and the output. A report or exposition that reproduces it helps most;
  strip anything private from it first.
- For a feature or a behaviour change, open an issue first, so we can agree
  on the shape before you write the code. The JSON report, the budget file
  and the exit codes are public contracts, and changes to them are made
  with care.
- For a vulnerability, do not open an issue: see [SECURITY.md](SECURITY.md).

## Development

Everything runs in Docker; the host needs only `docker` and `make`.

```sh
make check    # gofmt, vet, golangci-lint, tests with -race, the Action's script tests, shellcheck and actionlint
make cover    # coverage with an 80 % floor
make fuzz     # a short pass over every fuzz target
make gate     # the pull-request gate on the demo fixture
make e2e      # against real Prometheus, VictoriaMetrics, Thanos, Mimir, Cortex and an OpenTelemetry Collector
make scale    # five million series, and the memory bounds of the readers
make vuln     # govulncheck
```

`make check` must pass before a pull request is reviewed. Run `make e2e`
when you change a source or anything that talks to a backend, and `make
scale` when you change what the analysis or a reader holds in memory.

Golden files are updated with `-update` on the package's tests, for
example `go test ./internal/report -update`, run through Docker as the
Makefile does. A changed golden file is a changed output: say why in the
pull request.

Design and the reasons behind it: [ARCHITECTURE.md](ARCHITECTURE.md).

## Pull requests

- One change per pull request, with a test that fails without it.
- Commit messages follow [Conventional Commits](https://www.conventionalcommits.org/):
  `feat: …`, `fix: …`, `docs: …`, `test: …`, `ci: …`, `chore: …`.
- Update the README or the docs when the behaviour a user sees changes, and
  add a line to the `Unreleased` section of [CHANGELOG.md](CHANGELOG.md).
- No new dependency without a reason; ARCHITECTURE.md justifies each one.

By contributing, you agree that your contribution is licensed under the
[Apache License 2.0](LICENSE), as the rest of the project is.

## Code of conduct

Participation is governed by the [Code of Conduct](CODE_OF_CONDUCT.md).
