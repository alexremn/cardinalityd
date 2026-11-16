## cardinalityd budget: FAIL

15 denied, 3 warned, 2 waived, 0 incomplete.

- Budget: `testdata/check.budget.yaml` (version 1)
- Report: `scrape stdin`, generated `2026-11-14T12:00:00Z`: 487 of 487 series analysed in 14 metrics
- Baseline: `scrape stdin`, generated `2026-11-14T12:00:00Z`: 487 of 487 series analysed in 14 metrics

### Violations

| Rule | Metric | Label | Owner | Finding | Actual | Limit |
|---|---|---|---|---|--:|--:|
| max_label_values | `fixture_cpu_seconds_total` | `pod` |  |  | 64 | 50 |
| max_label_values | `fixture_cpu_seconds_total` | `trace_id` |  |  | 64 | 50 |
| max_label_values | `fixture_http_requests_total` | `client_ip` |  |  | 120 | 50 |
| max_label_values | `fixture_http_requests_total` | `path` |  |  | 120 | 50 |
| max_label_values | `fixture_http_requests_total` | `request_id` |  |  | 120 | 50 |
| label_not_allowed | `fixture_http_requests_total` | `client_ip` |  |  |  |  |
| label_not_allowed | `fixture_http_requests_total` | `path` |  |  |  |  |
| label_not_allowed | `fixture_http_requests_total` | `request_id` |  |  |  |  |
| finding | `fixture_cpu_seconds_total` | `trace_id` |  | `hex-id` (85%) |  |  |
| finding | `fixture_http_requests_total` | `client_ip` |  | `ip-address` (85%) |  |  |
| finding | `fixture_http_requests_total` | `path` |  | `path-with-id` (85%) |  |  |
| finding | `fixture_http_requests_total` | `request_id` |  | `uuid` (95%) |  |  |
| finding | `fixture_queue_depth` | `enqueued_at` |  | `timestamp` (75%) |  |  |
| finding | `fixture_queue_depth` | `job_id` |  | `numeric-id` (63%) |  |  |
| total_max_series |  |  |  |  | 487 | 400 |

### Warned

| Rule | Metric | Label | Owner | Finding | Actual | Limit |
|---|---|---|---|---|--:|--:|
| new_label | `fixture_cpu_seconds_total` | `trace_id` |  |  |  |  |
| new_label | `fixture_queue_depth` | `enqueued_at` |  |  |  |  |
| new_label | `fixture_queue_depth` | `job_id` |  |  |  |  |

### Waived

| Rule | Metric | Label | Owner | Finding | Reason |
|---|---|---|---|---|---|
| finding | `fixture_cpu_seconds_total` | `pod` |  | `pod-suffix` (90%) | `pods are bounded on this host` |
| new_label | `fixture_cpu_seconds_total` | `pod` |  |  | `pods are bounded on this host` |

7 pre-existing findings on labels that have findings in the baseline too were not judged.

### Waivers not applied

| Status | Metric | Label | Expires | Reason |
|---|---|---|---|---|
| expired | `fixture_queue_depth` | `job_id` | 2026-01-01 | `accepted until the queue rewrite` |

### Rules that matched no metric

- `debug_*`
