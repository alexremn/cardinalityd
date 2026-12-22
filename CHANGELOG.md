# Changelog

What changed in each release. The release workflow publishes the section
of a tag as the notes of its GitHub release.

## [0.2.5] - 2026-12-22

### Fixed

- Grafana Mimir: label values of up to 2,048 bytes, the longest it accepts
  by default, are read whole; an answer with many values over about
  1.5 KiB used to fail its metric. Many metric names that long no longer
  fail the ranking: they are skipped with a warning, as names over 1,024
  bytes are everywhere.

## [0.2.4] - 2026-12-22

### Fixed

- VictoriaMetrics: label values of up to 4,096 bytes, the longest it
  accepts by default (SQL text, URLs), are read whole; values over about
  1 KiB used to fail their metric, or lose their sample. A server that
  accepts longer values (a raised `-maxLabelValueLen`) can still exceed a
  read limit: a label's top values then leave the metric incomplete, with
  the label's counts and a warning, instead of failing it.
- VictoriaMetrics: a metric whose label list exactly fills the list asked
  for (99 labels by default) is no longer marked incomplete with "at least
  100 labels".
- A `--config` file that cannot be read exits 1, as `--teams` and
  `--prices` do, instead of 2.
- A second Ctrl-C or SIGTERM ends a command that waits for a report on
  stdin.
- The Action's pull-request comment says "not judged" when the install or
  the check failed, instead of keeping the verdict of an earlier run.

### Added

- `analyze` and `top` warn when a JSON report is larger than the 64 MiB
  that `check`, `diff` and `budget init` read, so `--strict` exits 3.

### Security

- The release image is built by a BuildKit image pinned by digest, not by
  a moving tag.

## [0.2.3] - 2026-12-16

### Changed

- Built with the Prometheus libraries v0.317.0 (exposition and relabel
  parsing). Nothing changes in what the tool reports.

## [0.2.2] - 2026-12-16

### Security

- Built with Go 1.27.5, which fixes denial-of-service advisories in
  `net/http` and `encoding/json` (GO-2026-7038, GO-2026-7049, GO-2026-7051,
  GO-2026-7052).

### Fixed

- The Homebrew cask's quarantine step uses `postflight_steps` instead of the
  deprecated `postflight`.

## [0.2.1] - 2026-12-07

The first release since the repository became public. Nothing changes in
what the tool reports.

### Added

- Homebrew: `brew install alexremn/tap/cardinalityd` (macOS and Linux).
- A build provenance attestation for each release archive, to check with
  `gh attestation verify`.
- [CONTRIBUTING.md](https://github.com/alexremn/cardinalityd/blob/main/CONTRIBUTING.md),
  a code of conduct, and issue and pull-request templates.

### Changed

- `--version` of a build that was not stamped with a commit, such as one
  from `go install`, prints only the version instead of
  `(commit none, built unknown)`.
- The plans of phases 1 and 2 moved to
  [docs/design/](https://github.com/alexremn/cardinalityd/tree/main/docs/design).

## [0.2.0] - 2026-12-06

Cardinality budgets as code: one file in the repository says what is
allowed, and a pull request or a nightly job fails when it is broken
([docs/BUDGET.md](https://github.com/alexremn/cardinalityd/blob/main/docs/BUDGET.md)).

### Added

- `cardinalityd diff BASE.json HEAD.json`: metrics, labels and findings
  added, removed or changed between two reports (`table`, `json`,
  `markdown`; `schema/diff.v1.schema.json`).
- `cardinalityd check --budget FILE --report FILE`: judges a report
  against a budget file, optionally relative to a baseline report. Exit
  code 4 when the budget is violated; formats `table`, `json`
  (`schema/check.v1.schema.json`), `markdown` and `github` (annotations).
- `cardinalityd budget init --report FILE`: a starter budget from a report,
  with headroom, that `check --no-baseline` passes on the same report.
- Two composite GitHub Actions: `alexremn/cardinalityd/setup` installs a
  release binary verified against `checksums.txt`; `alexremn/cardinalityd`
  runs the check, annotates, writes the job summary and can comment on the
  pull request. Example workflows: `examples/pr-gate.yml` and
  `examples/nightly-guard.yml`.
- `summary.total_estimated_monthly_cost_usd` in the report (schema version
  1): the estimated cost of all series, not only the analysed ones.
- `go install github.com/alexremn/cardinalityd/cmd/cardinalityd@v0.2.0`
  builds report their module version instead of `dev`.

### Changed

- A plain-HTTP credential warning also covers headers whose name contains
  `auth`, `key`, `token`, `secret`, `password`, `cookie`, `session` or
  `credential`, and a credential sent with `--tls-insecure-skip-verify`
  is reported too. With `--strict`, either now exits 3.
- Conflicting or malformed HTTP settings, such as a bearer token together
  with basic authentication, are usage errors (exit 2), not errors (1).
- Every text output, including the YAML of `fix`, neutralises what the
  GitHub Actions runner would read as a workflow command.
- A `--prices` file refuses YAML aliases, as an ownership file does; the
  `version` of a `--prices` or `--teams` file must be written as an
  integer (`1.9` is refused).
- `--memory-limit` is at most 16,777,216 MiB.

### Fixed

- Reading a report refuses one that lacks a number the budget rules judge
  (`summary.estimated_monthly_cost_usd`, an owner's `series` or cost, a
  finding's `confidence`), which would have read as zero and passed a cap.

## [0.1.0] - 2026-11-15

First release.

### Added

- `analyze`, `top` and `fix`: series per metric, distinct values, top
  values and entropy per label, cost estimates (`selfhosted`, `datadog`,
  `grafana-cloud`), findings for labels whose values look like IDs,
  timestamps, IPs or paths with IDs, and the relabel configuration to fix
  them.
- Sources: an exposition endpoint, file or stdin (`scrape`); the HTTP API
  of Prometheus, VictoriaMetrics, Thanos, Grafana Mimir and Cortex
  (`prom-api`), within a documented set of bounded calls
  ([docs/API_CALLS.md](https://github.com/alexremn/cardinalityd/blob/main/docs/API_CALLS.md)); OTLP JSON files as the
  OpenTelemetry Collector writes them (`otlp`).
- Ownership rules (`--teams`), a config file (`--config`), `--strict`
  (exit 3 on a partial report), and the versioned JSON report
  (`schema/report.v1.schema.json`).
- Reproducible release archives for linux and darwin (amd64, arm64) and
  windows/amd64, with checksums, and a distroless multi-platform image on
  ghcr.io.

[0.2.5]: https://github.com/alexremn/cardinalityd/compare/v0.2.4...v0.2.5
[0.2.4]: https://github.com/alexremn/cardinalityd/compare/v0.2.3...v0.2.4
[0.2.3]: https://github.com/alexremn/cardinalityd/compare/v0.2.2...v0.2.3
[0.2.2]: https://github.com/alexremn/cardinalityd/compare/v0.2.1...v0.2.2
[0.2.1]: https://github.com/alexremn/cardinalityd/compare/v0.2.0...v0.2.1
[0.2.0]: https://github.com/alexremn/cardinalityd/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/alexremn/cardinalityd/releases/tag/v0.1.0
