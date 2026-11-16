## cardinalityd diff

- **Base:** `scrape stdin`, generated `2026-11-14T12:00:00Z`: 487 series, 487 analysed
- **Head:** `scrape stdin`, generated `2026-11-14T12:00:00Z`: 487 series, 487 analysed
- **Change:** 0 series, 0 analysed, $0.00/month estimated
- **Metrics:** 3 changed, 0 added, 0 removed, 11 unchanged
- **Labels:** 7 added, 0 removed on the metrics both reports have
- **Findings:** 7 added, 0 resolved

### Metrics

| Metric / label | Status | Base | Head | Delta |
|:---|:---|---:|---:|---:|
| `fixture_cpu_seconds_total` | `changed` | 64 | 64 | 0 |
| ↳ `pod` | `added` | - | 64 | +64 |
| ↳ `trace_id` | `added` | - | 64 | +64 |
| `fixture_http_requests_total` | `changed` | 120 | 120 | 0 |
| ↳ `client_ip` | `added` | - | 120 | +120 |
| ↳ `path` | `added` | - | 120 | +120 |
| ↳ `request_id` | `added` | - | 120 | +120 |
| `fixture_queue_depth` | `changed` | 8 | 8 | 0 |
| ↳ `enqueued_at` | `added` | - | 8 | +8 |
| ↳ `job_id` | `added` | - | 8 | +8 |

The numbers are series for a metric and distinct values for a label; ~ marks an estimate.

### Findings added

| Metric | Label | Finding | Confidence | Distinct values |
|:---|:---|:---|---:|---:|
| `fixture_http_requests_total` | `request_id` | `uuid` | 95% | 120 |
| `fixture_cpu_seconds_total` | `pod` | `pod-suffix` | 90% | 64 |
| `fixture_http_requests_total` | `client_ip` | `ip-address` | 85% | 120 |
| `fixture_http_requests_total` | `path` | `path-with-id` | 85% | 120 |
| `fixture_cpu_seconds_total` | `trace_id` | `hex-id` | 85% | 64 |
| `fixture_queue_depth` | `enqueued_at` | `timestamp` | 75% | 8 |
| `fixture_queue_depth` | `job_id` | `numeric-id` | 63% | 8 |
