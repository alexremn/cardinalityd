# cardinalityd

Find the metrics and labels that drive your time series count — and what
they cost — in one command, against any Prometheus-compatible backend.

- **Vendor-neutral.** Reads a `/metrics` endpoint directly, or the HTTP API
  of Prometheus or VictoriaMetrics.
- **Safe on production.** A fixed, documented set of bounded API calls: no
  PromQL, no regex over metric names, four requests at a time by default.
  See [docs/API_CALLS.md](docs/API_CALLS.md).
- **Says what to do.** Flags labels whose values look like IDs, timestamps,
  IPs or raw request paths, and prints the relabel configuration to fix them.
- **One static binary.** No CGO, no database, no agent.

## Quickstart

You need Docker and `make`; nothing else is installed on the host.

```sh
make build     # writes bin/cardinalityd for your platform
make demo      # starts Prometheus, VictoriaMetrics and a synthetic target, runs the tool against all three
```

Against your own systems:

```sh
bin/cardinalityd top --source prom-api --target http://localhost:9090
bin/cardinalityd top --source scrape   --target http://localhost:9100/metrics
curl -s http://localhost:9100/metrics | bin/cardinalityd analyze --source scrape --target -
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
A metric the backend could not return in full is marked with `*` and stays
in the ranking with the series count the backend lists for it: the metric too
large to fetch is the one you most need to see.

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
the instrumentation, and the output says so first.

### JSON

`--format json` on `analyze` and `top` writes the full report. Its shape is
a versioned public contract:
[schema/report.v1.schema.json](schema/report.v1.schema.json).

```sh
cardinalityd analyze --source scrape --target http://app:8080/metrics --format json \
  | jq -r '.findings[] | "\(.metric){\(.label)}: \(.name) (\(.confidence))"'
```

- Fields may be added within `schema_version` 1; ignore the ones you do not
  know. The schema is exact for the release it ships with, so validate a
  document against that release's schema. Removing or renaming a field
  changes the version.
- Every finding carries its `suggested_fix`, including the relabel rules
  `fix` prints.
- A metric's `type` (`counter`, `gauge`, `histogram`, `gaugehistogram`,
  `summary`, `info` or `stateset`) is there when the source declares it:
  the `# TYPE` lines of a scrape, `/api/v1/metadata` on the API. A series
  such as `x_bucket` takes the type of its family `x`.
- `complete`, `distinct_values_exact` and `distribution_exact` say which
  numbers are partial or estimated. `warnings` lists everything that makes
  the report less than it appears; with JSON on stdout they are also printed
  to stderr.
- Label values longer than 256 bytes are abbreviated to a prefix and a hash.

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

The heuristics judge the *shape* of the values, so an unbounded label is
caught while it still has two values — the point when you run this in CI.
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
- `le`, `quantile`, `instance` and `job` (`--ignore-label` replaces the list).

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
the file, put in your own numbers and pass it with `--prices`.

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
usually a typo.

## Backends

| | Prometheus | VictoriaMetrics |
|---|---|---|
| How | streams each metric's series (`/api/v1/series`) | server-side aggregates (`/api/v1/status/tsdb`) |
| Which series | active within `--lookback` (5m) | the current day |
| Distinct values | exact up to 100k per label, estimated above | exact |
| Top values, entropy | exact up to 100k values per label | exact up to 100 values per label, entropy estimated above |
| Ownership (`--teams`) | yes | no — series are not exposed |
| Metric type | from `/api/v1/metadata`, at most 10,000 families | the same; gauge histograms have none |
| Large metrics | cut at `--max-series-per-metric` (1M) and marked incomplete | no cut |

VictoriaMetrics refuses to list the series of any metric larger than its
`-search.maxSeries` (30,000 by default), so the tool uses the statistics
VictoriaMetrics computes itself. The backend is detected, not configured.
Path prefixes work: `--target https://vm.example/select/0/prometheus`.

On Prometheus, `total_series` is the head block's count, which includes
series that stopped receiving samples in the last hours. A metric's own count
covers the lookback window — except for a metric marked incomplete, whose
count is the one the backend lists for it.

Mimir, Thanos and Cortex speak the same API and are expected to work through
the Prometheus path where they expose `/api/v1/status/tsdb`. They have not
been tested yet.

## Limits the tool keeps

- **Requests:** only those listed in [docs/API_CALLS.md](docs/API_CALLS.md);
  at most `--concurrency` (4) at a time; redirects are never followed for
  API calls.
- **Server memory:** a series call makes Prometheus build up to
  `--max-series-per-metric` label sets. On a memory-constrained server lower
  that flag and `--concurrency`.
- **Time:** `--timeout` (2m) bounds the wait for response headers and any
  stall of a response body, not a body that keeps arriving; `--max-duration`
  (1h) bounds the whole run.
- **Memory:** the analysis stops with an error once it would retain more
  than `--memory-limit` (512 MiB) rather than being killed by the system.
  Responses and files are size-capped; exceeding a cap is an error, never a
  silent truncation.
- **Output:** label values come from whoever can expose a metric. Tables,
  JSON, errors and generated YAML never pass terminal control sequences,
  bidi overrides or other non-printable characters through. Printable
  characters that merely render blank are not filtered.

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
credentials over plain `http://` to a non-local host works and is reported
as a warning. `HTTP_PROXY`/`HTTPS_PROXY` are honoured, so with a proxy and an
`http://` target the proxy sees the credentials too.

## Flags

`analyze` and `top` take the same flags, and `fix` all of them except
`--format`, `--limit` and `--metric`; `cardinalityd analyze --help` lists
them. The ones you will reach for:

| Flag | Default | |
|---|---|---|
| `--source` | — | `scrape` or `prom-api` |
| `--target`, `-t` | — | URL, file or `-` (scrape); API base URL (prom-api) |
| `--format` | `table` | `table` or `json` |
| `--limit` | `20` | prom-api: analyse the N largest metrics, `0` for all listed (at most 10,000). scrape: everything is analysed; `top` shows the N largest, `analyze` shows all unless set |
| `--metric` | | analyse only this metric (repeatable) |
| `--top-k` | `10` | top values per label |
| `--pricing` | `selfhosted` | `datadog`, `grafana-cloud`, `selfhosted` |
| `--concurrency` | `4` | maximum concurrent API requests |
| `--max-series-per-metric` | `1000000` | Prometheus: series fetched per metric before it is marked incomplete |
| `--lookback` | `5m` | Prometheus: analyse series active within this window |
| `--timeout` | `2m` | wait for response headers, or for more of a body |
| `--max-duration` | `1h` | stop the whole run after this long |
| `--memory-limit` | `512` | MiB the analysis may retain |
| `--strict` | off | after the output, exit `3` if the report has warnings or incomplete metrics |
| `--config` | | YAML file of defaults, keyed by flag name; the command line wins |

Exit codes: `0` a report was produced, `1` failure, `2` usage error, `3` the
report was produced but has warnings or incomplete metrics and `--strict` was
given. A report can be partial — one metric of twenty timed out, say — and
still exit `0`: check `warnings` and `complete`, or pass `--strict` in CI.
With `--strict` the output is the same, and stderr ends with a line that
counts what made the run fail. Asking for metrics of which none exists is a
failure. Findings do not change the exit code.

## Scale

`make scale` streams five million series through the API source — decoding,
sketching and reporting — and fails above 60 seconds or 1 GiB of peak memory.
On an Apple M-series laptop, in Docker:

```
5000000 series in 14 metrics: 2.04s wall, 89 MiB peak RSS (budget 1m0s, 1024 MiB)
```

The server is an in-process fake that answers instantly, so this measures
the tool, not a backend: against a real server the run takes as long as the
server needs to produce the responses.

## Development

Everything runs in Docker; the host needs only `docker` and `make`.

```sh
make check    # gofmt, vet, golangci-lint, tests with -race
make cover    # coverage with an 80 % floor
make fuzz     # a short pass over every fuzz target
make e2e      # against real Prometheus and VictoriaMetrics containers
make scale    # the five-million-series run
make demo     # the guided tour
```

Design and dependency rationale: [ARCHITECTURE.md](ARCHITECTURE.md).
Every request the tool can send: [docs/API_CALLS.md](docs/API_CALLS.md).
Scope and decisions taken: [PLAN.md](PLAN.md).

## Not yet

Cardinality budgets as code (fail a pull request that adds an unbounded
label), a diff between two reports, a GitHub Action, reading TSDB blocks
directly, and an OpenTelemetry Collector processor are planned and not in
this release.

## License

Apache-2.0. See [LICENSE](LICENSE).
