# Architecture

cardinalityd is a library with a thin command on top. Everything that
decides something lives in an importable package under `internal/`;
`cmd/cardinalityd` only connects the process to `internal/cli`.

## Data flow

```
 exposition endpoint ─┐                                   ┌─ table
 file / stdin ────────┤ source.Source ─▶ analyze.Analyzer │
 Prometheus API ──────┤   (Stream)        (source.Sink)   │
 VictoriaMetrics API ─┘                        │          │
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
the run as a whole — the backend, its total, warnings, and each metric's
declared type — it returns as `source.Stats` when the stream ends.
`report.Build` is a pure function from a snapshot to the public document;
the table views and the `fix` output are renderings of that document.

## Packages

| Package | Role | Kind |
|---|---|---|
| `internal/source` | `Series`, `Sink`, `Source`, `Stats`: the contract between backends and consumers; `TypeOf` resolves a series name to its family's declared type | generic |
| `internal/source/scrape` | reads one exposition from a URL, file or stdin | generic |
| `internal/source/promapi` | reads a Prometheus-compatible HTTP API within fixed bounds | generic |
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
[docs/API_CALLS.md](docs/API_CALLS.md). It identifies the backend from the
shape of the TSDB-status response, not from build information
(VictoriaMetrics reports a made-up Prometheus version there).

- **Prometheus**: one `POST /api/v1/series` per metric, with a metric-name
  equality matcher, a time window and a server-side limit, decoded as a
  stream.
- **VictoriaMetrics**: `/api/v1/series` fails with HTTP 422 for any metric
  above `-search.maxSeries` (30,000 by default), which is exactly the metrics
  worth analysing. The tool therefore asks VictoriaMetrics for its own
  per-metric aggregates (`/api/v1/status/tsdb` with `match[]` and
  `focusLabel`). Distinct counts and top values are exact; entropy is an
  estimate when a label has more values than were returned, and ownership
  rules cannot be applied because no series are seen.

Metric types come from the `# TYPE` lines of a scrape and, on both backends,
from one `/api/v1/metadata` call before the per-metric calls. Both list
families, so `source.TypeOf` maps a series name such as `x_bucket` to the
family `x` when `x`'s type produces that suffix. The types are
informational: a failed metadata call leaves them out without a warning.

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

## Testing

- Unit tests are table-driven and run with `-race`.
- `analyze` is checked against a brute-force oracle on random streams, in
  exact and in sketch mode.
- `internal/fixtures` generates expositions from a seed and returns the
  ground truth; one metric explodes per heuristic and the controls must stay
  clean. CLI tests assert the report against that truth.
- Golden files cover the table, JSON and YAML outputs. JSON goldens are
  validated against `schema/report.v1.schema.json`.
- Fake backends replay responses captured from real Prometheus and
  VictoriaMetrics servers, including their error shapes.
- Fuzz targets cover the parsers and classifiers (`make fuzz`).
- `make e2e` runs the tool against real Prometheus and VictoriaMetrics
  containers holding a generated fixture.
- `make scale` streams five million series through the API source and
  records wall time and peak memory.
