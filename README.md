# cardinalityd

[![release](https://img.shields.io/github/v/release/alexremn/cardinalityd?sort=semver&color=blue)](https://github.com/alexremn/cardinalityd/releases)
[![Go Reference](https://pkg.go.dev/badge/github.com/alexremn/cardinalityd.svg)](https://pkg.go.dev/github.com/alexremn/cardinalityd)
[![Marketplace](https://img.shields.io/badge/marketplace-cardinalityd--budget--check-blue?logo=github)](https://github.com/marketplace/actions/cardinalityd-budget-check)
[![License](https://img.shields.io/github/license/alexremn/cardinalityd)](LICENSE)

Find the metrics and labels that drive your time series count — and what
they cost — in one command, against any Prometheus-compatible backend.

- **Vendor-neutral.** Reads a `/metrics` endpoint directly, the HTTP API of
  Prometheus, Thanos, VictoriaMetrics, Grafana Mimir or Cortex, or
  OpenTelemetry metrics as the Collector writes them to a file.
- **Safe on production.** A fixed, documented set of bounded API calls: no
  PromQL, no regex over metric names, four requests at a time by default.
  See [docs/API_CALLS.md](docs/API_CALLS.md).
- **Says what to do.** Flags labels whose values look like IDs, timestamps,
  IPs or raw request paths, and prints the relabel configuration to fix them.
- **Budgets as code.** A budget file in the repository, and `check` fails a
  pull request that adds an unbounded label or a nightly job when
  production leaves its caps. See [docs/BUDGET.md](docs/BUDGET.md).
- **One static binary.** No CGO, no database, no agent.

![cardinalityd top on a scrape, then check failing a pull request that adds unbounded labels](docs/demo.gif)

## Install

### Homebrew

macOS and Linux:

```sh
brew install alexremn/tap/cardinalityd
```

### Binaries

Download the archive for your platform from the
[releases page](https://github.com/alexremn/cardinalityd/releases) — linux
and darwin on amd64 and arm64 as `.tar.gz`, windows/amd64 as `.zip` — with
`checksums.txt`, then verify and unpack:

```sh
VERSION=0.2.5   # the release you downloaded
sha256sum --ignore-missing -c checksums.txt   # macOS: shasum -a 256 --ignore-missing -c checksums.txt
tar -xzf cardinalityd_${VERSION}_linux_amd64.tar.gz
./cardinalityd --version
```

From v0.2.1, each archive also has a build provenance attestation, which
shows it was built by this repository's release workflow from the tagged
commit. With the [GitHub CLI](https://cli.github.com/):

```sh
gh attestation verify cardinalityd_${VERSION}_linux_amd64.tar.gz --repo alexremn/cardinalityd
```

Each archive holds `cardinalityd` (`cardinalityd.exe` on Windows),
`LICENSE`, `NOTICE` and `README.md`. The archives are reproducible: `make
dist VERSION=vX.Y.Z` on the same commit gives byte-identical files.

In GitHub Actions, the action `alexremn/cardinalityd/setup` downloads the
archive of a release for the runner and checks its SHA-256 against
`checksums.txt` before it installs it, from v0.2.0
([docs/BUDGET.md](docs/BUDGET.md#the-github-action)). It runs on Linux and
macOS runners, X64 or ARM64, that have `gh` and `sha256sum` or `shasum`,
as GitHub's hosted runners do.

### Container image

```sh
docker run --rm ghcr.io/alexremn/cardinalityd:0.2.5 --version
```

The image (linux/amd64, linux/arm64) is distroless: CA certificates, a
non-root user (uid 65532), no shell. The entrypoint is `cardinalityd`.

An exposition from stdin:

```sh
curl -s http://localhost:9100/metrics | \
  docker run --rm -i ghcr.io/alexremn/cardinalityd:0.2.5 analyze --source scrape --target -
```

A token as a read-only file, readable by uid 65532:

```sh
docker run --rm -v "$PWD/token:/token:ro" ghcr.io/alexremn/cardinalityd:0.2.5 \
  top --source prom-api --target https://prometheus.example --bearer-token-file /token
```

### From source

`make build`, which needs only Docker and `make`, writes `bin/cardinalityd`
for the host platform. With a Go toolchain of the version in `go.mod` or
later:

```sh
go install github.com/alexremn/cardinalityd/cmd/cardinalityd@v0.2.5
```

Such a build reports its module version, `v0.2.5`, but no commit or build
date, and it is not byte-identical to the release archives.

## Quickstart

You need Docker and `make`; nothing else is installed on the host.

```sh
make build     # writes bin/cardinalityd for your platform
make demo      # starts a synthetic target, Prometheus, VictoriaMetrics and an OpenTelemetry Collector, runs the tool against each
```

Against your own systems:

```sh
bin/cardinalityd top --source prom-api --target http://localhost:9090
bin/cardinalityd top --source scrape   --target http://localhost:9100/metrics
curl -s http://localhost:9100/metrics | bin/cardinalityd analyze --source scrape --target -
bin/cardinalityd top --source otlp     --target metrics.jsonl   # the Collector's file exporter
```

This is the Prometheus part of `make demo`. The target exposes one exploding
label per kind of finding, next to ordinary metrics that must stay clean:

```
$ cardinalityd top --source prom-api --target http://prometheus:9090 --limit 8 --pricing grafana-cloud --teams /etc/cardinalityd/teams.yaml

Source:   prom-api http://prometheus:9090 (prometheus 3.16.0)
Series:   14,282 total, 14,120 analyzed in 8 metrics
Cost:     $91.78/month estimated for the analyzed series (grafana-cloud, price data of 2026-11-14)
Findings: 7

RANK  METRIC                          SERIES  SHARE  COST/MONTH  WORST LABEL         FINDINGS
   1  fixture_hex_spans_total          2,000  14.0%      $13.00  trace_id (2,000)           1
   2  fixture_ip_connections           2,000  14.0%      $13.00  client_ip (2,000)          1
   3  fixture_numeric_orders_total     2,000  14.0%      $13.00  order_id (2,000)           1
   4  fixture_path_requests_total      2,000  14.0%      $13.00  path (2,000)               1
   5  fixture_pod_restarts_total       2,000  14.0%      $13.00  pod (2,000)                1
   6  fixture_timestamp_events_total   2,000  14.0%      $13.00  started_at (2,000)         1
   7  fixture_uuid_requests_total      2,000  14.0%      $13.00  request_id (2,000)         1
   8  fixture_http_requests_total        120   0.8%       $0.78  handler (6)                0

BY OWNER
OWNER     SERIES  SHARE  COST/MONTH
unowned    5,332  37.8%      $34.66
payments   4,000  28.3%      $26.00
platform   2,668  18.9%      $17.34
edge       2,120  15.0%      $13.78

FINDINGS
METRIC                          LABEL       FINDING       CONFIDENCE  DISTINCT  EXAMPLE                               FIX
fixture_uuid_requests_total     request_id  uuid                 95%     2,000  000d10a8-49a9-425c-8f1a-905b62e040a3  drop-label
fixture_pod_restarts_total      pod         pod-suffix           90%     2,000  checkout-2qg5xjbxw-mpblm              drop-label
fixture_timestamp_events_total  started_at  timestamp            90%     2,000  2020-01-04T08:43:45Z                  drop-label
fixture_hex_spans_total         trace_id    hex-id               85%     2,000  0071c672a4562dcd0404658ed4786d40      drop-label
fixture_ip_connections          client_ip   ip-address           85%     2,000  0.228.29.238                          drop-label
fixture_path_requests_total     path        path-with-id         85%     2,000  /api/users/100132/orders              normalize-label
fixture_numeric_orders_total    order_id    numeric-id           75%     2,000  110718                                drop-label

Run `cardinalityd fix <metric>` with the same source flags for relabel configuration.
```

## Commands

### `top` — the worst offenders

One line per metric, ranked by series, with the estimated monthly cost and
the label with the most distinct values. `--teams` adds who owns the series.
A metric that could not be analysed in full is marked with `*`. One whose
series were cut, or whose fetch failed once the backend had listed it or
some of its series had arrived, stays in the ranking with the larger of the
series count the backend lists for it and the series received, so the
metric too large to fetch, the one you most need to see, keeps its place;
one whose server-side summary left out some labels keeps the backend's
count. A failure with nothing known about the metric is a warning.

### `analyze` — the full picture per metric

```
$ cardinalityd analyze --source prom-api --target http://victoriametrics:8428 --limit 3

Source:   prom-api http://victoriametrics:8428 (victoriametrics)
Series:   14,277 total, 6,000 analyzed in 3 metrics
Cost:     $0.40/month estimated for the analyzed series (selfhosted, price data of 2026-11-14)
Findings: 3

#1 fixture_hex_spans_total (counter)  2,000 series (14.0%)  $0.13/month
LABEL     DISTINCT  SERIES  ENTROPY  TOP VALUES
trace_id     2,000   2,000    ~1.00  003595a9a2f7f89ccd7b69c… (1), 005218c8a90619439240a67… (1), 0071c672a4562dcd0404658… (1), …
env              3   2,000     0.14  prod (667), staging (667), dev (666)
…
```

The metric's type follows its name when the source declares it. For every
label: distinct values, how many of the metric's series carry it, an entropy
score from 0 (one value everywhere) to 1 (a different value on every series),
and its top values by series. `~` marks an estimate.

### `fix` — what to change

```
$ cardinalityd fix fixture_path_requests_total --source prom-api --target http://prometheus:9090

# Suggested metric_relabel_configs for metric "fixture_path_requests_total".
# Fix the instrumentation first; these rules only limit the damage at scrape time.
metric_relabel_configs:
    # Label "path": heuristic "path-with-id", confidence 0.85.
    # Recommendation: Label with the route template (for example /users/:id) instead of the raw request path.
    # Option: Replace the last ID segment of the label value with :id at scrape time, which also drops a query string or fragment; repeat the rule once per additional ID segment.
    # Caveat: Series that differ only by this label merge into one. Prometheus does not aggregate merged samples: within a scrape the first sample wins and the others are rejected as duplicates. Use this only when the remaining labels still identify every series; otherwise aggregate with a recording rule or stream aggregation, or fix the instrumentation.
    - source_labels: [__name__, path]
      regex: fixture_path_requests_total;([^?#]*)/(?:[0-9]{2,}|[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}|[0-9a-fA-F]{8,})(/[^?#]*)?(?:[?#].*)?
      target_label: path
      replacement: ${1}/:id${2}
    # Alternatives, commented out; uncomment one to use it instead:
    # Option: Drop the whole metric at scrape time.
    # Caveat: Drops every series of the metric at scrape time. Dashboards, alerts and recording rules that use it stop working.
    # - source_labels: [__name__]
    #   regex: fixture_path_requests_total
    #   action: drop
```

Read the caveats. Removing or rewriting a label at scrape time merges
series, and Prometheus does not aggregate merged samples. The real fix is in
the instrumentation, and the output says so first. Relabel rules are
Prometheus configuration, so `fix` does not take `--source otlp`
([why](#opentelemetry-otlp)).

### `diff`, `check` and `budget init` — budgets as code

They work on the JSON reports of `analyze`, and `check` also on a budget
file; none of them reads anything else or sends a request. `diff`
shows what changed between two reports; `check` judges a report against a
budget file, and against a baseline report, and exits with code 4 when the
budget is violated; `budget init` writes a starter budget from a report.
See [Cardinality budgets](#cardinality-budgets) below and the reference,
[docs/BUDGET.md](docs/BUDGET.md).

### JSON

`--format json` on `analyze` and `top` writes the full report. Its shape is
a versioned public contract:
[schema/report.v1.schema.json](schema/report.v1.schema.json). The results
of `diff --format json` and `check --format json` are contracts of their
own, [schema/diff.v1.schema.json](schema/diff.v1.schema.json) and
[schema/check.v1.schema.json](schema/check.v1.schema.json); they carry a
`kind` (`diff`, `check`) that a report does not have.

```sh
cardinalityd analyze --source scrape --target http://app:8080/metrics --format json \
  | jq -r '.findings[] | "\(.metric){\(.label)}: \(.name) (\(.confidence))"'
```

- Fields may be added within `schema_version` 1; ignore the ones you do not
  know. The schema is exact for the release it ships with, so validate a
  document against that release's schema. Removing or renaming a field
  changes the version. The same holds for the three schemas. A schema's
  `$id` names the file in this repository, not one release; the schema of
  a release is at
  `https://raw.githubusercontent.com/alexremn/cardinalityd/<tag>/schema/<name>.v1.schema.json`.
- `summary.total_estimated_monthly_cost_usd`, added in v0.2.0, is the
  estimated cost of `total_series`, where `estimated_monthly_cost_usd` is
  that of the analysed series. Reports of v0.1.0 lack it and are still
  valid documents of version 1.
- Every finding carries its `suggested_fix`, including the relabel rules
  `fix` prints (`options`, an empty array with `--source otlp`).
- A metric's `type` (`counter`, `gauge`, `histogram`, `gaugehistogram`,
  `summary`, `info` or `stateset`) is there when the source declares it:
  the `# TYPE` lines of a scrape, `/api/v1/metadata` on the API, the data
  kind in OTLP. A series such as `x_bucket` takes the type of its family `x`.
- `complete`, `distinct_values_exact` and `distribution_exact` say which
  numbers are partial or estimated. A metric is `complete: false` when only
  part of its series was analysed (cut at `--max-series-per-metric` or by
  the backend, or not all fetched), or when a backend summary left out some
  of its labels (a label list cut at the top-N, a label in only one of
  VictoriaMetrics' lists, a label Mimir left out of its answer). `warnings`
  lists everything that makes the report less than it appears; with JSON on
  stdout they are also printed to stderr.
- Label values longer than 256 bytes are abbreviated to a prefix and a hash.

## Cardinality budgets

A budget file in the repository says how large the metrics may be and
which changes need a review. In a pull request, CI captures a report of the
base commit and one of the head, the same way, and `check` judges the head
against the budget and the base. CI traffic is synthetic, so the gate looks
for new findings, new labels and new metrics rather than for size. The
budget of the demo fixture,
[demo/cardinality-budget.yaml](demo/cardinality-budget.yaml):

```yaml
version: 1

defaults:
  # Sized above the largest fixture make e2e serves (E2E_SCALE up to 20,000
  # series per exploding metric), so that an unchanged capture passes at any
  # documented scale; what fails a pull request here is what it adds.
  max_series: 25000
  max_label_values: 25000
  findings: deny       # with a baseline, only findings the baseline does not have
  new_metrics: deny
  new_labels: deny
```

The three commands:

```sh
cardinalityd budget init --report base.json > cardinality-budget.yaml   # a starter budget to review
cardinalityd diff base.json head.json                                   # what changed
cardinalityd check --budget cardinality-budget.yaml --report head.json --baseline base.json
```

`make gate` runs the gate on the demo fixture: an unchanged head passes,
and a head in which three metrics gained seven unbounded labels fails with
exit code 4. `make gate` prints only a one-line summary for the mutated
head; checked by hand, it reads:

```
$ cardinalityd check --budget demo/cardinality-budget.yaml --report bin/gate/mutated.json --baseline bin/gate/base.json --limit 4
FAIL: 14 denied, 0 warned, 0 waived, 0 incomplete

Budget:   demo/cardinality-budget.yaml (version 1)
Report:   scrape bin/gate/mutated.prom, generated 2026-11-16T16:30:34Z: 1,677 of 1,677 series analysed in 14 metrics
Baseline: scrape bin/gate/base.prom, generated 2026-11-16T16:30:34Z: 1,677 of 1,677 series analysed in 14 metrics

VIOLATIONS
- finding: label "pod" of metric "fixture_cpu_seconds_total" looks unbounded: the "pod-suffix" heuristic flags it with 90% confidence
- finding: label "trace_id" of metric "fixture_cpu_seconds_total" looks unbounded: the "hex-id" heuristic flags it with 85% confidence
- finding: label "client_ip" of metric "fixture_http_requests_total" looks unbounded: the "ip-address" heuristic flags it with 85% confidence
- finding: label "path" of metric "fixture_http_requests_total" looks unbounded: the "path-with-id" heuristic flags it with 85% confidence
… 10 more violations not shown; `--format json` has all of them

Pre-existing findings: 7 findings on labels that have findings in the baseline too; they were not judged.
error: the budget is violated: 14 denied violations
```

The exit code is 4. Each new label is reported twice, as a finding the
base does not have and as a new label; the findings the base has too are
counted and not judged. `--format markdown` writes the same for a job
summary or a pull-request comment, `--format github` as annotations of the
pull request, `--format json` as a document of its own schema.

In GitHub Actions, from v0.2.0, the first release with `check`:

```yaml
- uses: alexremn/cardinalityd/setup@v0.2.5      # puts cardinalityd on PATH
# ... capture base.json and head.json with cardinalityd analyze ...
- uses: alexremn/cardinalityd@v0.2.5
  with:
    budget: head/cardinality-budget.yaml
    report: head.json
    baseline: base.json
```

[examples/](examples/) has the whole pull-request gate and a nightly guard
of production (`analyze --source prom-api`, then `check --no-baseline`),
and [docs/BUDGET.md](docs/BUDGET.md) every key of the budget file, every
rule, the exit codes, the formats, the Action and the known limits.

## What gets flagged

| Finding | Label values that look like | Example |
|---|---|---|
| `uuid` | UUIDs | `550e8400-e29b-41d4-a716-446655440000` |
| `hex-id` | hexadecimal identifiers (trace IDs, hashes) | `4bf92f3577b34da6a3ce929d0e0e4736` |
| `numeric-id` | numeric identifiers | `order_id="48213"` |
| `timestamp` | Unix epochs and ISO 8601 times | `2026-11-14T09:30:00Z` |
| `ip-address` | IPv4/IPv6 addresses, with or without port | `10.4.1.17:53211` |
| `pod-suffix` | Kubernetes generated pod names | `checkout-7d4b9c6f5-x2k8p` |
| `path-with-id` | request paths with an ID segment | `/api/users/42/orders` |

The heuristics judge the *shape* of the values, so most unbounded labels
are caught while they still have two values — the point when you run this in
CI. Two kinds need more: a pod name whose suffix could also be an ordinary
word needs five distinct values, and numbers need an ID-like label name and
sparse values, or else 1,000 distinct values.
Confidence grows with the number of values seen: two UUIDs are suspicious
(68 %), fifty are conclusive (95 %). `--min-confidence` moves the bar
(default 0.5).

What is deliberately left alone, to keep the list worth reading:

- a label with a single value: it adds no series, whatever it looks like;
- a grouping dimension: fewer than 100 values spanning 100 or more series
  each on average, such as three cluster IDs across ten thousand series;
- `_info` metrics with fewer than 100 values of the label: they exist to
  carry identity;
- numbers that look like indexes or counts: `code`, `cpu`, `shard_id="0".."11"`.
  A numeric label needs an ID-like name and sparse values, or 1,000 distinct
  values;
- `le`, `quantile`, `instance` and `job`, and with `--source otlp` the
  labels that come from resource attributes and the scope
  (`--ignore-label` replaces the list).

Known limits: small sequential IDs (`user_id="1"`, `"2"`) read as indexes
until there are 1,000 of them; pod churn is invisible in a single snapshot of
a small cluster; `1.2.3.4` as a version string reads as an IP address.

## Cost estimates

```sh
cardinalityd top ... --pricing datadog         # or grafana-cloud, selfhosted (default)
```

Prices live in a versioned data file
([internal/pricing/data/prices.yaml](internal/pricing/data/prices.yaml)),
not in code. They are list prices and stated assumptions, with the date they
were checked; allotments, commitments and discounts are not modelled. Copy
the file, put in your own numbers and pass it with `--prices`. Like the
ownership and budget files, it must not use YAML aliases.

## Ownership

`--teams` attributes series to owners with ordered rules; the first match
wins. `*` matches any run of characters; `__name__` is the metric name.

```yaml
version: 1
default: unowned
rules:
  - owner: payments
    match:
      namespace: [payments, billing-*]
  - owner: platform
    match:
      __name__: ["node_*", "kube_*"]
```

A rule that names a label none of the analysed metrics has is reported: it is
usually a typo. YAML aliases are refused in this file, and so is an owner,
in a rule or as `default`, longer than 1,024 bytes, which a report could
not hold.

## Backends

`--source prom-api` works against any server of the Prometheus HTTP API and
detects which one it talks to; nothing is configured, and nothing is assumed
about a backend it cannot identify. Tested with Prometheus 3.16.0, Thanos
0.42.5, VictoriaMetrics 1.156.0, Grafana Mimir 3.2.5 and Cortex 1.21.1.

| Backend | `--target` | What you must give | How metrics are ranked | How a metric is analysed |
|---|---|---|---|---|
| Prometheus | `http://prometheus:9090` | — | TSDB status | its series |
| Thanos Query | `http://thanos-query:10902` | — | TSDB status | its series |
| VictoriaMetrics | `http://vm:8428`, or `…/select/<tenant>/prometheus` (cluster) | — | TSDB status | server-side summary |
| Grafana Mimir | `http://mimir:9009/prometheus` | `--header "X-Scope-OrgID: <tenant>"`; for ranking, the per-tenant limit `cardinality_analysis_enabled: true` | cardinality API, at most 500 metrics | server-side summary |
| Grafana Mimir, cardinality API off (its default) | the same | the tenant header | **cannot rank**: `--metric` or `--limit 0` | its series |
| Cortex | `http://cortex:9009/prometheus` (or the legacy `/api/prom`) | `--header "X-Scope-OrgID: <tenant>"` | **cannot rank**: `--metric` or `--limit 0` | its series |

- **Base path.** Mimir and Cortex serve the Prometheus API under
  `/prometheus` (`-http.prometheus-http-prefix`; Cortex also under
  `/api/prom`). Without it every query answers 404; Mimir still answers
  build info, so there the error names the missing prefix.
- **Tenant.** Mimir and Cortex refuse every query without a tenant
  (`401 no org id`); the tool then says to pass
  `--header "X-Scope-OrgID: <tenant>"`. Cortex answers the ranking call
  with 404 before any call checks the tenant, so there a default run without
  the header is first refused for not being able to rank.
- **Mimir's cardinality API** ranks metrics by size. It is off by default;
  turn it on per tenant with `cardinality_analysis_enabled: true` in the
  runtime overrides, or for all tenants with
  `-querier.cardinality-analysis-enabled`. With it a default run is cheap:
  one ranking call, then at least two calls per metric and one more per
  label with more values than its top list holds; none of them streams
  series.

### Backends that cannot rank metrics

Cortex, Mimir without its cardinality API, and any server without the TSDB
status have no bounded call that says which metrics are largest. The tool
will not quietly turn a default run into a scan of every metric, so **the
default `--limit 20` is refused there**, with an error that offers the two
ways forward:

```
$ cardinalityd top --source prom-api --target http://cortex:9009/prometheus --header "X-Scope-OrgID: e2e"
error: prom-api http://cortex:9009/prometheus: the backend has no TSDB status, so it cannot rank metrics by size (TSDB status: GET /prometheus/api/v1/status/tsdb: HTTP 404 Not Found): name the metrics with --metric, or pass --limit 0 to analyse every metric it lists (at most 10000), at one series request per metric name
```

Mimir without its cardinality API says instead that the per-tenant limit
`cardinality_analysis_enabled` would let it rank.

- `--metric NAME` (repeatable) analyses just those metrics, at one series
  request each;
- `--limit 0` lists the metric names once, then fetches every metric's
  series, one request per name: its cost is the sum over all metrics. At
  most 10,000 names are analysed. When the backend lists more, a warning
  says that only part of them were analysed: a subset the backend chose
  (Prometheus keeps the first by name), not the largest.

### What the numbers mean

| | Series (Prometheus, Thanos, Cortex, Mimir without the API) | VictoriaMetrics summary | Mimir summary |
|---|---|---|---|
| Which series | active within `--lookback` (5m) | the current day | active in the ingesters (a sample within 20 minutes by default) |
| Distinct values | exact up to 100k per label, estimated above | exact | exact |
| Top values, entropy | exact up to 100k values per label | exact up to 100 values per label, entropy estimated above | the same as VictoriaMetrics |
| Ownership (`--teams`) | yes | no: no series are seen | no: no series are seen |
| Metric type | from `/api/v1/metadata`; none when the backend lists 10,000 or more families | the same | the same |
| Large metrics | cut at `--max-series-per-metric` (1M) and marked incomplete | no cut | no cut |
| Labels | every label of the fetched series | at most `max(top-k, 100)` per metric; a metric with more, or a label in only one of its lists, is marked incomplete | at most `min(max(top-k, 100), 500)` per metric; a metric with more, or a label Mimir leaves out, is marked incomplete |

- **Prometheus:** `total_series` is the head block's count, which includes
  series that stopped receiving samples in the last hours. A metric's own
  count covers the lookback window, except for a metric marked incomplete,
  whose count is the larger of the one the backend lists for it and the
  series received.
- **Thanos Query** sums the TSDB statistics of its stores without
  deduplicating them: behind replicated Prometheus servers (an HA pair) the
  total and the ranking are upper bounds, each replica counted once. A
  metric's series are streamed through the querier, which deduplicates them,
  so a complete metric shows the deduplicated count and an incomplete one
  the larger of the summed count and the series received. Series carry the
  stores' external labels, which appear as labels with one value. Every
  series call carries `partial_response=false`, so a timeout or a store
  that is down is a failure, not a metric without series.
- **VictoriaMetrics** refuses to list the series of any metric larger than
  its `-search.maxSeries` (30,000 by default), so the tool uses the
  statistics VictoriaMetrics computes itself, over the current day;
  `--lookback` only sets the window of the label value samples there.
- **Grafana Mimir** with the cardinality API counts the series active in its
  ingesters. It has no time window, so `--max-series-per-metric` does not
  apply and `--lookback` only sets the window of the label value samples
  (the tool says so when either is given), and it does not read long-term
  storage. The total is the tenant's.
  Without the API, Mimir is analysed like Prometheus.
- **Cortex** is analysed through its series over the lookback window. Its
  ingesters keep at most 50,000 series of any one metric by default
  (`-ingester.max-series-per-metric`) and reject the rest at write time, so
  a larger metric never exists whole in Cortex, and nothing on the read
  side shows that it was cut.
- **When nothing can be analysed** the report says so instead of looking
  clean: a backend that lists no metrics (Thanos Query does until it has
  found its stores) gives a warning, with the series total it reports next
  to the empty list. A backend that cannot be reached at all (connection
  refused, a DNS or TLS failure, no response headers within `--timeout`)
  stops the run with an error saying so, also with `--metric`. Without build
  info, Thanos Query and Prometheus cannot be told apart, so the backend is
  reported unnamed. A metric name longer than 1,024 bytes, which the
  analysis would refuse, is skipped with one warning counting such names (a
  `--metric` that long is a usage error).

Not supported, or not tested:

- **Thanos Receive** addressed directly has no query API; the tool
  recognises it and asks for Thanos Query instead. Thanos Query in front of
  Receive works.
- **Long-term storage** was not tested on any backend: Thanos Store Gateway,
  Mimir and Cortex store-gateways, compacted or downsampled blocks. Mimir's
  cardinality API never reads them.
- A replication factor above 1, several ingesters or receivers, Thanos with
  `--query.enforce-tenancy`, Mimir's ingest-storage architecture and hosted
  offerings such as Grafana Cloud were not tested.

## OpenTelemetry (OTLP)

`--source otlp` reads the OTLP JSON file format: one
`ExportMetricsServiceRequest` per line, as the Collector's file exporter and
the SDKs' OTLP file exporters write it (one pretty-printed document works
too). `--target` is the file, or `-` for stdin. The same analysis then runs
on what an SDK or a Collector emits, before any backend has stored it.

To get the file, add the Collector's `file` exporter to a metrics pipeline:

```yaml
exporters:
  file:
    path: /otlp/metrics.jsonl   # format: json is the default

service:
  pipelines:
    metrics:
      receivers: [otlp]         # what your SDKs send to, or prometheus
      exporters: [file]
```

`make e2e` runs `otel/opentelemetry-collector-contrib:0.165.0` with its
`prometheus` receiver scraping the demo's fixture
([demo/otelcol.yaml](demo/otelcol.yaml)), and checks that its counters and
gauges come out with exactly the fixture's series counts. Stop the
Collector, or read a rotated file, before the analysis: a file still being
written can end in half an export, which is an error, not a silently
shorter report.

This is the OTLP part of `make demo`, the same fixture as above, written by
the Collector:

```
$ cardinalityd top --source otlp --target /otlp/metrics.jsonl --limit 8

Source:   otlp /otlp/metrics.jsonl
Series:   14,204 total, 14,204 analyzed in 17 metrics
Cost:     $0.95/month estimated for the analyzed series (selfhosted, price data of 2026-11-14)
Findings: 7

RANK  METRIC                          SERIES  SHARE  COST/MONTH  WORST LABEL         FINDINGS
   1  fixture_hex_spans_total          2,000  14.1%       $0.13  trace_id (2,000)           1
   2  fixture_ip_connections           2,000  14.1%       $0.13  client_ip (2,000)          1
   3  fixture_numeric_orders_total     2,000  14.1%       $0.13  order_id (2,000)           1
   4  fixture_path_requests_total      2,000  14.1%       $0.13  path (2,000)               1
   5  fixture_pod_restarts_total       2,000  14.1%       $0.13  pod (2,000)                1
   6  fixture_timestamp_events_total   2,000  14.1%       $0.13  started_at (2,000)         1
   7  fixture_uuid_requests_total      2,000  14.1%       $0.13  request_id (2,000)         1
   8  fixture_http_requests_total        120   0.8%      <$0.01  handler (6)                0

… 9 more metrics not shown; the findings below cover them too

FINDINGS
…
What to change for each finding is in --format json, under suggested_fix.recommendation.
```

14,204 series rather than Prometheus' 14,282: the request duration
histogram is 6 series here, where Prometheus stores 84 (see Histograms
below).

- **A series** is one distinct label set of a metric: its labels after
  the data point's attributes, the resource's and the scope's are merged
  (see Labels) and empty values dropped. Every export of a cumulative
  stream repeats it; it counts once.
- **Labels** are the data point's attributes, the resource's, and the scope
  as `otel.scope.name` and `otel.scope.version`. On a collision the data
  point wins, then the resource, then the scope, and within one list the
  first of a repeated key; a winning empty value means the label is absent.
  Other values than strings are written as the OpenTelemetry specification
  prescribes for protocols without typed values: `true`, `42`, `0.5`,
  arrays and maps as compact JSON, bytes as base64. Metric names stay as
  they are; nothing is translated to Prometheus naming.
- **Resource attributes** are counted like any label but are not flagged by
  default: the default ignore list becomes `le`, `quantile`, `instance`,
  `job` plus every label that came from a resource or a scope (and from no
  data point). An explicit `--ignore-label` still replaces the whole list,
  which is how you ask for findings on resource attributes, for example
  `--ignore-label le`.
- **Histograms.** A histogram or exponential histogram data point is one
  series here; the tool does not invent bucket series. A backend that stores
  classic histograms, as Prometheus does, keeps buckets + 2 series per stream
  (one `_bucket` per bound including `+Inf`, plus `_sum` and `_count`).
  Types: gauge and non-monotonic sum → `gauge`, monotonic sum → `counter`,
  both histograms → `histogram`, summary → `summary`.
- **`fix` does not apply.** Relabel rules are Prometheus scrape
  configuration and would name the wrong things for OTLP data, so
  `fix --source otlp` is a usage error. Each finding keeps its `action` and
  `recommendation` in `analyze --format json`, with an empty `options` array.
- **Limits.** A document, which is one export, may be of any size: it is
  read token by token, and each data point's series is delivered as it is
  read. What is held is bounded: one attribute at 256 KiB as written, one
  attribute list at 1 MiB, a resource at 512 attributes and a data point at
  256, a metric name or attribute key at 1,024 bytes (what the analysis
  accepts; a longer one ends the run), nesting at 128 levels. Values,
  timestamps and exemplars are skipped without being kept. Reading a
  63 MiB document of 585,586 data points, the source alone peaks at 52 MiB,
  most of it the series it remembers; documents of empty elements built to
  amplify memory peak at 10 to 17 MiB or are refused at a limit. The
  distinct series are capped by half of `--memory-limit`
  ([Limits](#limits-the-tool-keeps)). Binary protobuf (`format: proto`) and
  compressed files (`compression: zstd`) are refused with an error that
  says what is expected, and so are field names in snake_case
  (`resource_metrics`), which OTLP JSON does not use.
  Documents of traces, logs or profiles, which one file exporter can write
  next to metrics, are skipped with a warning. The flags of the API and of
  HTTP have no effect and are reported when given on the command line.
- **Field order.** A series needs the resource before the scope's metrics,
  the scope before its metrics and a metric's name before its data points,
  the order every producer checked writes. Another order is read correctly
  while what comes first stays within 1 MiB; beyond that the run fails with
  an error that names the field that must come first. A resource or scope
  left out altogether counts as an empty one that comes last, so the same
  1 MiB and the same error apply.
- **Attributes that cannot be labels** (an empty key, `__name__`, a key
  that is not valid UTF-8, a value of no known kind such as
  `string_value`) are left out, and a warning says how many series that
  touched.

## Limits the tool keeps

- **Requests:** only those listed in [docs/API_CALLS.md](docs/API_CALLS.md);
  at most `--concurrency` (4) at a time; redirects are never followed for
  API calls.
- **Server memory:** a series call makes the backend build up to
  `--max-series-per-metric` label sets (Thanos Query, its sidecar and the
  Prometheus behind it each build them). On a memory-constrained server
  lower that flag and `--concurrency`. The observed costs per backend are in
  [docs/API_CALLS.md](docs/API_CALLS.md).
- **Time:** `--timeout` (2m) bounds the wait for response headers and any
  stall of a response body, not a body that keeps arriving; `--max-duration`
  (1h) bounds the whole run.
- **Memory:** the analysis stops with an error once it would retain more
  than `--memory-limit` (512 MiB; with `--source otlp` half of it) rather
  than being killed by the system. Responses and exposition files are
  size-capped, each API response at a limit sized from what its request
  asked for ([read limits](docs/API_CALLS.md#read-limits)); exceeding a cap
  is an error, never a silent truncation, except on the metadata call, whose
  failure only leaves the metric types out. An OTLP input has no size cap,
  since it may be an endless stdin, so the distinct series the source
  remembers to deliver each once are capped instead: with `--source otlp`,
  `--memory-limit` is split, half bounding the analysis and half the set of
  distinct series at 48 bytes per series, which by default is 5,592,405
  distinct series (`--memory-limit 0`: no cap on either). A
  scraped exposition's `# TYPE` declarations are kept for at most 100,000
  metric families; past that a warning says the rest have no type.
- **Reports read back:** `diff`, `check` and `budget init` read a report
  of at most 64 MiB, in which one element of the top-level `metrics`,
  `findings`, `owners` or `warnings` arrays is at most 8 MiB, a name at
  most 1,024 bytes, `source.target` at most 4,096 bytes, and the whole
  document has at most 5,000,000 array elements. A report can come from an unprivileged job and be read by a
  privileged one, so what reading it can allocate is bounded. Exceeding a
  limit is an error ([reading reports](docs/BUDGET.md#reading-reports)).
  `analyze` and `top` add a warning to a JSON report larger than 64 MiB,
  so `--strict` exits 3 before a later `check` refuses it; a smaller
  `--top-k` or `--limit` makes it fit.
- **Budget files:** at most 8 MiB, 20,000 `metrics` rules of which 1,000
  with a `*`, 20,000 waivers, 10,000 owners, 100 `ignore_labels` patterns,
  and 1,000 entries in one `allowed` list or `max_values` mapping;
  metric, label and owner names, patterns and waiver reasons at most 1,024
  bytes; at most 16 `*` in a pattern. The file is editable in a pull
  request, so its size, the length of any list (20,000 items) and the
  number of keys of a mapping are checked before it is decoded, and the
  other limits after ([all limits](docs/BUDGET.md#limits)).
- **Output:** label values come from whoever can expose a metric. Tables,
  JSON, errors and generated YAML never pass terminal control sequences,
  bidi overrides or other non-printable characters through. Printable
  characters that merely render blank are not filtered. An error is
  printed as at most 50 lines of at most 2,000 characters each, then a
  line that says how many more there were: the YAML and JSON libraries
  quote the input they stumble on.
- **CI logs:** in CI the names this tool prints come from the code under
  review, and the GitHub Actions runner reads a log line as a workflow
  command (`::add-mask::`, `::stop-commands::` and others) when it starts
  with `::` after white space, or contains `##[` anywhere. Every command
  neutralises both. In tables, messages, errors and Markdown the first `#`
  of every `##[` and the first `:` of a text that starts with `::` are
  shown as `�` (U+FFFD); a table line that only starts with `::` through
  its padding is treated the same. In JSON that `#` is written as the
  escape `\u0023`, which a JSON parser reads back as `#`, so values stay
  exact, and no line of the indented document can start with `::`. In the
  YAML that `fix` and `budget init` write it is `\x23`, which YAML reads
  as `#` in the double-quoted values such text is put in; in a comment it
  stays the text `\x23`. A metric named `::error::pwned` with the label
  values `##[add-mask]secret` and `a ##[error]b` (the header of `top` cut
  at `…`):

  ```
  $ cardinalityd top --source scrape --target metrics.prom
  …
  RANK  METRIC          SERIES   SHARE  COST/MONTH  WORST LABEL  FINDINGS
     1  �:error::pwned       2  100.0%      <$0.01  path (2)            0
  $ cardinalityd analyze --source scrape --target metrics.prom --format json | grep -E '"(name|value)": "(::|.u0023)'
        "name": "::error::pwned",
                "value": "\u0023#[add-mask]secret",
  ```

## Authentication and TLS

```sh
export CARDINALITYD_BEARER_TOKEN=...            # or --bearer-token-file
cardinalityd top --source prom-api --target https://prometheus.example \
  --header 'X-Scope-OrgID: team-a' --tls-ca-file ca.pem
```

Basic authentication: `--basic-auth-user` with
`CARDINALITYD_BASIC_AUTH_PASSWORD` or `--basic-auth-password-file`.
The credential options take a file or an environment variable, never a
value on the command line, where other processes could read it. (User
information in `--target` and an `Authorization` passed with `--header` work
too, with that drawback.) Credentials are never printed — a target is shown
without its user information even when it fails to parse — and never
forwarded: redirects to another host or scheme are refused. Sending
credentials to a non-local host over plain `http://`, or over `https://`
with `--tls-insecure-skip-verify`, works and is reported as a warning;
credentials are the bearer token, basic authentication (including user
information in `--target`), and any `--header` whose name contains `auth`,
`cookie`, `key`, `token`, `secret`, `password`, `session` or `credential`
(`Authorization`, `Cookie`, `X-API-Key`), in any case. `HTTP_PROXY` and
`HTTPS_PROXY` are honoured, so with a proxy and an `http://` target the
proxy sees the credentials too.

`--tls-ca-file` adds a PEM bundle to the system's trusted roots;
`--tls-insecure-skip-verify` turns certificate verification off, for a
test backend only.

A report records its target without user information, query string or
fragment, but with its path, and `check` repeats it in its result, the job
summary and a pull-request comment. Pass a token in a header or in user
information, never in the path of `--target`.

## Flags

`analyze` and `top` take the same flags, and `fix` all of them except
`--format`, `--limit`, `--metric`, `--pricing`, `--prices` and `--teams`,
which change nothing it prints, with `--source` `scrape` or `prom-api`
only; `cardinalityd analyze --help` lists them. A `--config` file may carry
keys for all three commands: `fix` skips the ones it does not take, and
only a key no command takes is an error. `diff`, `check` and `budget init`
take only flags of their own and no `--config`; `--help` and
[docs/BUDGET.md](docs/BUDGET.md) list them. The ones you will reach for:

| Flag | Default | |
|---|---|---|
| `--source` | — | `scrape`, `prom-api` or `otlp` |
| `--target`, `-t` | — | URL, file or `-` (scrape); API base URL (prom-api); file or `-` (otlp) |
| `--format` | `table` | `table` or `json` |
| `--limit` | `20` | prom-api: analyse the N largest metrics, `0` for all listed (at most 10,000; Mimir ranks at most 500). A backend that [cannot rank](#backends-that-cannot-rank-metrics) needs `0` or `--metric`. scrape and otlp: everything is analysed; `top` shows the N largest, `analyze` shows all unless set. With `--metric`, every named metric is shown unless `--limit` is given |
| `--metric` | | analyse only this metric (repeatable) |
| `--top-k` | `10` | top values per label |
| `--ignore-label` | see [above](#what-gets-flagged) | label never flagged (repeatable); replaces the whole default list, including the resource labels of otlp |
| `--pricing` | `selfhosted` | `datadog`, `grafana-cloud`, `selfhosted` |
| `--concurrency` | `4` | maximum concurrent API requests |
| `--max-series-per-metric` | `1000000` | series API (Prometheus, Thanos, Cortex, Mimir without the cardinality API): series fetched per metric before it is marked incomplete |
| `--lookback` | `5m` | series API: analyse series active within this window; on VictoriaMetrics and Mimir's cardinality API it only sets the window of the label value samples |
| `--header` | | extra request header (repeatable), such as `X-Scope-OrgID: <tenant>` for Mimir and Cortex |
| `--timeout` | `2m` | wait for response headers, or for more of a body |
| `--max-duration` | `1h` | stop the whole run after this long |
| `--memory-limit` | `512` | MiB the analysis may retain; with otlp half of it, the other half bounding the distinct series at 48 bytes each |
| `--strict` | off | after the output, exit `3` if the report has warnings or incomplete metrics |
| `--config` | | YAML file of defaults, keyed by flag name; the command line wins |

Exit codes:

| Code | Meaning |
|---|---|
| `0` | The output was produced: a report, relabel configuration, a diff or a starter budget; for `check`, the report is within budget. |
| `1` | Failure, such as a backend that cannot be reached or a file that cannot be read; for `check` also a budget that is not valid, or inputs that cannot be judged together. |
| `2` | Usage error. |
| `3` | `--strict` was given and the output was produced, but for `analyze`, `top` and `fix` the report has warnings or incomplete metrics, and for `check` the check passed with incomplete entries or warnings of its own. |
| `4` | `check` only: the budget is violated. The result is written first. |

A report can be partial — one metric of twenty timed out, say — and still
exit `0`: check `warnings` and `complete`, or pass `--strict` in CI. With
`--strict` the output is the same, and stderr ends with a line that counts
what made the run fail. Asking for metrics of which none exists is a
failure. Findings do not change the exit code of `analyze` and `top`;
`check` turns them into violations of the budget.

## Scale

`make scale` streams five million series through the API source — decoding,
sketching and reporting — and fails above 60 seconds or 1 GiB of peak memory.
On an Apple M-series laptop, in Docker:

```
5000000 series in 14 metrics: 2.19s wall, 90 MiB peak RSS (budget 1m0s, 1024 MiB)
```

The server is an in-process fake that answers instantly, so this measures
the tool, not a backend: against a real server the run takes as long as the
server needs to produce the responses.

## Development

Everything runs in Docker; the host needs only `docker` and `make`.

```sh
make check    # gofmt, vet, golangci-lint, tests with -race, the Action's script tests, shellcheck and actionlint
make cover    # coverage with an 80 % floor
make fuzz     # a short pass over every fuzz target
make gate     # the pull-request gate on the demo fixture with the built binary
make e2e      # against real Prometheus, VictoriaMetrics, Thanos, Mimir, Cortex and an OpenTelemetry Collector, budget flows included
make scale    # the five-million-series run, the memory bounds of the OTLP and report readers, the large budget cases
make vuln     # govulncheck over the code the module reaches
make demo     # the guided tour
```

Design and dependency rationale: [ARCHITECTURE.md](ARCHITECTURE.md).
Every request the tool can send: [docs/API_CALLS.md](docs/API_CALLS.md).
Budgets, `check`, `diff`, `budget init` and the Action:
[docs/BUDGET.md](docs/BUDGET.md).
Scope and decisions taken: the design notes of
[phase 1](docs/design/phase-1.md) and [phase 2](docs/design/phase-2.md).
What each release changed: [CHANGELOG.md](CHANGELOG.md). Reporting a vulnerability:
[SECURITY.md](SECURITY.md). Contributing:
[CONTRIBUTING.md](CONTRIBUTING.md).

## Not yet

Reading TSDB blocks directly and an OpenTelemetry Collector processor are
planned and not in this release. For OTLP, not yet: an OTLP receiver or
live endpoint (the source reads files only), binary protobuf files, and fix
rules for the Collector, which would be processor configuration in place of
relabel rules.

## For teams

cardinalityd is free and open source, and it stays that way. If you would
like help with it, its author offers a fixed-price cardinality audit through
DoneRight: a read-only run against your backends, ranked fixes with their
estimated savings, and a budget check set up in one repository.
See [cardinalityd for teams](https://doneright.dev/for-teams/cardinalityd/).

## License

Apache-2.0. See [LICENSE](LICENSE).
