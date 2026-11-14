# API calls made by `--source prom-api`

This is the complete list of HTTP requests `cardinalityd` sends to a
Prometheus-compatible backend. It is meant for operators deciding whether to
point the tool at a production system. Nothing outside this list is ever sent.

All paths are relative to the configured base URL (for example
`http://prometheus:9090` or `https://vm.example/select/0/prometheus`); the base
path prefix is preserved. Every request:

- is a `GET`, except the series call, which is a form-encoded `POST`;
- carries `User-Agent: cardinalityd/<version>`, `Accept: application/json`
  and the `Accept-Encoding: gzip` Go's HTTP client adds; the series call also
  carries `Content-Type: application/x-www-form-urlencoded`. When configured,
  `Authorization` and every `--header` are added to all of them. An extra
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
  (at most 10 000), or the metrics named with `--metric`.
- `max` = per-metric series cap, default 1 000 000.
- `T` = `max(top-k, 100)`, the list length asked for on VictoriaMetrics.
- `S` = label value sample size, default 256.
- The time window is `[now − lookback, now]`, lookback default 5 minutes,
  fixed once per run.

## 1. Build info

`GET /api/v1/status/buildinfo`

Sent once, first. No parameters. Used only to report the Prometheus version;
any failure is ignored. VictoriaMetrics answers with a fixed fake version, so
the result is not used to identify the backend.

Cost: negligible; the server returns a constant.

## 2. TSDB status (global)

`GET /api/v1/status/tsdb?limit=N&topN=N`

Sent once. `N` is the `--limit` value (1 to 10 000; the command line refuses
more), 10 000 when the limit is 0, and 10 when metrics are named explicitly.
In that case the call identifies the backend, and a named metric's size is
known only if it is among those ten. Prometheus reads `limit`
(it rejects values above 10 000); VictoriaMetrics reads `topN`. Each ignores
the other.

The response identifies the backend (`headStats` → Prometheus, `totalSeries`
without `headStats` → VictoriaMetrics), gives the total series count and the
per-metric series ranking used to pick the metrics. At most `N` metrics are
ever taken from it, even if a server returns more. With `--limit 0` on a
backend that lists 10 000 or more metric names, only the 10 000 with the most
series are analysed, and a warning says so.

Cost: Prometheus computes it from the in-memory head block index;
VictoriaMetrics from its per-day inverted index. Neither touches samples.

If this call fails, the run stops with an error unless metrics were named
explicitly; then it continues with the series strategy and a warning.

## 3. Per-metric calls

Each metric is handled by one of `C` workers, one metric per worker at a time,
and each worker sends its requests one after another. At most `C` requests are
therefore in flight from the client at any moment, on top of none from steps 1
and 2, which complete before step 3 starts.

A metric whose calls fail is reported with a warning. If the TSDB status in
step 2 listed a series count for it, it also stays in the results with that
count, marked incomplete, so a metric too large to fetch does not drop out of
the ranking. A listed metric that turns out to have no series is left out of
the results with a warning that explains why.

### 3a. Series strategy (Prometheus, or an unidentified backend)

`POST /api/v1/series` with a form body:

```
match[]={__name__="<metric>"}
start=<unix seconds of now − lookback>
end=<unix seconds of now>
limit=<max + 1>
```

One request per metric. The selector is always a single equality matcher on
the metric name; the name is written as an escaped string literal, so quotes,
backslashes and non-ASCII characters cannot change the selector. The response
is decoded as a stream, one series at a time.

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
`--concurrency`.

Prometheus versions that do not implement `limit` on `/api/v1/series` return
every matching series. The tool still stops reading after the cap and closes
the connection, but it cannot stop the server from having built the whole
response.

### 3b. Summary strategy (VictoriaMetrics)

VictoriaMetrics rejects `/api/v1/series` with HTTP 422 when a selector matches
more than `-search.maxSeries` (default 30 000) series, so large metrics are
analysed with its server-side TSDB status aggregation instead. Per metric
(steps 3 and 4 are done label by label):

1. `GET /api/v1/status/tsdb?match[]={__name__="<metric>"}&topN=T` — once.
   Gives the metric's series count, series per label, distinct values per
   label and the top `T` `name=value` pairs by series count. A metric with
   zero series ends here.
2. For each label, the tool first checks whether the pairs from step 1 already
   hold the label's whole distribution: as many values as the label has
   distinct values, with counts summing to the series that carry the label.
   This is normally the case for low-cardinality labels such as `code`,
   `method` or `env`, and such a label costs no further request. The check is
   skipped for the whole metric when a label name contains `=`, because the
   pairs could then not be split reliably.
3. `GET /api/v1/status/tsdb?match[]={__name__="<metric>"}&topN=T&focusLabel=<label>`
   — once per label that step 2 did not cover. Gives the label's top `T`
   values by series count.
4. `GET /api/v1/label/<label>/values?match[]={__name__="<metric>"}&start=…&end=…&limit=S`
   — once per label from step 3 that has more distinct values than step 3
   returned. Gives up to `S` further values used for pattern detection. A
   failure here is a warning only.

The label name is escaped as a single path segment (including `.` and `..`),
so it cannot address a different endpoint. Each list in a TSDB status
response is cut to `T` entries, and each label values response to `S`, even if
the server returns more. A label is analysed only when it appears in both
the series-per-label and the distinct-values-per-label list; one missing from
either has an unknown count and is left out with a warning. This caps the
number of labels per metric at `T`. When either list comes back with `T`
entries, a warning says that only the labels the backend listed were
analysed.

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

All responses of the calls in sections 1, 2 and 3b are read through a
64 MiB limit.

## Worst-case request count

Series strategy:

```
requests = 2 + M
```

Summary strategy, with `L` the number of labels of a metric (at most `T`) and
`F` the number of those not covered by the pairs (`F ≤ L`):

```
requests = 2 + Σ over metrics (1 + F + labels needing a value sample)
         ≤ 2 + Σ over metrics (1 + 2F)
         ≤ 2 + M × (1 + 2T)
```

With the defaults (`T` = 100) that is at most 201 requests per metric. A
typical metric with 10 labels, 2 of them high-cardinality, costs 5. The
default `--limit 20` run against Prometheus is 22 requests.

## Never sent

- No `/api/v1/query` or `/api/v1/query_range`: no PromQL is evaluated and no
  samples are read.
- No `match[]` without a metric-name equality matcher, and no regular
  expression over `__name__`.
- No series, label values or TSDB status request without a server-side limit
  or top-N, and no series or label values request without a time window.
  (Build info takes no parameters and returns a constant.)
- No writes: no remote write, no `/api/v1/import`, no delete.
- No admin API (`/api/v1/admin/...`, snapshots, reload, quit).
- No `/api/v1/targets`, `/api/v1/metadata`, `/federate` or other endpoints.
- No followed redirects: a 3xx answer to any call is reported as an error.

Server-provided text is bounded and has its control characters replaced
before it reaches an error or a warning: 300 bytes for an error message or a
metric name the backend sent, 1 024 bytes for a whole warning. User
information in the base URL is never printed, whether or not the URL parses.

## `--source scrape`

For a URL target the tool sends one `GET` to the URL given — with user
information, if any, moved into an `Authorization` header — using the
`Accept` header Prometheus 3 sends for text formats, and reads at most
256 MiB of (decompressed) response. Up to five redirects are followed, and
only to the same scheme and host, so a scrape is at most six requests. File
and stdin targets involve no network at all.

The tool does not build this URL: pointing it at an expensive endpoint, such
as `/federate` with a broad `match[]`, is the caller's choice.
