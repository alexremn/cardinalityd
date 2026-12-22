# API calls made by `--source prom-api`

This is the complete list of HTTP requests `cardinalityd` sends to a
Prometheus-compatible backend: Prometheus, Thanos Query, VictoriaMetrics,
Grafana Mimir, Cortex, or anything else that serves the Prometheus HTTP
API. It is meant for operators deciding whether to point the tool at a
production system. Nothing outside this list is ever sent.

All paths are relative to the configured base URL (for example
`http://prometheus:9090`, `https://vm.example/select/0/prometheus` or
`http://mimir:9009/prometheus`); the base path prefix is preserved, and a
trailing or doubled slash in it never produces `//` in a request path.
Every request:

- is a `GET`, except the series call, which is a form-encoded `POST`;
- carries `User-Agent: cardinalityd/<version>`, `Accept: application/json`
  and the `Accept-Encoding: gzip` Go's HTTP client adds; the series call also
  carries `Content-Type: application/x-www-form-urlencoded`. When configured,
  `Authorization` and every `--header` are added to all of them (Grafana
  Mimir and Cortex need `--header "X-Scope-OrgID: <tenant>"`). An extra
  header replaces one of the tool's with the same name, but never the
  `Authorization` of a configured credential;
- is abandoned when the run is cancelled or reaches `--max-duration` (1 hour
  by default), when the response headers take longer than `--timeout`
  (2 minutes by default), or when the response body stalls for that long. A
  body that keeps arriving is not cut off for taking long;
- never follows a redirect: a 3xx answer is reported as an error, so a
  redirect cannot turn a call into a different request or send it to another
  host.

Definitions used below:

- `C` = concurrency, default 4.
- `M` = number of selected metrics: the `--limit` metrics with the most series
  (at most 10 000, and at most 500 on Grafana Mimir), every metric name the
  backend lists (`--limit 0` on a backend that cannot rank, at most 10 000),
  or the metrics named with `--metric`.
- `max` = per-metric series cap, default 1 000 000.
- `T` = `max(top-k, 100)`, the list length asked for on VictoriaMetrics.
- `T′` = `min(max(top-k, 100), 500)`, the list length asked for on Grafana
  Mimir, whose cardinality API refuses more than 500.
- `S` = label value sample size, default 256.
- The time window is `[now − lookback, now]`, lookback default 5 minutes,
  fixed once per run.

## 1. Build info

`GET /api/v1/status/buildinfo`

Sent once, first. No parameters. Used to name the backend and its version;
any failure is ignored. An `application` of `Grafana Mimir` identifies
Mimir. A `version` whose major version is 0 marks Thanos Query, once the
TSDB status (section 2) also has Prometheus' shape; without a version,
Thanos Query cannot be told from Prometheus, so such a backend is left
unnamed (both are analysed the same way). The version is reported for
Prometheus, Thanos and Mimir, and also, without a name, when the TSDB
status is missing or failed; VictoriaMetrics answers with a fixed fake
version, which is not used once the TSDB status has identified it. Cortex
does not serve this endpoint by default (404), so it, like any backend the
two calls cannot identify, is reported without a name.

Cost: negligible; the server returns a constant.

## 2. TSDB status (global)

`GET /api/v1/status/tsdb?limit=N&topN=N`

Sent once. `N` is the `--limit` value (1 to 10 000; the command line refuses
more), 10 000 when the limit is 0, and 10 when metrics are named explicitly.
In that case the call identifies the backend, and a named metric's size is
known only if it is among those ten. Prometheus and Thanos Query read
`limit` (Prometheus rejects values above 10 000; Thanos Query in front of a
sidecar passes them on and answers with zeros and a warning);
VictoriaMetrics reads `topN`. Each ignores the other.

What the answer leads to:

- From Grafana Mimir (identified in section 1) the answer is not used:
  Mimir 3.2.5 has no TSDB status and answers 404. It is ranked with its
  cardinality API instead (section 3).
- `data` is an array, one entry per tenant: this is the remote-write port of
  Thanos Receive, which has no query API. The run stops with an error that
  says so and asks for Thanos Query instead.
- The response carries `warnings`: the call counts as failed, as below, and
  its numbers are not used. Thanos Query turns a failing store into a
  warning next to zeroed numbers, still with status 200.
- `headStats` and a 0.x build version → Thanos Query; `headStats` and
  another version → Prometheus; `headStats` without a version →
  unidentified; `totalSeries` without `headStats` → VictoriaMetrics;
  anything else → unidentified. In all cases the answer gives the
  per-metric series ranking used to pick the metrics and, when it has
  `headStats` or `totalSeries`, the total series count. At most `N` metrics
  are ever taken from it, even if a server returns more.
  With `--limit 0` on a backend that lists 10 000 or more metric names, only
  the 10 000 with the most series are analysed, and a warning says so.
  A listed name longer than 1 024 bytes, which the analysis would refuse,
  is skipped without a request, and one warning counts such names; a name
  that long given with `--metric` is refused before any request. A
  ranking that lists no metric, with none named, gives a warning that the
  backend lists no metrics, with the series total next to it when that is
  not zero: Thanos Query answers so until it has found its stores. Both
  hold for the rankings of sections 3 and 4 too.
- No HTTP response at all (connection refused, a DNS or TLS failure, no
  response headers within `--timeout`): the run stops with an error saying
  the backend cannot be reached, also when metrics were named.
- 404: the backend has no TSDB status and no other bounded way to rank
  metrics by size (Cortex, or an older or different server); see section 4.
- A 401 asking for a tenant (`no org id`) stops the run with an error that
  says to pass `--header "X-Scope-OrgID: <tenant>"`. So does one to the calls
  of sections 3 and 4; on a per-metric call (section 6) it is a failure of
  that metric, with the same advice.
- Any other failure stops the run with an error unless metrics were named
  explicitly; then it continues with the series strategy and a warning.

The response is read through at most `4 × 10 000` list entries' worth of
bytes (58.7 MiB, see "Read limits" below), whatever `N` is: it is one call
per run, and a server that ignores a smaller `N` is still cut by the tool
rather than failing the run.

Thanos Query sums the statistics of its stores without deduplicating them:
behind replicated Prometheus servers both the total and the per-metric
counts are upper bounds (each replica counted once more). The series a
metric streams (section 6a) are deduplicated by the querier, so a complete
metric's count is the deduplicated one; an incomplete or failed metric
keeps the summed count, marked incomplete. Through a sidecar the status's
`labelValueCountByLabelName` is empty; it is not used.

Cost: Prometheus computes it from the in-memory head block index;
VictoriaMetrics from its per-day inverted index; Thanos Query asks every
store for its own (observed: 0.29 s and 10 to 12 MiB on each of querier,
sidecar and Prometheus for `limit=10000` over 114 287 series). None touches
samples.

## 3. Metric ranking on Grafana Mimir

`GET /api/v1/cardinality/label_values?label_names[]=__name__&limit=N&count_method=active`

Sent once, after the TSDB status, only when section 1 identified Grafana
Mimir. `N` is the `--limit` value up to 500, 500 when the limit is 0 or
above 500, and 10 when metrics are named explicitly (then the call checks
that the tenant has the API, and a named metric's size is known only if it
is among those ten). The answer gives the tenant's series total and the
series count per metric name, which picks the metrics. With `--limit 0`
or a limit above 500, when the tenant lists more than 500 metric names,
only the 500 with the most series are analysed and a warning says that
Mimir ranks at most 500 metrics.

`count_method=active` counts the series with a sample within
`-ingester.active-series-metrics-idle-timeout` (default 20m), rather than
everything still held in the ingesters. The cardinality API reads the
ingesters only, not long-term storage, and has no time window.

What the answer leads to:

- 400 `cardinality analysis is disabled for the tenant`, the default: no
  bounded ranking exists; see section 4. The error or warning names the
  per-tenant limit that turns the API on, `cardinality_analysis_enabled`.
- 404: Mimir was identified, so the base URL most likely lacks the prefix
  Mimir serves the Prometheus API under (`/prometheus` by default,
  `-http.prometheus-http-prefix`); the run stops with an error that says
  so.
- 401: the tenant is missing, as in section 2.
- Any other failure stops the run with an error unless metrics were named
  explicitly; then it continues with the series strategy and a warning.

Cost: computed from the ingesters' in-memory index, not cached by default
(observed: 1.6 ms and +1.7 MiB for `limit=500` over 114 287 series). The
response is read through at most `N + 1` list entries' worth of bytes,
`N` of them values (2.0 MiB at 500; see Read limits).

## 4. Backends that cannot rank metrics by size

Cortex, Grafana Mimir without the cardinality API, and any other backend
that answers 404 to the TSDB status offer no bounded call that ranks metrics
by size. The tool does not turn a ranked run into a scan of every metric
unasked:

- With `--metric`, the named metrics are analysed with the series strategy
  (section 6a), with a warning saying why their sizes were not known up
  front. No further discovery call is sent.
- With `--limit 0`, one more call lists the metric names:

  `GET /api/v1/label/__name__/values?start=…&end=…&limit=10001&partial_response=false`

  Every listed name is then analysed with the series strategy, one series
  call per name. The names are sorted, repeats and empty names dropped, and
  at most 10 000 kept. The limit is one more than that, so that a list of
  exactly 10 000 names is known to be whole. When the backend returns more
  than 10 000 names, or warns that it cut its list, a warning says that
  only part of the names it lists were analysed, a subset not chosen by
  size: which names a backend returns when it cuts its list is its own
  choice (Prometheus keeps the first by name). Mimir sends a "may be
  truncated" warning whenever a per-tenant cap lowered the limit, whether
  or not anything was cut; it counts only when the list holds as many names
  as the cap it names. Any other warning the backend sends with the list
  is kept as a warning of the run (`metric names: …`, at most ten, then a
  count of the rest). The response is read through at most 10 001 list
  entries' worth of bytes (14.7 MiB).
- With any other limit (the default is 20), the run stops before any further
  request, with an error naming both ways forward: `--metric`, or
  `--limit 0` at one series request per metric name.

Cost of the names list: an index lookup of the metric names over the time
window; no samples are read (observed on Cortex: 1.3 ms and +3 MiB).

## 5. Metadata

`GET /api/v1/metadata?limit=10000&partial_response=false`

Sent once, after the calls of sections 1 to 4 and before any per-metric
call, and only when at least one metric was selected. Used only for each
metric's `type` in the report. The backend lists metric families, so a
series name takes the type of the family of the same name, or else is
matched to its family by the OpenMetrics suffixes: `x_bucket` takes the
type of `x` if `x` is a histogram or gauge histogram, `x_total` if `x` is a
counter, and so on.

The response is decoded as a stream. Only the families that can decide a
selected metric's type are kept: the metric's own name and the family it
derives from by a suffix, at most two per metric, found in time linear in
the length of the name. Every other family is skipped without being
retained, so memory is bounded by the number of selected metrics whatever
the server sends. A family's type is used only when all of its entries
agree on one of `counter`, `gauge`, `histogram`, `gaugehistogram`,
`summary`, `info` and `stateset`; when scrape targets declare it
differently, or as `unknown`, it has no type, and the order of the entries
never decides. VictoriaMetrics' spelling `gauge histogram` is read as
`gaugehistogram`.

Why `limit`: Grafana Mimir pushes it down to its ingesters; without it,
every ingester would walk and send the tenant's whole metadata. Why no
`limit_per_metric`: it keeps an arbitrary entry when targets disagree, so a
type could change from one run to the next. Why `partial_response=false`:
with its default partial response, Thanos Query answers with the families
of the stores that answered when one fails, so types could come from a
subset; the parameter asks it to fail instead (a store failing among
several was not provoked here; a querier with no reachable store answers
`{}` either way, which leaves the types out). Prometheus, VictoriaMetrics,
Mimir and Cortex were seen to answer the same with it as without it, and so
did Thanos Query with its store up. Prometheus applies `limit` only
when it writes the response, so it bounds what is sent, not what is
gathered, and returns an arbitrary subset that differs between calls. A
response listing 10 000 or more families may be such a subset: reading
stops there and no types are reported for the run, without a warning.

Any failure, including a 404, an error status, a malformed or oversized
body, or an empty answer (`{}`, as Thanos Query over Thanos Receive gives),
leaves the types out without a warning. The response is read through a
64 MiB limit, and abandoned once more than 1 MiB arrives within one family.

Cost: the backends answer from metadata held in memory (Prometheus from its
scrape targets, VictoriaMetrics from its metadata store, Mimir and Cortex
from their ingesters). None touches the index or samples.

## 6. Per-metric calls

Each metric is handled by one of `C` workers, one metric per worker at a time,
and each worker sends its requests one after another. At most `C` requests are
therefore in flight from the client at any moment, on top of none from
sections 1 to 5, which complete before the workers start.

A metric whose calls fail is reported with a warning. If the ranking in
section 2 or 3 listed a series count for it, or some of its series had
arrived, it also stays in the results, marked incomplete, with the larger of
that count and the series received, so a metric too large to fetch does not
drop out of the ranking. A metric whose series were cut (6a) is counted the
same way. A listed metric that turns out to have no series
is left out of the results with a warning that explains why.

A summarised metric (6b, 6c) whose labels could not all be analysed — a
label list cut at `T` or `T′`, a label in only one of VictoriaMetrics'
lists, a label whose values were too long to list, a label Mimir left out
of its answer — keeps its series count but is
marked incomplete, with a warning naming the cause. A failed value sample
does not make it incomplete.

### 6a. Series strategy (Prometheus, Thanos Query, Cortex, Mimir without the cardinality API, an unidentified backend)

`POST /api/v1/series` with a form body:

```
match[]={__name__="<metric>"}
start=<unix seconds of now − lookback>
end=<unix seconds of now>
limit=<max + 1>
partial_response=false
```

One request per metric. The selector is always a single equality matcher on
the metric name; the name is written as an escaped string literal, so quotes,
backslashes and non-ASCII characters cannot change the selector. The response
is decoded as a stream, one series at a time.

`partial_response=false` is for Thanos Query: with its default partial
response, a query timeout or an unavailable store answers 200 with no series
and no warning, which would read as a metric without series; with the
parameter both are errors (422), reported as failures. Prometheus 3.16,
VictoriaMetrics 1.156, Mimir 3.2.5 and Cortex 1.21.1 were seen to ignore it.

The result counts as truncated when the client stops early (below), when a
warning mentions truncation (Prometheus, Thanos Query, Mimir and Cortex
send `results truncated due to limit`), or when Mimir's clamp warning
(`results may be truncated due to querier.max-series-query-limit
(requested limit: …, enforced: N)`) comes with at least `N` series. Mimir sends that
warning whenever a per-tenant cap lowered the requested limit, also when
nothing was cut, so with fewer than `N` series the result is complete; when
it decides, its text is kept as a warning.

Bounds:

- server-side `limit` of `max + 1` series (the extra one tells a complete
  result from a truncated one);
- the client stops reading and drops the connection as soon as it has seen
  more than `max` series, so a server that ignores `limit` cannot make it read
  further;
- a response is abandoned once it exceeds `(max + 1) × 8192 + 1 MiB` bytes, or
  once more than 1 MiB arrives without completing a series — one oversized
  series object, warning or other element (both counted after gzip
  decompression).

Cost: an index lookup for one metric name over the time window. No samples
are read. Prometheus builds the matching label sets in memory before it sends
the response, up to `limit` (`--max-series-per-metric` + 1, 1,000,001 by
default) per request, and up to `--concurrency` such requests run at once. On a
memory-constrained server, lower `--max-series-per-metric` and
`--concurrency`. Thanos Query, its sidecar and the Prometheus behind it each
build the set (observed for 100 000 series: 0.49 s, +247, +203 and +121 MiB,
17.3 MB sent), about five times Prometheus alone; Mimir +348 MiB in 0.25 s,
Cortex +162 MiB for 50 000 series. Series from Thanos Query carry the
stores' external labels, which show up as labels with one value.

Prometheus versions that do not implement `limit` on `/api/v1/series` return
every matching series. The tool still stops reading after the cap and closes
the connection, but it cannot stop the server from having built the whole
response.

### 6b. Summary strategy (VictoriaMetrics)

VictoriaMetrics rejects `/api/v1/series` with HTTP 422 when a selector matches
more than `-search.maxSeries` (default 30 000) series, so large metrics are
analysed with its server-side TSDB status aggregation instead. Per metric
(steps 3 and 4 are done label by label):

1. `GET /api/v1/status/tsdb?match[]={__name__="<metric>"}&topN=T+1` — once.
   Gives the metric's series count, series per label, distinct values per
   label and the top `name=value` pairs by series count. One entry more
   than is analysed is asked for, to tell a list that holds every label
   from one that was cut. A metric with zero series ends here.
2. For each label, the tool first checks whether the pairs from step 1 already
   hold the label's whole distribution: as many values as the label has
   distinct values, with counts summing to the series that carry the label.
   This is normally the case for low-cardinality labels such as `code`,
   `method` or `env`, and such a label costs no further request. The check is
   skipped for the whole metric when a label name contains `=`, because the
   pairs could then not be split reliably.
3. `GET /api/v1/status/tsdb?match[]={__name__="<metric>"}&topN=T&focusLabel=<label>`
   — once per label that step 2 did not cover. Gives the label's top `T`
   values by series count. A response larger than its read limit (values
   longer than VictoriaMetrics accepts by default, on a server that raised
   `-maxLabelValueLen`) leaves the label with its counts but no values, and
   the metric incomplete, with a warning; any other failure fails the
   metric, as does a step 1 answer larger than its limit.
4. `GET /api/v1/label/<label>/values?match[]={__name__="<metric>"}&start=…&end=…&limit=S&partial_response=false`
   — once per label from step 3 that has more distinct values than step 3
   returned. Gives up to `S` further values used for pattern detection. A
   failure here is a warning only, and so is any warning the backend sends
   with the values, other than about cutting them at `S`.

The label name is escaped as a single path segment (including `.` and `..`),
so it cannot address a different endpoint. Each list in a TSDB status
response is cut to `T` entries, and each label values response to `S`, even if
the server returns more. A TSDB status response with warnings counts as
failed. Step 1 is read through at most `4 × (T + 1) + 1` list entries'
worth of bytes, step 3 through `4 × T + 1`, step 4 through `S`. A label
is analysed only when it appears in both the series-per-label and the distinct-values-per-label
list; one missing from either has an unknown count and is left out with a
warning. This caps the
number of labels per metric at `T`. When either list comes back with
more than `T` entries, a warning says that only the labels the backend
listed were analysed.

Cost: every TSDB status call (steps 1 and 3) makes VictoriaMetrics scan the
metric's series in its index for the current day; the label values call
(step 4) scans them over the time window. No samples are read. A metric
therefore costs one scan plus at most two per label not covered in step 2:
typically 1 plus 2 per high-cardinality label, and at most
1 + 2 × (number of labels).
The server-side limits that apply are `-search.maxTSDBStatusSeries` and
`-search.maxStatusRequestDuration` for the status calls, and
`-search.maxLabelsAPISeries` and `-search.maxLabelsAPIDuration` for the label
values call.

### 6c. Summary strategy (Grafana Mimir with the cardinality API)

Per metric, every cardinality call with `count_method=active`:

1. `GET /api/v1/cardinality/label_names?selector={__name__="<metric>"}&limit=T′+1&count_method=active`
   — once; the limit is one more than `T′` because the list includes
   `__name__`, and at most 500. Gives the metric's label names with their
   distinct values, most values first; at most `T′` labels besides
   `__name__` are kept, and when the metric has more, a warning says that
   only the labels the backend listed were analysed.
2. `GET /api/v1/cardinality/label_values?selector={__name__="<metric>"}&label_names[]=__name__&label_names[]=<label>…&limit=T′&count_method=active`
   — `__name__` and the labels from step 1, in name order, at most
   `P` = min(100, ⌊10 000 / `T′`⌋) names per request, so
   ⌈(1 + labels) / `P`⌉ requests. 100 is Mimir's default maximum
   (per-tenant `label_values_max_cardinality_label_names_per_request`);
   below it, `P` keeps a request to at most 10 000 values in all: 100 names
   at the default `T′` of 100, 20 at 500.
   Gives, per label, its distinct values, the series that carry it and its
   top `T′` values by series count. The metric's series count is the
   `__name__` entry's; the response's `series_count_total` is the
   tenant's and is not used. A label the response leaves out (Mimir does so
   silently for a label it does not find) is left out with a warning. A
   metric without a `__name__` entry has no series.
3. `GET /api/v1/label/<label>/values?match[]={__name__="<metric>"}&start=…&end=…&limit=S&partial_response=false`
   — once per label with more distinct values than step 2 returned, as in
   6b. A failure here is a warning only, and so are the backend's own
   warnings with it, as in 6b.

Each top list is cut to `T′` entries and each label values response to `S`,
even if the server returns more; the label name is escaped as in 6b.
Step 1 is read through at most `min(T′ + 1, 500)` list entries' worth of
bytes, step 2 through `P × (T′ + 1)`, `P × T′` of them values (at most
39.3 MiB), step 3 through
`S`.

Cost: steps 1 and 2 read the ingesters' in-memory index for the metric; no
samples are read and nothing is cached by default. Observed for a metric of
100 000 series: step 1 0.056 s and +45 MiB, step 2 with four labels and
`limit=500` 0.12 s and +126 MiB, step 3 with `limit=500` 0.027 s and +19 MiB,
all transferring kilobytes, against +348 MiB and 15 MB for its series
call. The per-tenant limits that apply are `cardinality_analysis_enabled`
(off by default) and `cardinality_analysis_max_results` (500).

## Read limits

Every response other than the series (6a) and the metadata (section 5),
which are decoded as streams, is decoded whole, and decoding takes several
times the bytes read. Each such call is therefore read through a limit
sized from what it asked for: `entries × 1.5 KiB + 64 KiB`, where
`entries` is the number of list entries the request allows (1.5 KiB is a
name or value of up to 1 024 bytes, its JSON, and half as much again; the
64 KiB cover the envelope). On VictoriaMetrics (6b), an entry that holds a
label value (a focus value, a `name=value` pair, a sampled value) may take
8 KiB instead: VictoriaMetrics accepts values of up to 4 096 bytes and
names of up to 256 by default (`-maxLabelValueLen`, `-maxLabelNameLen`).
The value sample of Mimir (6c) has the same 8 KiB, and a value entry of
Mimir's label values calls (3, 6c step 2) 4 KiB: Mimir accepts values,
metric names included, of up to 2 048 bytes by default
(`-validation.max-length-label-value`). A response that
exceeds its limit fails like any other answer the tool cannot read, except
a label's top values on VictoriaMetrics (6b, step 3), which only leave
that label without values.

| Call | Entries | Limit at the defaults |
|---|---|---|
| Build info (1) | 0 | 64 KiB |
| Global TSDB status (2) | `4 × 10 000`: four lists of the largest `N` | 58.7 MiB |
| Mimir ranking (3) | `N + 1`, `N` of them values | 2.0 MiB at `N` = 500 |
| Names list (4) | 10 001 | 14.7 MiB |
| Per-metric TSDB status (6b, step 1) | `4 × (T + 1) + 1`, half of them values | 1.9 MiB at `T` = 100, 18.6 MiB at 1 000 |
| Per-metric TSDB status (6b, step 3) | `4 × T + 1`, half of them values | 1.9 MiB at `T` = 100, 18.6 MiB at 1 000 |
| Mimir label names (6c, step 1) | `min(T′ + 1, 500)` | 0.2 MiB at `T′` = 100 |
| Mimir label values (6c, step 2) | `P × (T′ + 1)`, `P × T′` of them values | 39.3 MiB at most |
| Label value sample (6b, 6c) | `S` values | 2.1 MiB at `S` = 256 |

The metadata response is read through 64 MiB, and abandoned once more than
1 MiB arrives within one family; the series response has its own bounds
(6a).

## Server-side limits

Observed defaults of the tested versions that bound or refuse these calls:

- Prometheus 3.16: TSDB status `limit` at most 10 000.
- Thanos Query 0.42.5: `--query.timeout` 2m, `--query.max-concurrent` 20;
  `--store.limits.request-series` and `--store.limits.request-samples` are
  0 (off), and a querier started with a series limit still returned more
  series than it. Partial responses are on by default (see 6a); for the TSDB
  status they follow the hidden `--status.partial-response` flag, not the
  request.
- Grafana Mimir 3.2.5: `-querier.timeout` 2m, `-server.http-server-write-timeout`
  2m, `-querier.max-concurrent` 8, `-querier.max-fetched-chunks-per-query`
  2 000 000, `-querier.label-names-and-values-results-max-size-bytes`
  400 MiB; `max_series_query_limit`, `max_fetched_series_per_query` and
  `max_label_values_limit` are 0 (off). When set per tenant, the first and
  last clamp `limit` with the "may be truncated" warning described above,
  and the second fails the series call of a larger metric with 422. Every
  call needs the tenant header (401 `no org id` without it).
- Cortex 1.21.1: `-querier.timeout` 2m, `http_server_write_timeout` 30s,
  `-querier.max-concurrent` 20, `-querier.max-fetched-chunks-per-query`
  2 000 000, `-frontend.max-outstanding-requests-per-tenant` 100 (429
  beyond); `max_fetched_series_per_query` is 0 (off), and when set, a
  series call for a metric with more series fails with 422 unless the
  call's own `limit` is lower, as it is pushed down. At ingestion,
  `-ingester.max-series-per-metric` keeps at most 50 000 series of any one
  metric, so a larger metric is never seen whole. Every call needs the
  tenant header.

## Worst-case request count

Series strategy, with a ranking from the TSDB status (Prometheus, Thanos
Query, an unidentified backend) or with named metrics on a backend without
one (Cortex):

```
requests = 3 + M
```

With `--limit 0` on a backend without a TSDB status, one more call lists the
names: `4 + M`, with `M` at most 10 000. On Grafana Mimir without the
cardinality API, the ranking call of section 3 comes on top: `4 + M` with
named metrics, `5 + M` with `--limit 0`. With any other limit such a run
stops after its discovery calls: two (Cortex) or three (Mimir).

Summary strategy on VictoriaMetrics, with `L` the number of labels of a
metric (at most `T`) and `F` the number of those not covered by the pairs
(`F ≤ L`):

```
requests = 3 + Σ over metrics (1 + F + labels needing a value sample)
         ≤ 3 + Σ over metrics (1 + 2F)
         ≤ 3 + M × (1 + 2T)
```

Summary strategy on Grafana Mimir, with `L` the number of labels of a metric
(at most `T′`) and `P` the label names per request (6c):

```
requests = 4 + Σ over metrics (1 + ⌈(1 + L) / P⌉ + labels needing a value sample)
         ≤ 4 + M × (1 + ⌈(1 + T′) / P⌉ + T′)
```

With the defaults (`T` = `T′` = 100) that is at most 201 requests per metric
on VictoriaMetrics and 103 on Mimir. A typical metric with 10 labels, 2 of
them high-cardinality, costs 5 on VictoriaMetrics and 4 on Mimir. The default
`--limit 20` run against Prometheus or Thanos Query is 23 requests. A run
that selects no metric stops after its discovery calls.

## Never sent

- No `/api/v1/query` or `/api/v1/query_range`, on any backend, including
  those that cannot rank metrics: no PromQL is evaluated and no samples are
  read.
- No `match[]` or Mimir `selector` other than a metric-name equality
  matcher, and no regular expression over `__name__`. The calls without
  one (the global TSDB status, Mimir's ranking call, the names list and
  metadata) carry a limit; build info takes no parameters.
- No series, label values, TSDB status, cardinality or metadata request
  without a server-side limit or top-N, and no series or label values
  request without a time window. (Build info takes no parameters and
  returns a constant; Mimir's cardinality API has no time window.)
- No Mimir `cardinality/active_series`, which ignores `limit` and returns
  every matching series, no Mimir search API, and no `user_stats` or
  `user_limits`.
- No `/api/v1/labels`.
- No writes: no remote write, no `/api/v1/import`, no delete.
- No admin API (`/api/v1/admin/...`, snapshots, reload, quit).
- No `/api/v1/targets`, `/federate` or other endpoints.
- No followed redirects: a 3xx answer to any call is reported as an error.

Server-provided text is bounded and has its control characters replaced
before it reaches an error or a warning: 300 bytes for each piece of it (an
error type, an error message, a server warning, a metric or label name),
and 1 024 bytes for the text of an error the tool passes on, and of a
per-metric warning after its `metric "<name>": ` prefix. A plain-text
error body is never quoted; only the two answers the tool recognises
(`no org id` and Mimir's disabled cardinality API) are named. User information in the base URL is never printed, whether or not
the URL parses.

## `--source scrape`

For a URL target the tool sends one `GET` to the URL given — with user
information, if any, moved into an `Authorization` header — using the
`Accept` header Prometheus 3 sends for text formats, and reads at most
256 MiB of (decompressed) response. Up to five redirects are followed, and
only to the same scheme and host, so a scrape is at most six requests. File
and stdin targets involve no network at all.

The tool does not build this URL: pointing it at an expensive endpoint, such
as `/federate` with a broad `match[]`, is the caller's choice.

## `--source otlp`

No request at all: the target is a file or stdin, and a URL is refused as a
usage error. The HTTP flags (`--timeout`, the credential options,
`--header`, the TLS options) have no effect and are reported as warnings
when given on the command line (not when they come from `--config`).

## `diff`, `check` and `budget init`

No request at all. They read local files (reports, and for `check` a budget
file) and stdin, and write to stdout and stderr; they take none of the HTTP
flags.

## The GitHub Action

The Action is not the binary: its bash scripts call the GitHub API through
the `gh` CLI, with the action's `token` input as `GH_TOKEN` (and as
`GH_ENTERPRISE_TOKEN`), always on the GitHub instance the runner serves:
`gh` is pointed at the host of the `github.server_url` context, which the
action passes to its scripts as `CARDINALITYD_SERVER_URL` and which must
be an `https://` address. The job's `GITHUB_SERVER_URL` variable is not
read: a step of the job can change its environment, not the context.
These are all the calls they make
([docs/BUDGET.md](BUDGET.md#the-github-action)):

- **Install** (`action/install.sh`, the setup action and the check action):
  one `gh release download <version> --repo <owner/name> --pattern
  cardinalityd_<X.Y.Z>_<os>_<arch>.tar.gz --pattern checksums.txt --dir
  <new temporary directory>`, which fetches the release with that tag and
  downloads those two assets. It is skipped when a binary of that version
  was already installed and verified in the job, and in the check action
  when `binary` is given. The downloaded binary is then run once with
  `--version`, without either token variable in its environment.
- **Check** (`action/check.sh`): none. It runs `cardinalityd check` three
  times on local files.
- **Comment** (`action/comment.sh`, only with `comment: 'true'` and in a
  run for a pull request):
  1. `GET /user` (`gh api user`), to learn the account the token acts as;
     the job's own token cannot say, and is taken for
     `github-actions[bot]`;
  2. `GET /repos/<owner>/<repo>/issues/<number>/comments?per_page=100`,
     every page of it (`gh api --paginate`), to find the first comment of
     that account whose body starts with `<!-- cardinalityd-budget-check -->`;
  3. then either `PATCH /repos/<owner>/<repo>/issues/comments/<id>` of that
     comment, or, when there is none, `POST
     /repos/<owner>/<repo>/issues/<number>/comments`, each with the body
     read from a file.

  A failure of any of them is a warning, and the step passes.

The example workflows add the calls of the commands they run, such as
`cardinalityd analyze --source prom-api` in the nightly guard, which are
the calls listed above.
