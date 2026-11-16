# cardinalityd — Phase 1 plan

Status: **Phase 1 delivered, then extended** with `--strict`, metric types,
an OTLP source, Thanos, Mimir and Cortex, and a release pipeline (section 7).
**Phase 2 (cardinality budgets as code: `diff`, `check`, `budget init` and
a GitHub Action) was approved on 2026-11-16 and is implemented**; its plan
and what changed from it are in PLAN-PHASE2.md. The kickoff prompt asked to
stop here for an OK; the owner's instruction for this run was to proceed autonomously,
so every open question below carries the default that was taken. Each
default is cheap to reverse; none of them is baked into the JSON contract
except where stated.

This document is the plan as written before coding, kept for its reasoning.
Where the implementation moved on, section 7 says how; the README,
ARCHITECTURE.md, docs/API_CALLS.md and docs/BUDGET.md describe the tool as
it is.

## 1. Scope

In (Phase 1):

- `cardinalityd analyze --source prom-api|scrape` — per metric: series count,
  labels, distinct values per label, top-K label values by series
  contribution, entropy per label.
- `cardinalityd top` — worst offenders ranked by series and estimated cost.
- `cardinalityd fix <metric>` — suggested relabel/drop config per finding.
- Sources: Prometheus HTTP API (Prometheus, VictoriaMetrics; capabilities are
  probed) and direct scrape of an exposition endpoint (URL, file or stdin).
- Heuristics v1: uuid, hex-id, numeric-id, timestamp, ip-address, pod-suffix,
  path-with-id. Finding = name + confidence + suggested fix.
- Pricing providers: datadog, grafana-cloud, selfhosted, from a versioned data
  file.
- Output: human table, `--format json` (versioned public contract).

Out (not now): diff/budget file, GitHub Action, TSDB block source, serve mode,
web UI, OTel Collector processor, SaaS code, eBPF, per-node agents.

## 2. Facts verified before coding (2026-11-14)

Checked against primary docs **and** live containers
(`prom/prometheus:v3.16.0`, `victoriametrics/victoria-metrics:v1.156.0`).

| Topic | Verified behaviour | Consequence |
|---|---|---|
| Prometheus `GET /api/v1/status/tsdb?limit=N` | default 10, max 10000 (`400 bad_data` above); returns `headStats{numSeries,…}`, `seriesCountByMetricName[]`, … | metric ranking costs one cheap call; never ask for more than 10000 |
| Prometheus `/api/v1/series` | `match[]` required, `start`, `end`, `limit`; truncation is reported as `warnings:["results truncated due to limit"]`; POST form accepted; gzip | per-metric streaming with a hard server-side limit and exact truncation detection |
| VictoriaMetrics `/api/v1/status/buildinfo` | returns a fake `{"version":"2.24.0"}` | build info cannot identify VM; detect by the TSDB-status shape (`totalSeries`, no `headStats`) |
| VictoriaMetrics `/api/v1/status/tsdb` | uses `topN` (ignores `limit`), accepts `match[]`, `focusLabel`, `date`; returns `totalSeries`, `seriesCountByLabelName`, `labelValueCountByLabelName`, `seriesCountByFocusLabelValue` | per-metric label statistics are available server-side |
| VictoriaMetrics `/api/v1/series` | **HTTP 422 once a selector matches more than `-search.maxSeries` (default 30000)**, even with `limit=5` | series streaming cannot analyse the big metrics on a default VM → VM uses the TSDB-status strategy |
| VictoriaMetrics `/api/v1/label/<l>/values?match[]=…&limit=N` | returns N values, not a lexicographic prefix | usable as a value sample for heuristics |
| `prometheus/common/expfmt` v0.74.0 | OpenMetrics decoder rejects `info`/`stateset`; text decoder rejects exemplars | not usable for OpenMetrics |
| `prometheus/prometheus/model/textparse` v0.316.0 | parses Prometheus text, OpenMetrics 1.0 (exemplars, `_created`, info, stateset) and UTF-8 names; 8 modules, ~5 MB | exposition parser of choice |
| `axiomhq/hyperloglog` v0.3.0 | `New14()`, `InsertHash(uint64)`, `Estimate()`, `Merge()`; sparse + dense, LogLog-Beta bias correction | HLL of choice (see Q2) |
| Datadog list price | custom metrics: $5 per 100 per month | `0.05 USD/series/month` |
| Grafana Cloud list price | Pro: from $6.50 per 1k active series | `0.0065 USD/series/month` |

## 3. Architecture

Library-first; `cmd/cardinalityd` only calls `internal/cli`.

```
cmd/cardinalityd        main(): signal context + cli.Execute
internal/cli            cobra commands, flag → config wiring         (specific)
internal/config         Config, defaults, YAML file, validation     (generic)
internal/source         Series, Sink, Source contracts              (generic)
internal/source/scrape  exposition endpoint/file → series           (generic)
internal/source/promapi Prometheus HTTP API → series or summaries   (generic)
internal/analyze        accumulators: exact → HLL + Space-Saving    (specific)
internal/heuristics     value classifiers → findings                (specific)
internal/fix            findings → relabel config suggestions       (specific)
internal/pricing        versioned price data + providers            (generic)
internal/attribution    teams.yaml: label → owner                   (generic)
internal/output         table/JSON primitives, sanitising           (generic)
internal/report         versioned JSON contract, views              (specific)
internal/fixtures       deterministic exposition generator + truth  (test support)
tools/fixturegen        CLI wrapper around internal/fixtures        (dev tool)
```

Data flow: `Source.Stream(ctx, sink)` → `analyze.Analyzer` (a `source.Sink`)
→ `Snapshot` → `report.Build` (heuristics, pricing, attribution) →
`output` (table | JSON).

### Package API sketches

```go
// internal/source — the only contract between backends and consumers.
type Label struct{ Name, Value string }
type Series struct {
    Metric string  // value of __name__
    Labels []Label // sorted by Name; no __name__, no empty values
}
type MetricEnd struct {
    Metric    string
    Truncated bool   // the backend cut this metric's stream short
    Reported  uint64 // series the backend says the metric has; 0 = unknown
}
type ValueCount struct { Value string; Series uint64 }
type LabelSummary struct {
    Name     string
    Series   uint64       // series carrying the label
    Distinct uint64
    Top      []ValueCount // by series, descending
    Sample   []string     // further values for pattern detection
}
type MetricSummary struct { Metric string; Series uint64; Labels []LabelSummary }

// Sink methods are never called concurrently.
type Sink interface {
    Series(Series) error
    EndMetric(MetricEnd) error      // optional signal: no more series for it
    Summary(MetricSummary) error    // server-side aggregate instead of series
}
type Stats struct {
    Backend, BackendVersion string
    TotalSeries uint64   // backend-wide active series; 0 = unknown
    Warnings    []string
}
type Source interface { Stream(ctx context.Context, sink Sink) (Stats, error) }

// internal/analyze
type Options struct {
    ExactLimit int                        // default 100_000 distinct values
    TopK       int                        // default 10
    SampleSize int                        // default 256
    Owner      func(source.Series) string // optional attribution hook
}
func New(Options) *Analyzer               // implements source.Sink
func (*Analyzer) Snapshot() Snapshot

// internal/heuristics
type Input struct { Label string; Distinct uint64; Sample []string }
type Finding struct {
    Heuristic string; Confidence, MatchRatio float64
    Examples []string; Action Action
}
func Evaluate(Input, Options) []Finding

// internal/fix
func Suggest(metric, label string, f heuristics.Finding) Suggestion
func WriteYAML(w io.Writer, s []Suggestion) error

// internal/pricing
func Default() (*Catalog, error)          // embedded data/prices.yaml
func Load(io.Reader) (*Catalog, error)
func (*Catalog) Provider(name string) (Provider, error)
type Provider interface { Name() string; MonthlyUSD(series uint64) float64 }

// internal/attribution
func Load(io.Reader) (*Rules, error)
func (*Rules) Owner(value func(label string) string) string

// internal/report
const SchemaVersion = "1"
func Build(Input) Report
func WriteAnalyze(w io.Writer, r Report) error   // table views
func WriteTop(w io.Writer, r Report) error
```

### Counting model

Per (metric, label):

- **≤ 100k distinct values:** `map[value]series` — exact distinct count, exact
  top-K, exact entropy.
- **> 100k:** the map is drained into HyperLogLog (p=14, ±0.81 %) for the
  distinct count, Space-Saving (≥1024 counters) for top-K, and entropy is
  estimated from the heavy hitters plus a uniform tail. The label is marked
  `exact: false`.
- A bottom-k sample (k=256, by xxhash64) of distinct values feeds the
  heuristics; it is uniform over distinct values and order-independent, which
  keeps golden files stable.

Entropy: Shannon entropy in bits of the series distribution over the label's
values; `entropy_score = bits / log2(series carrying the label)` in [0,1] — 1
means every series has its own value.

Memory is bounded by finalising a metric as soon as the source signals
`EndMetric` (API source: at most `concurrency` metrics in flight).

### Prometheus API source

1. `GET /api/v1/status/buildinfo` — version (informational).
2. `GET /api/v1/status/tsdb?limit=N&topN=N` — backend detection, total series,
   metric ranking. If unavailable, explicit `--metric` is required.
3. Per selected metric, bounded concurrency (default 4):
   - **series strategy** (Prometheus): `POST /api/v1/series` with
     `match[]={__name__="<m>"}`, `start`, `end`, `limit=<max+1>`; streamed
     decode; truncation → `complete: false`.
   - **summary strategy** (VictoriaMetrics): `GET /api/v1/status/tsdb` with
     `match[]`, then one `focusLabel` call per multi-valued label, plus a
     `label/<l>/values?limit=` sample for labels with more values than top-N.

Guard rails: every query carries a metric-name equality matcher, a time window
and a server-side limit; per-request timeout; global concurrency cap; same-host
redirects only; credentials never logged or written to output. Every call is
documented in `docs/API_CALLS.md`.

### Dependencies (each justified in ARCHITECTURE.md)

`prometheus/prometheus` (textparse only), `axiomhq/hyperloglog`,
`cespare/xxhash/v2`, `spf13/cobra`, `go.yaml.in/yaml/v3`; test-only:
`santhosh-tekuri/jsonschema/v6`. No CGO in the shipped binary, no database.

## 4. Milestones

| # | Milestone | Exit criterion |
|---|---|---|
| M0 | Scaffold: module, Docker-wrapped Makefile, lint, CI, licence | `make check` green on an empty tree |
| M1 | Vertical slice: scrape → analyze → table/JSON | golden tests pass against generated fixtures |
| M2 | Heuristics + `fix` | one exploding-label fixture per heuristic is flagged; healthy fixtures are not |
| M3 | Pricing + `top` | costs match hand-computed values; data file versioned |
| M4 | `prom-api` source | fake-server tests for both strategies; `docs/API_CALLS.md` complete |
| M5 | Attribution + config file | teams.yaml drives per-team series counts |
| M6 | Hardening | review loop (Go, security, silent failures) clean; fuzz targets; 5M-series scale run recorded; e2e against real Prometheus + VictoriaMetrics |
| M7 | README quickstart + demo | `make demo` works from a clean checkout |

## 5. Test strategy

- **Unit, table-driven** per package; `-race` always.
- **Property tests** in `analyze`: sketch path vs brute force on random
  streams (distinct within HLL error bound, top-K heavy hitters present,
  entropy within tolerance); exact path must equal brute force exactly.
- **Fixtures:** `internal/fixtures` generates exposition text from a seed and
  returns the ground truth (series per metric, distinct per label). One
  exploding-label metric per heuristic plus healthy controls.
- **Golden files** for table and JSON output of `analyze`, `top`, `fix`
  (`-update` flag). JSON goldens are validated against
  `schema/report.v1.schema.json`.
- **Fake backends** (`httptest`) replaying responses captured from real
  Prometheus/VictoriaMetrics, including error shapes (VM 422, truncation
  warning, 400 on limit).
- **Fuzz targets:** heuristics classifiers, scrape parser wrapper, API JSON
  stream decoder.
- **e2e** (`make e2e`): docker-compose Prometheus + VictoriaMetrics + fixture
  target; asserts the binary's JSON against the fixture truth.
- **Scale** (`make scale`): fake API serving 5M series; records wall time and
  peak RSS against the 60 s / 1 GB targets.
- Everything runs in Docker through `make`; `make check` = fmt-check, vet,
  lint, `test -race`.

## 6. Open questions (defaults taken)

| # | Question | Default taken |
|---|---|---|
| Q1 | Stop for plan approval? | Proceeded (owner asked for an autonomous run). |
| Q2 | "HyperLogLog++" literally? | `axiomhq/hyperloglog`: HLL++-style sparse/dense layout with LogLog-Beta bias correction instead of HLL++'s empirical tables. Maintained, pure Go, same error class. A strict HLL++ implementation would mean an unmaintained library. |
| Q3 | How should VictoriaMetrics be analysed, given the 30k `/api/v1/series` cap? | Server-side TSDB-status strategy; distinct counts and top values are exact, entropy is an estimate when a label has more values than top-N. |
| Q4 | Default pricing provider? | `selfhosted` (vendor-neutral). `--pricing datadog|grafana-cloud` to switch. Estimates are marginal list price, no allotments or discounts. |
| Q5 | Default number of metrics analysed via API? | Top 20 by series (`--limit`, `0` = all the backend lists, max 10000). Keeps the default run to ~22 requests. |
| Q6 | Per-metric series cap? | `--max-series-per-metric=1000000`; above it the metric is reported `complete: false`. |
| Q7 | Labels exempt from heuristics? | `le`, `quantile`, `instance`, `job` (`--ignore-label` replaces the list). |
| Q8 | Attribution with the summary strategy? | Not available (no per-series labels); a warning is emitted. |
| Q9 | Metric type in the report? | Omitted in v1 (needs an extra metadata call on the API path). |
| Q10 | `fix` output honesty | Dropping or normalising a label at scrape time merges series, and Prometheus does not aggregate merged samples. Suggestions therefore lead with the instrumentation fix and mark label-level relabeling as conditional. |

## 7. What changed during implementation

Decisions that differ from the sketches above, each forced by a measurement
or a review finding:

- **Sketch sizes.** Space-Saving has 16,384 counters and the bottom-k sample
  4,096 counted values, not 1,024 and 256. The entropy formula sketched in
  section 3 was off by up to 13 % at five million series; the estimator that
  replaced it measured within 0.72 %.
- **Heuristic gates.** Shape alone flagged `cluster_id` on every metric and
  `revision` on every `*_build_info`. A label is now skipped when it has one
  value, when it is a grouping dimension (under 100 values, each spanning 100
  or more series), or on an `_info` metric with under 100 values; numeric
  labels need an ID-like name with sparse values, or 1,000 distinct values;
  confidence grows with the number of values seen.
- **VictoriaMetrics calls.** One status call per metric usually suffices: the
  response's label/value pairs already hold the distribution of every
  low-cardinality label. `focusLabel` is used only for the labels they do
  not cover.
- **`--limit`.** It bounds the analysis for the API source only. A scrape is
  always analysed in full and `--limit` shortens the view, so findings are
  never cut along with the table. With `--metric`, every named metric is
  shown unless `--limit` is given, which then shortens the view.
- **Exactness.** One `exact` flag became `distinct_values_exact` and
  `distribution_exact`: VictoriaMetrics reports exact counts with a partial
  distribution.
- **Failure visibility.** A metric that is cut, or that fails while the
  backend had listed its size, stays in the report as `complete: false`; a
  failure without a known size, a listed metric with no active series, the
  10,000-metric cap, ignored flags and requested metrics that do not exist
  are all reported as warnings.
- **Bounds added.** `--memory-limit`, `--max-duration`, abbreviation of
  label values over 256 bytes, de-duplication of repeated series in an
  exposition, and a timeout that measures stalls rather than total body
  time.
- **Q9 (metric type), resolved.** A metric's `type` is in the report (an
  added field, so `schema_version` stays 1): from the `# TYPE` lines on a
  scrape (at most 100,000 families, then a warning), from one
  `/api/v1/metadata?limit=10000` call on the API, from the data kind in
  OTLP. Families resolve to series names by the OpenMetrics suffixes. On the
  API a family's type counts only when all its entries agree, which is why
  `limit_per_metric` is not sent, and a response of 10,000 or more families,
  possibly an unstable subset, yields no types. Types are informational: a
  failed metadata call leaves them out without a warning.
- **`--strict` and exit code 3.** A partial report still exits 0, as
  before; with `--strict` one that has warnings or incomplete metrics exits
  3 after the unchanged output, and stderr ends with a line counting why.
  Failures (1) and usage errors (2) keep their codes.
- **OTLP source.** `--source otlp` reads the OTLP JSON file format, one
  `ExportMetricsServiceRequest` per line as the Collector's file exporter
  writes it; a file reader, not the Collector processor section 1 leaves
  out. A series is a distinct label set of a metric after the data point's,
  the resource's and the scope's labels are merged; resource and scope
  labels are counted but not flagged by default (`Stats.ResourceLabels`);
  findings keep their recommendation but carry no relabel options, and
  `fix` refuses the source. The input is read token by token by a scanner
  of the package's own, so no dependency was added and a document may be of
  any size; what is held is bounded per element (names at 1,024 bytes,
  attributes at 256 KiB, attribute lists at 1 MiB and 512 or 256 entries).
  The distinct series are capped at half of `--memory-limit` / 48 bytes,
  with de-duplication hashes seeded per run. Checked
  against files written by `otel/opentelemetry-collector-contrib:0.165.0`.
- **Thanos, Mimir and Cortex, and the no-ranking rule.** Verified against
  Thanos 0.42.5, Grafana Mimir 3.2.5 and Cortex 1.21.1. Detection also reads
  build info (Mimir's `application`, Thanos' 0.x version). Thanos Query goes
  through the series strategy with `partial_response=false`; Mimir is ranked
  by its cardinality API (at most 500 metrics) and analysed from server-side
  summaries, so ownership does not apply there either (Q8). A backend that
  cannot rank metrics (Cortex, Mimir without the cardinality API) refuses
  the default `--limit 20` rather than scanning every metric: `--metric` or
  `--limit 0` is the user's choice. Where a ranking exists, Q5's default run
  is 23 requests with the metadata call.
- **Review round after Thanos, Mimir and Cortex.** Discovery that selects
  no metric is a warning, not a silent empty report, and a backend that
  gives no HTTP response is an error even with `--metric`. A server-side
  summary that leaves out some of a metric's labels
  (`source.MetricSummary.Partial`) makes the metric `complete: false`.
  Metric names over 1,024 bytes, which the analysis refuses, are skipped
  from a backend's list with one counted warning and refused as `--metric`.
  Every API response decoded whole has its own read limit, sized from the
  list entries its request allows, instead of one 64 MiB limit for all, and
  a Mimir label values request asks for at most 10,000 values. With
  `--source otlp`, `--memory-limit` is split: half for the analysis, half
  for the source's set of distinct series.
- **`fix` and shared config files.** `fix` takes no flag that leaves its
  output unchanged: not `--pricing`, `--prices` or `--teams`, nor
  `--format`, `--limit` and `--metric`. A `--config` file shared with
  `analyze` and `top` may still carry those keys; `fix` skips them, and only
  a key no command takes is an error.
- **Release pipeline.** A `vX.Y.Z` tag on `main` runs `make check`, builds
  byte-reproducible archives for linux and darwin (amd64, arm64) and
  windows/amd64 with checksums (`make dist`; the stamped commit hashes have
  a fixed 12 digits, so the archives of a commit do not change as the
  repository grows), pushes a multi-platform
  distroless image to ghcr.io (`make image`) and creates the GitHub release.
  It refuses a tag that is not on `main` and will not overwrite a release.
- **Phase 2: budgets as code.** Section 1 left a diff, a budget file and a
  GitHub Action out of Phase 1; PLAN-PHASE2.md planned them and they are
  implemented, not yet released (v0.2.0 will be the first release with
  them). `diff` compares two reports, `check` judges a report against a
  budget file and exits 4 when it is violated, `budget init` writes a
  starter budget, and two composite actions install the binary and run the
  check (docs/BUDGET.md). What it changed in Phase 1's parts:
  `report.Read` reads a report back within fixed limits (64 MiB, 8 MiB per
  top-level element, 5,000,000 array elements); the report gained
  `summary.total_estimated_monthly_cost_usd` within schema version 1; every
  text output, including `fix`'s YAML, neutralises what the GitHub Actions
  runner would read as a workflow command; the ownership file's pattern
  matcher moved to `internal/glob` and the strict YAML decoding of the
  ownership and price files to `internal/strictyaml`, so a `--prices` file
  now refuses YAML aliases as an ownership file does; and the fixture
  generator gained `-mutate`. No dependency was added.
