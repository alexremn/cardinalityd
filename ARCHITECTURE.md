# Architecture

cardinalityd is a library with a thin command on top. Everything that
decides something lives in an importable package under `internal/`;
`cmd/cardinalityd` only connects the process to `internal/cli`.

## Data flow

```
 exposition endpoint ─┐                                   ┌─ table
 file / stdin ────────┤ source.Source ─▶ analyze.Analyzer │
 Prometheus API ──────┤   (Stream)        (source.Sink)   │
 (Prometheus, Thanos, │                        │          │
  VictoriaMetrics,    │                        │          │
  Mimir, Cortex)      │                        │          │
 OTLP JSON file ──────┘                        │          │
                                               ▼          │
                                        analyze.Snapshot  │
                                               │          │
        heuristics ─┐                          ▼          │
        fix ────────┼────────────────▶ report.Build ──────┼─ JSON (schema v1)
        pricing ────┤                                     │
        attribution ┘                                     └─ relabel YAML
```

A source pushes series into a sink and knows nothing about analysis. The
analyzer is a sink and knows nothing about HTTP. What a source knows about
the run as a whole — the backend, its total, warnings, each metric's
declared type, and which labels describe the producer of a series rather
than what it measures (`ResourceLabels`) — it returns as `source.Stats`
when the stream ends.
`report.Build` is a pure function from a snapshot to the public document;
the table views and the `fix` output are renderings of that document.

## Packages

| Package | Role | Kind |
|---|---|---|
| `internal/source` | `Series`, `Sink`, `Source`, `Stats`: the contract between backends and consumers; `TypeOf` resolves a series name to its family's declared type | generic |
| `internal/source/scrape` | reads one exposition from a URL, file or stdin | generic |
| `internal/source/promapi` | reads a Prometheus-compatible HTTP API within fixed bounds | generic |
| `internal/source/otlp` | reads OpenTelemetry metrics in the OTLP JSON file format from a file or stdin | generic |
| `internal/analyze` | per-label accumulators: exact counts, then HyperLogLog + Space-Saving | specific |
| `internal/heuristics` | classifies label values, produces findings | specific |
| `internal/fix` | turns a finding into advice and `metric_relabel_configs` | specific |
| `internal/pricing` | versioned price data, cost providers | generic |
| `internal/attribution` | ordered rules mapping key/value pairs to an owner | generic |
| `internal/config` | flag defaults from a file; hardened HTTP client | generic |
| `internal/output` | tables, JSON, terminal-safe text | generic |
| `internal/report` | the JSON contract and its human views | specific |
| `internal/cli` | cobra commands; wiring only | specific |
| `internal/fixtures` | deterministic expositions with known cardinality | test support |
| `tools/fixturegen` | command-line wrapper around `internal/fixtures` | dev tool |

The generic packages carry no cardinality vocabulary and do not import the
specific ones, so a sibling tool can take them as they are. They are not
extracted into a shared module yet: one consumer is not enough to know where
the seams belong.

## Counting

Per (metric, label) the analyzer keeps a `map[value]series` until it holds
more than `--exact-limit` (100,000) distinct values. Up to there every number
is exact. Past it, the map is drained into three bounded structures and
dropped:

- **HyperLogLog**, 2^14 registers (16 KiB, ±0.81 % standard error) for the
  distinct count;
- **Space-Saving** with 16,384 counters for the top values. A reported count
  can overestimate by at most `series / 16384`; every value above that level
  is guaranteed to be monitored;
- a **bottom-k sample** (the 4,096 values with the smallest hash) that keeps
  an exact count per sampled value. A value enters the sample at its first
  occurrence or never, so the sample is uniform over distinct values, its
  counts are exact, and it does not depend on arrival order. Its first 256
  values feed the heuristics.

Together they cost about 2 MiB per sketched label.

Entropy is Shannon entropy in bits of how a label's values split the series
that carry it. `entropy_score` divides it by `log2(series)`: 1 means every
series has its own value (an identifier), 0 means one value everywhere. In
sketch mode the label is marked `distinct_values_exact: false` and
`distribution_exact: false`, and entropy is estimated in two parts: values whose guaranteed Space-Saving count is above the detection
level are counted as measured, and everything else is extrapolated from the
counted sample. Against exact entropy on uniform, Zipf (s = 1.01–1.3) and
two-tier distributions of up to five million series, the estimate was within
0.72 %. A regression test holds each measured case to its own result plus a
margin: five cases of up to one million series on every `make check`, all
38, including the five-million ones, on demand
(`CARDINALITYD_ENTROPY_FULL=1`).

Memory is kept low by finishing a metric as soon as its source says the
stream is over, so the API source holds accumulators for at most
`--concurrency` metrics at a time. It is bounded by an estimate the analyzer
keeps of everything it retains: past `--memory-limit` the run stops with an
error instead of being killed by the system. The estimate is calibrated
against measured heap growth in tests (within 0.93–1.43× on the shapes
tried). Label values longer than 256 bytes are counted under a 200-byte
prefix plus a hash of the whole value, so one label of SQL texts cannot hold
hundreds of megabytes.

## Backends

`promapi` sends a fixed, documented set of requests — see
[docs/API_CALLS.md](docs/API_CALLS.md) — and supports Prometheus, Thanos
Query, VictoriaMetrics, Grafana Mimir and Cortex.

It probes the backend with the two calls it always sends — build info, then
the global TSDB status — and with what their answers call for. Build info
names Grafana Mimir (`application`) and, together with a TSDB status in
Prometheus' shape, Thanos Query (a 0.x version); VictoriaMetrics, which
reports a made-up Prometheus version there, is known by the shape of its
TSDB status. The TSDB status ranks metrics on Prometheus, Thanos Query and
VictoriaMetrics; a response with `warnings` is a failure, since Thanos
Query reports a failing store that way next to zeroed numbers. Mimir is
ranked by one call to its cardinality API (`label_values` for `__name__`),
at most 500 metrics. A backend that answers 404 to the TSDB status, and
Mimir without the cardinality API, cannot rank: with named metrics they get
the series strategy, with `Limit == 0` a names list followed by the series
strategy for every name, and any other limit is an error, so a default run
never turns into a scan of every metric unasked.

Three per-metric strategies run in the same bounded worker pool:

- **Series** (Prometheus, Thanos Query, Cortex, Mimir without the
  cardinality API): one `POST /api/v1/series` per metric, with a metric-name
  equality matcher, a time window, a server-side limit and
  `partial_response=false` for Thanos, decoded as a stream.
- **VictoriaMetrics summary**: `/api/v1/series` fails with HTTP 422 for any
  metric above `-search.maxSeries` (30,000 by default), which is exactly the
  metrics worth analysing, so the tool asks VictoriaMetrics for its own
  per-metric aggregates (`/api/v1/status/tsdb` with `match[]` and
  `focusLabel`).
- **Mimir summary**: `cardinality/label_names`, then
  `cardinality/label_values` with at most 100 label names per request.

Both summaries add a bounded label values sample and deliver a
`source.MetricSummary`. Distinct counts and top values are exact; entropy
is an estimate when a label has more values than were returned, and
ownership rules cannot be applied because no series are seen. A failed
metric that the ranking listed with a count ends as truncated with that
count, so it keeps its place.

The metadata call (`/api/v1/metadata?limit=10000`) is decoded as a stream
that keeps only the families a selected metric's type can come from, so
its memory is bounded by the number of selected metrics; a response listing
10,000 or more families may be an unstable subset, so it yields no types at
all.

`otlp` reads what the Collector's file exporter writes: a stream of
`ExportMetricsServiceRequest` documents, one per export. It decodes one
document at a time and delivers a series per distinct combination of metric
name, resource attributes, scope and data point attributes; every export of
a cumulative stream repeats its series, and a hash set delivers each once.
Labels merge the three levels (the data point wins a collision, then the
resource, then the scope as `otel.scope.name`/`otel.scope.version`), and
typed attribute values are written as the OpenTelemetry specification
prescribes for protocols without them. The labels that came from a resource
or a scope go back in `Stats.ResourceLabels`; the CLI adds them to the
default ignore list, so they are counted but not flagged unless the user
sets `--ignore-label`. Relabel rules would name the wrong things for this
data, so `report.Input.NoRelabel` leaves every finding's options empty and
`fix` refuses the source.

Metric types come from the `# TYPE` lines of a scrape (at most 100,000
families) and, on every backend, from the metadata call before the
per-metric calls. Both list
families, so `source.TypeOf` maps a series name such as `x_bucket` to the
family `x` when `x`'s type produces that suffix. The types are
informational: a failed metadata call leaves them out without a warning.
In OTLP the type is the data kind: a monotonic sum is a counter, any other
sum a gauge, both histogram kinds a histogram.

## Trust boundaries

Everything read from a network endpoint or a file is untrusted.

- Response and file sizes are capped; exceeding a cap is an error, never a
  silent truncation that would produce wrong counts. What the analysis
  retains is capped too (`--memory-limit`), and the whole run by
  `--max-duration`.
- A partial result is never presented as complete: a metric that was cut,
  or that failed while the backend had listed its size, stays in the report
  marked `complete: false`; a failure without a known size is a warning;
  estimates carry their own flags; and everything else that makes a report
  less than it looks is listed under `warnings`.
- An OTLP file is untrusted like a response. One document may be at most
  64 MiB, a cap on how much is decoded at once rather than on the file,
  which may be endless stdin. Decoding a document near the cap peaks at
  about four times its size (237 MiB measured for 63 MiB); decoding token by
  token is the way past that ceiling. What does grow with the input, the
  set that delivers every series once, is capped at `--memory-limit`
  divided by its measured cost per series (`otlp.BytesPerSeries`, 40 bytes;
  38.2 measured with Go 1.27). Documents are decoded on a goroutine
  of their own, so a stalled pipe cannot outlast `--max-duration`; the
  context is also checked every 4,096 data points. Input that is not OTLP
  JSON, such as binary protobuf or a compressed file, fails with an error
  that says what was expected and does not repeat the input; names quoted in
  errors are bounded and escaped.
- Label values and server messages are sanitised before they reach a
  terminal (escape sequences, bidi overrides). JSON output escapes every
  non-printable character, including the ones the encoder leaves raw.
- Generated relabel configuration is serialised by a YAML encoder; metric and
  label names are regex- and `$`-escaped, and invisible characters are
  written as escapes. Tests execute the generated rules with Prometheus' own
  relabel code.
- The credential options read from files or the environment, not from flag
  values. (User information in `--target` and an `Authorization` given with
  `--header` do work, and are then visible on the command line.) The HTTP
  client refuses redirects to another host or scheme, so credentials cannot
  be forwarded. Targets are stored and printed without user information or
  query string, including targets that fail to parse.

## Dependencies

No CGO, no database. Every direct dependency and why it is here:

| Dependency | Used for | Why not something smaller |
|---|---|---|
| `github.com/prometheus/prometheus` (`model/textparse`, `model/labels`) | parsing exposition formats | It is the parser Prometheus scrapes with, so the tool counts what Prometheus would ingest: text format, OpenMetrics 1.0 with exemplars, `_created`, info and stateset types, UTF-8 names. `prometheus/common/expfmt` was tried first and rejects valid OpenMetrics (info/stateset types, exemplars). Two packages are imported; with what they pull in, eight packages of the module are linked and the binary grows by about 5 MB. Tests also use `model/relabel` to prove the generated rules. |
| `github.com/prometheus/common` (`model`) | the validation Prometheus applies to a scraped series (names, UTF-8), and validating generated relabel rules in tests | Already required by the parser; using the same rules is the point. |
| `github.com/axiomhq/hyperloglog` | distinct-count sketch | Maintained, pure Go, sparse and dense representations, mergeable. It uses LogLog-Beta bias correction instead of the empirical tables of the HyperLogLog++ paper; the error class is the same. Writing a sketch by hand would mean owning its accuracy tests. |
| `github.com/cespare/xxhash/v2` | hashing values for the sketch and the sample | Fast, allocation-free, stable across platforms and releases — required for reproducible samples. `hash/maphash` is seeded per process. Already in the graph through Prometheus. |
| `github.com/spf13/cobra` (+ `pflag`) | commands, flags, help | Three subcommands with ~25 shared flags, usage errors and help text; the standard library's `flag` has no subcommands. |
| `go.yaml.in/yaml/v3` | price data, ownership rules, flag-default files, relabel output | The maintained successor of `gopkg.in/yaml.v3`; strict decoding and a real encoder (relabel rules are never built by string concatenation). |
| `github.com/santhosh-tekuri/jsonschema/v6` | **tests only**: validating output against the published schema | Keeps the schema file honest. Not linked into the binary. |

Indirect dependencies come from the packages above; `go.mod` lists them.

The OTLP source added none. Its decoder is the standard library's
`encoding/json` on structs that hold only the fields that identify a series
(resource and data point attributes, scope name and version, metric name,
data kind, `isMonotonic`); everything else is skipped, as OTLP JSON requires
of a receiver. The official types — `go.opentelemetry.io/proto/otlp` with
`protojson`, or the Collector's `pdata` — would bring the protobuf runtime
and decode every value, timestamp and exemplar only to discard them. The
parts of the ProtoJSON mapping that matter here are small and tested: int64
as a string or a number, NaN and the infinities as strings, bytes as
base64.

## Testing

- Unit tests are table-driven and run with `-race`.
- `analyze` is checked against a brute-force oracle on random streams, in
  exact and in sketch mode.
- `internal/fixtures` generates expositions from a seed and returns the
  ground truth; one metric explodes per heuristic and the controls must stay
  clean. CLI tests assert the report against that truth.
- Golden files cover the table, JSON and YAML outputs. JSON goldens are
  validated against `schema/report.v1.schema.json`.
- Fake backends replay responses captured from real Prometheus,
  VictoriaMetrics, Thanos Query, Grafana Mimir and Cortex servers, including
  their error shapes. The OTLP source is
  tested on two exports captured from a real Collector
  (`otel/opentelemetry-collector-contrib:0.165.0`, `demo/otelcol.yaml`)
  that scraped the fixture: its counters and gauges must match the
  fixture's truth.
- Fuzz targets cover the parsers and classifiers (`make fuzz`).
- `make e2e` runs the tool against real Prometheus, VictoriaMetrics, Thanos
  Query (over a sidecar), Grafana Mimir (one tenant with the cardinality API,
  one without) and Cortex, fed with a generated fixture, and against the file
  a real OpenTelemetry Collector wrote while scraping it.
- `make scale` streams five million series through the API source and
  records wall time and peak memory.
