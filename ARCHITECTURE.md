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

### From files to an exit code: `check`

```
 budget file ── budget.Load ──────────────┐
                                          ▼
 report  ─┬─ report.Read ──────▶ budget.Evaluate ─▶ budget.Result ─┬─ table     budget.WriteTable
 baseline ┘                        │                               ├─ Markdown  budget.WriteMarkdown
                                   └─ diff.Compare                 ├─ github    budget.WriteGitHub
                                      (baseline rules)             └─ JSON      output.WriteJSON (check v1)
                                                                          │
                                                       summary.denied, incomplete, warnings ─▶ exit code
```

`diff`, `check` and `budget init` start from the JSON document that
`analyze` writes, not from a source, and read only local files and stdin.
`check` validates its flags, then loads the budget: `budget.Load` caps the
file at 8 MiB, checks on the parsed YAML node tree first a supported
`version`, then that there is no null, alias, merge key or explicit tag
and no mapping or list over its size limit, decodes it strictly into typed
scalars that record whether they were set, and compiles the rules, with
the literal `match` patterns in a map and the wildcards in file order. A budget that switches on a rule
relative to a baseline, without `--baseline` or `--no-baseline`, stops
here as a usage error, before any report is read. `report.Read` reads the
report and the baseline. `budget.Evaluate` first refuses inputs that cannot
be judged (an empty report or baseline, different source types, a
baseline without a metric of the report, a pricing mismatch with a cost
cap, owners without owners in the report), then judges
every metric of the report against its rule, the findings, the baseline
rules through `diff.Compare`, the growth, the totals and the owners. Each
violation is waived and counted as it is found, and kept in a bounded heap
that holds the first 10,000 in result order (`maxListedViolations`; the
same for incomplete entries, `maxListedIncomplete`), so memory does not
grow with the number of violations. Finally it adds the coverage entry and
sorts what it kept.
It is deterministic for a given input and makes no call. The CLI writes
the result in the chosen format, then exits with 4 when `summary.denied`
is above 0, else with 3 under `--strict` when `summary.incomplete` is above
0 or `warnings` is not empty, else with 0.

`diff` is `diff.Compare` of two reports and one of its renderers. `budget
init` is `budget.Init`, which builds the starter budget as a YAML node
tree, encodes it, escapes it with `output.EscapeYAML`, and loads what it
wrote with `budget.Load` before printing it, so its output always loads.

## Packages

| Package | Role | Kind |
|---|---|---|
| `internal/source` | `Series`, `Sink`, `Source`, `Stats`: the contract between backends and consumers; `TypeOf` resolves a series name to its family's declared type, `TypeFamilies` names the families it reads | generic |
| `internal/source/scrape` | reads one exposition from a URL, file or stdin | generic |
| `internal/source/promapi` | reads a Prometheus-compatible HTTP API within fixed bounds | generic |
| `internal/source/otlp` | reads OpenTelemetry metrics in the OTLP JSON file format from a file or stdin | generic |
| `internal/analyze` | per-label accumulators: exact counts, then HyperLogLog + Space-Saving | specific |
| `internal/heuristics` | classifies label values, produces findings | specific |
| `internal/fix` | turns a finding into advice and `metric_relabel_configs` | specific |
| `internal/pricing` | versioned price data, cost providers | generic |
| `internal/attribution` | ordered rules mapping key/value pairs to an owner; its pattern matcher moved to `internal/glob` and its strict YAML decoding to `internal/strictyaml` | generic |
| `internal/glob` | the `*` patterns of the ownership and the budget file; `IsLiteral` tells a pattern without `*` | generic |
| `internal/strictyaml` | decoding of user-written YAML: one document, no aliases, no unknown keys, decoding errors in the terms of the file rather than of Go types; used by attribution, pricing and budget | generic |
| `internal/config` | flag defaults from a file; hardened HTTP client | generic |
| `internal/output` | tables, JSON, Markdown code spans, text safe for a terminal and a CI log; `short.go` holds the helpers the views share (`MaxNameRunes`, `Short`, `Quote`, `FirstRows`, `NotShown`, `MarkdownShortCode`, `MarkdownShortCell`), `yaml.go` the escaping of the YAML that `fix` and `budget init` write (`EscapeYAML`, `YAMLNeedsDoubleQuotes`) | generic |
| `internal/report` | the JSON contract and its human views; `Read` reads a report back, bounded; `Source.Describe` names a source in one line | specific |
| `internal/diff` | compares two reports; the diff contract and its table and Markdown views | specific |
| `internal/budget` | the budget file, `Evaluate`, the check contract (`Result`, with `FileRef` for the budget file and `ReportRef` for each report) and its table, Markdown and GitHub views, starter budgets (`Init`) | specific |
| `internal/cli` | cobra commands; wiring only | specific |
| `internal/buildinfo` | the version, commit and date stamped in at build time | generic |
| `internal/fixtures` | deterministic expositions with known cardinality; `Spec.Mutate` adds one exploding label per heuristic | test support |
| `tools/fixturegen` | command-line wrapper around `internal/fixtures` (`-mutate`) | dev tool |

The GitHub Action is not Go: `action.yml` and `setup/action.yml` are
composite actions that call the bash scripts in `action/` (`install.sh`,
`check.sh`, `comment.sh`), which run the released binary.

The generic packages carry no cardinality vocabulary and do not import the
specific ones, so a sibling tool can take them as they are. They are not
extracted into a shared module yet: one consumer is not enough to know where
the seams belong.

## Public contracts

| Contract | Written by | Version field | Schema or reference |
|---|---|---|---|
| Report | `analyze` and `top` with `--format json` | `schema_version: "1"`, no `kind` | [schema/report.v1.schema.json](schema/report.v1.schema.json) |
| Diff result | `diff --format json` | `schema_version: "1"`, `kind: "diff"` | [schema/diff.v1.schema.json](schema/diff.v1.schema.json) |
| Check result | `check --format json` | `schema_version: "1"`, `kind: "check"` | [schema/check.v1.schema.json](schema/check.v1.schema.json) |
| Budget file | people, or `budget init` | `version: 1` | [docs/BUDGET.md](docs/BUDGET.md) |

The three JSON documents change the same way: a field may be added within
version 1, and a reader ignores the ones it does not know; removing,
renaming or retyping one changes the version. Each schema is exact for the
release that ships it (`additionalProperties: false`), so a document is
validated against the schema of the release that wrote it. The report
gained `summary.total_estimated_monthly_cost_usd` this way. It is not
required: a report written before the field existed (v0.1.0) lacks it, and
a reader then has only the cost of the analysed series,
`estimated_monthly_cost_usd`. `check` falls back to that cost for a total
cost cap, and warns when such a report also analysed only part of its
series. The `kind` lets `report.Read` refuse a diff or check result by
name rather than fail on its shape.

The budget file is read strictly instead: this release refuses any
`version` but 1 and any key it does not know, so a file written for a later
release fails with an error rather than being judged by part of its rules.
A new optional key can therefore be added within version 1 only in the
sense that older releases refuse a file that uses it; removing a key, or
changing what one means, needs a new version.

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
against measured heap growth in tests: seven shapes of retained state, each
held to 0.7–2× of what it measures. On the last runs the six shapes of live
accumulators came out at 0.92–1.12× and the one of many finished metrics at
1.43×, an overestimate. Label values longer than 256 bytes are counted
under a 200-byte prefix plus a hash of the whole value, so one label of SQL
texts cannot hold hundreds of megabytes.

## Backends

`promapi` sends a fixed, documented set of requests — see
[docs/API_CALLS.md](docs/API_CALLS.md) — and supports Prometheus, Thanos
Query, VictoriaMetrics, Grafana Mimir and Cortex.

It probes the backend with the two calls it always sends — build info, then
the global TSDB status — and with what their answers call for. Build info
names Grafana Mimir (`application`) and, together with a TSDB status in
Prometheus' shape, Thanos Query (a 0.x version; without a version the
backend stays unnamed rather than guessed); VictoriaMetrics, which
reports a made-up Prometheus version there, is known by the shape of its
TSDB status. The TSDB status ranks metrics on Prometheus, Thanos Query and
VictoriaMetrics; a response with `warnings` is a failure, since Thanos
Query reports a failing store that way next to zeroed numbers. Mimir is
ranked by one call to its cardinality API (`label_values` for `__name__`),
at most 500 metrics. A backend that answers 404 to the TSDB status, and
Mimir without the cardinality API, cannot rank: with named metrics they get
the series strategy, with `Limit == 0` a names list followed by the series
strategy for every name, and any other limit is an error, so a default run
never turns into a scan of every metric unasked. A request that gets no HTTP
response stops discovery with "cannot reach the backend". Names from a
ranking or list that the analysis would refuse (over 1,024 bytes) are
skipped before any request, with one counted warning, and an empty
selection is a warning, never a silent empty report.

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
  `cardinality/label_values` with at most 100 label names per request, and
  fewer when the top list per label is longer, so that one request asks for
  at most 10,000 values.

Both summaries add a bounded label values sample and deliver a
`source.MetricSummary`. Distinct counts and top values are exact; entropy
is an estimate when a label has more values than were returned, and
ownership rules cannot be applied because no series are seen. A summary
that leaves out some of the metric's labels is marked `Partial` and reported
incomplete. A failed metric that the ranking listed with a count ends as
truncated with that count, so it keeps its place.

The metadata call (`/api/v1/metadata?limit=10000&partial_response=false`)
is decoded as a stream that keeps only the families a selected metric's type
can come from, so its memory is bounded by the number of selected metrics; a
response listing 10,000 or more families may be an unstable subset, so it
yields no types at all.

`otlp` reads what the Collector's file exporter writes: a stream of
`ExportMetricsServiceRequest` documents, one per export. It reads them
token by token with a scanner of its own and delivers a series per distinct
label set of a metric (the merged labels below, empty values dropped) as
soon as each data point is read; every export of a cumulative stream
repeats its series, and a set of keys delivers each once. A key is the sum
of seeded hashes of the metric name and of each label, so a data point's
key is its scope's precomputed sum adjusted by its own attributes, and a
repeated series costs only those. Labels merge the three levels (the data
point wins a collision, then the resource, then the scope as
`otel.scope.name`/`otel.scope.version`, and within one list the first of a
repeated key), and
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

- Response and exposition file sizes are capped; exceeding a cap is an
  error, never a silent truncation that would produce wrong counts (the
  metadata call, which only supplies types, leaves them out instead). An API
  response
  decoded whole is read through a limit sized per call from the list
  entries its request allows (1.5 KiB each, 8 KiB for an entry that holds
  a label value on VictoriaMetrics or in a sample, 4 KiB for one in a Mimir
  label values answer, plus 64 KiB), so a label value sample is capped at
  about 2 MiB and a Mimir label values call at about 40 MiB rather than all at 64 MiB: decoding takes several times what is
  read, and the per-metric calls run `--concurrency` at a time. What the
  analysis retains is capped too (`--memory-limit`), and the whole run by
  `--max-duration`.
- A partial result is never presented as complete: a metric that was cut,
  that failed while the backend had listed its size or after some of its
  series arrived, or whose server-side summary left out some of its labels
  (`source.MetricSummary.Partial`), stays in the report marked
  `complete: false`; a failure without a known size is a warning;
  estimates carry their own flags; and everything else that makes a report
  less than it looks is listed under `warnings`.
- An OTLP file is untrusted like a response, and may be endless stdin, so
  nothing is capped by the size of the file or of a document. The input is
  read token by token: values, timestamps, exemplars and unknown fields
  pass through a fixed 64 KiB buffer without being kept, and what is held
  is bounded element by element (a name at 1,024 bytes, one attribute at
  256 KiB, one attribute list at 1 MiB and 512 or 256 attributes, nesting
  at 128 levels, a value held until the field it needs arrives at 1 MiB).
  Reading a 63 MiB document, the source alone peaks at 52 MiB; documents
  of empty elements built to amplify memory at 10 to 17 MiB. What grows with the input, the set that
  delivers every series once, is capped at half of `--memory-limit` (the
  analysis gets the other half) divided by its measured cost per series
  (`otlp.BytesPerSeries`, 48 bytes; 38.3 measured). Its hashes are seeded
  per run, so a file cannot be prepared to make two series collide and one
  be dropped. The metric and label names the source keeps for the whole
  run (types, which labels came from resources) are names of delivered
  series, at most 1,024 bytes each, and the analysis keeps and counts each
  of them too, so its half of the limit bounds them. A data point costs at
  most its own 256 attributes (107 to 135 µs measured for the largest), and
  the context is checked after a bounded amount of work (32,768 attributes
  and labels), so cancellation and `--max-duration` take effect within
  about a millisecond (at most 0.75 ms measured on the costliest inputs).
  Reads happen on a goroutine of their own, so a stalled pipe cannot
  outlast `--max-duration` either. Input that is not OTLP JSON, such as
  binary protobuf or a compressed file, fails with an error
  that says what was expected and does not repeat the input; names quoted in
  errors are bounded and escaped.
- A report read back by `diff`, `check` or `budget init` is untrusted too:
  in a pull-request gate its names and values come from the code under
  review, and it can be written by an unprivileged job and read by a
  privileged one. `report.Read` decodes the top-level object key by key and
  its arrays element by element, so the raw document is never held whole,
  and refuses rather than cuts: at most 64 MiB of document
  (`MaxFileBytes`), 8 MiB of raw JSON per top-level element
  (`maxElementBytes`), 5,000,000 decoded array elements in all
  (`maxElements`), names of at most 1,024 bytes (`source.MaxNameBytes`,
  what the analysis makes), since later output repeats them, such as once
  per violation. Measured by `make scale` (`TestScaleReadMemory`), a
  60 MiB document of 1.1 million minimal findings decodes at a peak heap
  of 417 to 426 MiB in four recorded runs (the test allows 1.5 GiB) and
  keeps 195 MiB, and one of empty top values is refused at the element
  limit at a peak of 415 to 456 MiB. Empty or repeated metric names, repeated
  label names and findings that do not name their metric, label and
  heuristic are errors, since later code indexes by them; so is a missing
  count the rules judge (the summary's totals, a metric's `series` and
  `complete`, a label's `distinct_values`), which would otherwise read as
  zero and pass every cap, and so is a negative count or cost. The other
  strings are bounded as well: `source.target` at 4,096 bytes
  (`maxTargetBytes`), the rest of the source, the tool, the pricing
  strings and `generated_at` at 1,024, since `check` copies them into its
  result and `budget init` the pricing into a budget.
- The result of `check` is bounded: a crafted report could break a budget
  in millions of places, and the JSON of each violation repeats its names.
  `violations` and `incomplete` list at most 10,000 entries each, the first
  in result order, so what fails the check comes first; the counts of
  `summary` stay exact, `summary.unlisted_violations` and
  `summary.unlisted_incomplete` count what is not listed, and the verdict,
  the exit code and the stderr line use the exact counts.
- Errors are printed as at most 50 lines (`maxErrorLines`) of at most
  2,000 runes (`maxErrorRunes`), then a line that counts the rest: the YAML
  and JSON libraries quote the input they stumble on, such as a number
  literal of millions of digits.
- An ownership file refuses an owner, in a rule or as `default`, longer
  than 1,024 bytes, so that `analyze` cannot write a report that `check`
  would refuse.
- A budget file is editable in a pull request. It is capped at 8 MiB, and
  its parsed node tree is checked before decoding: the YAML library's
  check for repeated keys compares every key of a mapping with every other,
  so a mapping has at most 1,000 keys (`max_values`) or 8 (every other part
  of the file), and a list at most 20,000 items. Aliases are refused, since
  each would be decoded again where it is used. A metric that no literal
  rule governs is matched against every wildcard rule, and every label
  against every `ignore_labels` pattern, so a budget has at most 1,000
  wildcard rules (`maxWildcardRules`) and 100 patterns
  (`maxIgnorePatterns`), and a pattern at most 16 `*`
  (`maxPatternStars`), each part between two stars being searched for in
  the rest of the name. Every metric, label and owner name and every
  pattern in it is at most 1,024 bytes (`maxNameBytes`), the most a report
  may hold. Every count, amount, level, date and boolean is a type of its
  own that accepts only the forms docs/BUDGET.md lists (a level and a date
  quoted or not; text keys take any unquoted scalar as text), because the
  library truncates `1.5` into an integer, reads `010` as octal, and
  decodes a null as an absent key: a typo must not switch a rule off.
  Literal rules and waivers are looked up in maps, not scanned. The tests
  of the commit gate assert that by counting work, never by time: rule
  lookups equal the distinct metric names, and pattern matches do not grow
  with the number of literal rules or of findings. `make scale` measures
  the large cases; on the development machine: 1.6 ms for 20,000 literal
  rules against 20,000 metrics, 39 ms for 20,000 waivers against 20,000
  violations, and 428 ms for 1,000 wildcard rules against 50,000 metrics
  and 500,000 findings.
- Label values and server messages are sanitised before they reach a
  terminal (escape sequences, bidi overrides). JSON output escapes every
  non-printable character, including the ones the encoder leaves raw.
- The same text reaches CI logs, where the GitHub Actions runner reads a
  line as a workflow command when it starts with `::` after white space or
  contains `##[` anywhere. `output.Sanitize` replaces the first `#` of
  every `##[` and the first `:` of a text that starts with `::` with
  U+FFFD, `output.Table` checks each rendered line again, `output.WriteJSON`
  writes that `#` as `\u0023`, and `output.EscapeYAML`, for the YAML of
  `fix` and `budget init`, as `\x23`. `check --format github` sanitises
  and then escapes as the runner's own parser expects. Tests run hostile
  names and values through `analyze`, `top`, `fix`, every format of `diff`
  and `check`, `check` with invalid budgets, and `budget init`, and check
  stdout and stderr with a port of the runner's two parsing rules; with
  `--format github`, every line must be one of its own commands. A second
  test (`TestOutput_HostileNamesReachNoTerminalRaw`) feeds reports and a
  budget whose names carry a line break, a carriage return, U+2028, U+0085,
  ESC and a bidi override through `check`, `diff` and `budget init`, and
  asserts that no output holds a raw control or format character or a
  workflow command.
- Markdown for a job summary or a pull-request comment writes every string
  from a report or a budget as a code span (`output.MarkdownCode`,
  `output.MarkdownCell`): sanitised, fenced by one backtick more than the
  longest run inside, `|` escaped in a table cell. A name cannot become a
  link, an image, HTML or a mention.
- The Action's scripts get inputs and contexts only through `env:`, never
  as an expression inside a `run:` script, and build the arguments of
  `cardinalityd` as an array. `install.sh` verifies the archive's SHA-256
  against `checksums.txt` of the same release before extracting it, which
  detects a corrupted or swapped archive but not a compromised release, and
  runs the downloaded binary without the token in its environment.
- Generated relabel configuration is serialised by a YAML encoder; metric and
  label names are regex- and `$`-escaped, and invisible characters are
  written as escapes. Tests execute the generated rules with Prometheus' own
  relabel code.
- The credential options read from files or the environment, not from flag
  values. (User information in `--target` and an `Authorization` given with
  `--header` do work, and are then visible on the command line.) A bearer
  token, basic authentication, or a `--header` whose name contains a word
  of credentials (`auth`, `cookie`, `key`, `token`, `secret`, `password`,
  `session`, `credential`), sent to a host other than loopback over plain
  `http://` or over `https://` with `--tls-insecure-skip-verify`, is
  reported as a warning. The HTTP client refuses
  redirects to another host or scheme, so credentials cannot be forwarded. Targets are stored and printed without user information,
  query string or fragment, including targets that fail to parse; the path
  is kept.

## Dependencies

No CGO, no database. Every direct dependency and why it is here:

| Dependency | Used for | Why not something smaller |
|---|---|---|
| `github.com/prometheus/prometheus` (`model/textparse`, `model/labels`) | parsing exposition formats | It is the parser Prometheus scrapes with, so the tool counts what Prometheus would ingest: text format, OpenMetrics 1.0 with exemplars, `_created`, info and stateset types, UTF-8 names. `prometheus/common/expfmt` was tried first and rejects valid OpenMetrics (info/stateset types, exemplars). Two packages are imported; with what they pull in, nine packages of the module are linked, and the stripped binary is 1.9 MB larger than with the parser left out (13.1 MB against 11.2 MB, measured on linux/arm64). Tests also use `model/relabel` to prove the generated rules. |
| `github.com/prometheus/common` (`model`) | the validation Prometheus applies to a scraped series (names, UTF-8), and validating generated relabel rules in tests | Already required by the parser; using the same rules is the point. |
| `github.com/axiomhq/hyperloglog` | distinct-count sketch | Maintained, pure Go, sparse and dense representations, mergeable. It uses LogLog-Beta bias correction instead of the empirical tables of the HyperLogLog++ paper; the error class is the same. Writing a sketch by hand would mean owning its accuracy tests. |
| `github.com/cespare/xxhash/v2` | hashing values for the sketch and the sample (`internal/analyze`), and the fixture generator | Fast, allocation-free, stable across platforms and releases — required for reproducible samples. `hash/maphash` is seeded per process. Already in the graph through Prometheus. De-duplicating series in the scrape and OTLP sources uses `hash/maphash` for exactly that reason: its per-run seed makes collisions impossible to prepare. |
| `github.com/spf13/cobra` (+ `pflag`) | commands, flags, help | Six commands (three of them with ~25 shared flags, and `budget` with a subcommand), usage errors and help text; the standard library's `flag` has no subcommands. |
| `go.yaml.in/yaml/v3` | price data, ownership rules, flag-default files, budget files, relabel output and starter budgets | The maintained successor of `gopkg.in/yaml.v3`; strict decoding, a node tree to check a budget file before it is decoded, and a real encoder (relabel rules and starter budgets are never built by string concatenation). |
| `github.com/santhosh-tekuri/jsonschema/v6` | **tests only**: validating output against the three published schemas | Keeps the schema files honest. Not linked into the binary. |

Indirect dependencies come from the packages above; `go.mod` lists them.
Phase 2 (`diff`, `check`, `budget init`) added none: JSON is read with
`encoding/json`, YAML with the library above.

The OTLP source added none. It reads the input with a small JSON scanner
of its own, which keeps only what identifies a series and skips a string,
array or object of any size without holding it: the standard decoders,
`encoding/json` and `encoding/json/jsontext`, hold every token whole,
however large. Unknown fields are skipped, as OTLP JSON requires of a
receiver. Keys match exactly and a repeated field is an error. Values
follow the protobuf JSON mapping as Go's `protojson` implements it: int64
as a JSON number or a string holding one, in exponent form too when the
value is an integer; a double as a number, a string holding one, or "NaN",
"Infinity", "-Infinity"; bytes as base64, URL-safe or unpadded. A fuzz
target holds the scanner to `encoding/json`: it accepts what `json.Valid`
accepts, reads strings as `encoding/json` does, and gives the same result
however the input is split into reads. The official types —
`go.opentelemetry.io/proto/otlp` with `protojson`, or the Collector's
`pdata` — would bring the protobuf runtime and decode every value,
timestamp and exemplar only to discard them.

## Testing

- Unit tests are table-driven and run with `-race`.
- `analyze` is checked against a brute-force oracle on random streams, in
  exact and in sketch mode.
- `internal/fixtures` generates expositions from a seed and returns the
  ground truth; one metric explodes per heuristic and the controls must stay
  clean. CLI tests assert the report against that truth. With
  `Spec.Mutate` (`fixturegen -mutate`) three control metrics also gain one
  exploding label per heuristic, seven in all, listed in `Truth.Mutations`;
  without it the output is byte for byte what it was before. The pair
  *fixture → mutated fixture* is the pull request of the tests: `diff` must
  list exactly the mutated labels as added, and `check` with a budget
  without `allowed` lists must fail with exit code 4 and a `new_label` for
  every mutation, while the same head against an empty baseline is an
  error.
- Golden files cover the table, JSON and YAML outputs, the table, JSON and
  Markdown outputs of `diff`, and the table, JSON, Markdown and GitHub
  outputs of `check`, over that pair. JSON goldens and real output are validated against the schema of their
  contract (`report.v1`, `diff.v1`, `check.v1`), including a check result
  in which every rule fires.
- `internal/budget` has table-driven tests of the rules at their levels,
  waived, unwaived and with an expired waiver, of the expiry boundary (the
  last instant of the day and the first of the next, UTC), and of the
  strict scalars the loader accepts and refuses. A CLI test holds the round
  trip of `budget init`: its budget checks the same report with
  `--no-baseline` with nothing denied or warned and the findings waived,
  for the fixture, the mutated fixture and a report with owners, at 20 %
  and at 0 % headroom.
- Fake backends replay responses captured from real Prometheus,
  VictoriaMetrics and Thanos Query servers, including their error shapes.
  Grafana Mimir and Cortex are served by a behavioural model of their API
  (prefix, tenant check, limits, the cardinality API) built from what the
  real servers answered; of theirs, only Mimir's build info and the
  plain-text error answers are replayed verbatim. The OTLP source is
  tested on two exports captured from a real Collector
  (`otel/opentelemetry-collector-contrib:0.165.0`, `demo/otelcol.yaml`)
  that scraped the fixture: its counters and gauges must match the
  fixture's truth. Its series identity is checked against an independent
  reference model on generated documents that reach every merging rule.
- Fuzz targets cover the parsers, classifiers and writers of untrusted
  text (`make fuzz` runs each for `FUZZTIME`, 20 s by default):
  `internal/attribution` `FuzzLoad`; `internal/budget` `FuzzLoad` (what it
  accepts obeys every rule of the format) and `FuzzInit` (a starter budget
  of hostile names always loads and passes its own report);
  `internal/config` `FuzzApplyFile`; `internal/fix` `FuzzWriteYAML`;
  `internal/glob` `FuzzMatch`; `internal/heuristics` `FuzzClassify`;
  `internal/output` `FuzzSanitize`, `FuzzWriteJSON`, `FuzzTable` and
  `FuzzMarkdownCell`; `internal/pricing` `FuzzLoad`; `internal/report`
  `FuzzRead`; `internal/source/otlp` `FuzzStream` and `FuzzScannerSkip`;
  `internal/source/promapi` `FuzzSeriesStream` and `FuzzMetadataStream`;
  `internal/source/scrape` `FuzzStream`.
- The Action's scripts are tested in Docker with stub `gh` and
  `cardinalityd` scripts on `PATH` that record their arguments and serve
  prepared files (`make test-action`, `action/test/`): installation on
  every supported platform and from a GitHub Enterprise Server host,
  refused versions, repositories, server addresses and platforms, a
  checksum that differs, an archive listed never or twice, a binary that is
  a link or a directory in the archive or reports another version, reuse
  of a verified binary; the exit codes of the check, runs that disagree,
  and the arguments passed exactly; creating, updating and shortening the
  comment, and a failure to post that only warns. A test of the two action
  files fails on any `${{` inside a `run:` script.
- `make lint-ci` runs shellcheck over the scripts and actionlint over
  `.github/workflows/` and `examples/`, both from tag-pinned images.
  `make check` includes it and `make test-action`.
- `make gate` builds the binary, writes the fixture, an unchanged copy and
  the mutated fixture to `bin/gate/` with their reports, and requires that
  the unchanged head passes `demo/cardinality-budget.yaml` and the mutated
  head fails it with exit code 4 and seven `new_label` violations, so that
  it cannot pass by failing for another reason. The CI job `budget-gate`
  runs `make gate`, then the same two checks through this repository's own
  Action (`uses: ./`, with the built binary), requires the second to fail
  with `exit-code` 4 and a `result-json` that counts seven `new_label`
  violations (it counts them; it does not compare their names),
  and installs v0.1.0 with `uses: ./setup` to exercise the download and the
  checksum verification.
- `make e2e` runs the tool against real Prometheus, VictoriaMetrics, Thanos
  Query (over a sidecar, and one without a reachable store, which lists no
  metrics), Grafana Mimir (one tenant with the cardinality API, one without)
  and Cortex, fed with a generated fixture, and against the file a real
  OpenTelemetry Collector wrote while scraping it. The built binary is also
  run against an unreachable host. Of its 21 tests, five
  (`test/e2e/budget_test.go`) run the budget flows: the nightly guard
  against real Prometheus and Thanos Query (a starter budget passes its
  report with `check --no-baseline`, `--strict` exits 3 on a report of the
  largest metrics only, a total cap fails with exit code 4, `diff` of two
  captures) and the pull-request flow on two scrapes of the demo exporter
  with the demo budget.
- `make scale` streams five million series through the API source and
  records wall time and peak memory. It runs every `TestScale…` test, one
  package at a time, in the four packages that have them, `internal/cli`,
  `internal/source/otlp`, `internal/report` and `internal/budget`, so it
  also measures the memory bounds of the OTLP and report readers and the
  large cases of the budget evaluation. Ceilings on time and memory live
  only there: no test of `make check` asserts elapsed time, because the
  same test runs several times slower on a CI runner.
