# Cardinality budgets

A budget file in the repository says how large the metrics of a service may
be and which changes to them need a review: caps on series, distinct label
values and cost, the labels a metric may have, and which findings are
accepted. `cardinalityd check` judges a report against it and exits with
code 4 when the budget is violated. `cardinalityd diff` shows what changed
between two reports, and `cardinalityd budget init` writes a starter budget
from a report.

All three commands read local files (reports, as `analyze --format json`
writes them, and for `check` a budget) and stdin, and nothing else: they
send no request (see [API_CALLS.md](API_CALLS.md)). A report is input from
outside: in a pull-request gate its metric names, label names and label
values come from the code under review, and every command treats them as
untrusted.

The examples on this page are real output of the binary on the demo
fixture, the same reports `make gate` writes to `bin/gate/` (a base, an
unchanged head, and a mutated head in which three metrics gained seven
unbounded labels). The binary was a development build of v0.2.0, and the
`tool.version` of the JSON below shows that release instead of the
`git describe` text such a build prints; dates and timings are those of
the run.

## Two ways to use it

**The pull-request gate.** A pull request changes code, and cardinality
only shows when that code runs. So CI starts the service built from the
base commit and from the head commit of the pull request, in the same job,
exercises each the same way, and captures a report of each:
`analyze --source scrape` on its `/metrics` endpoint, or `--source otlp` on
an OpenTelemetry Collector file. Then

```sh
cardinalityd check --budget cardinality-budget.yaml --report head.json --baseline base.json
```

judges the head against the budget and against the base. Capturing both in
the same job needs no stored baseline, and the baseline always matches the
base commit.

CI traffic is synthetic, so the absolute counts are small: a label that
would hold five million values in production holds fifty in CI. Size caps
cannot catch it there. What does catch it:

- **new findings**: the heuristics flag ID-shaped values while they still
  have few of them (two UUIDs are a finding at 68 % confidence), and a
  finding the base already has is not judged again;
- **new labels and new metrics** relative to the base: independent of
  traffic, and the only signal for an unbounded label whose values do not
  look like IDs;
- **small value caps** per label, sized for the test run.

**The nightly production guard.** A scheduled job reads production through
the Prometheus HTTP API and checks it against size and cost caps, without
a baseline:

```sh
cardinalityd analyze --source prom-api --target http://prometheus:9090 --format json > production.json
cardinalityd check --budget cardinality-budget.yaml --report production.json --no-baseline
```

By default `analyze --source prom-api` analyses the 20 largest metrics
only, so the per-metric caps are judged for those; the totals cover every
series the backend counts (see [What could not be judged](#what-could-not-be-judged)).

## The budget file

YAML, one document, at most 8 MiB, always passed with `--budget`; there is
no default path. The example below is
[examples/cardinality-budget.yaml](../examples/cardinality-budget.yaml):

```yaml
version: 1

pricing: selfhosted            # the provider the cost caps below are in; required with any cost cap

defaults:                      # every metric; a rule below overrides the caps field by field
  max_series: 10000            # per metric
  max_label_values: 200        # distinct values per label
  findings: deny               # deny | warn | allow
  min_confidence: 0.5
  new_metrics: allow           # relative to --baseline
  new_labels: deny             # relative to --baseline
  ignore_labels: [job, instance]   # labels no rule judges; * is a wildcard

total:
  max_series: 2000000
  max_monthly_cost_usd: 500

metrics:                       # first match wins
  - match: "http_server_request_duration_seconds_*"
    max_series: 50000
    labels:
      allowed: [method, route, status, le]   # any other label violates
      max_values: { route: 300 }
  - match: "debug_*"
    ignore: true

# Owners need reports built with --teams: without them check refuses the
# budget. Remove the # marks of the four lines below to use them.
# owners:
#   - owner: payments
#     max_series: 300000
#     max_monthly_cost_usd: 120

growth:                        # relative to --baseline; sized for a production report
  max_series_increase_percent: 10
  max_series_increase: 5000

waivers:                       # with label: a finding, a new label or one outside allowed;
                               # without: a new metric. A waiver never lifts a cap
  - metric: http_requests_total
    label: path
    reason: "legacy route, tracked in OPS-123"
    expires: 2027-03-01
```

Its `owners` section is commented out. Active, it would make the example
unusable with every capture this page shows: none of them is built with
`--teams`, and `check` refuses a budget with owners on a report without
them. Remove the `#` marks of those four lines for reports built with
`--teams`.

The budget of the demo fixture,
[demo/cardinality-budget.yaml](../demo/cardinality-budget.yaml), is one for
a pull-request gate: its caps only bound size, and what fails a pull
request is what it adds:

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

### Keys

The types are defined under [Strict values](#strict-values). A level is
`deny` (the violation fails the check), `warn` (it is reported and the
check passes) or `allow` (the rule is off).

| Key | Type | Default | Meaning |
|---|---|---|---|
| `version` | count | required | Must be `1`. |
| `pricing` | text | none | The pricing provider the cost caps are in, such as `selfhosted`, `datadog` or `grafana-cloud`. Required when any `max_monthly_cost_usd` is set; then `check` refuses a report priced with another provider. |
| `defaults.max_series` | count, at least 1 | no cap | Series of each metric. |
| `defaults.max_label_values` | count, at least 1 | no cap | Distinct values of each label of each metric. |
| `defaults.findings` | level | `deny` | Level of the rule `finding`. |
| `defaults.min_confidence` | amount, above 0 and below 1 | none: every finding of the report counts | Findings with a lower confidence are not judged, and do not make a finding of the baseline pre-existing. |
| `defaults.new_metrics` | level | `allow` | Level of the rule `new_metric`. |
| `defaults.new_labels` | level | `deny` | Level of the rule `new_label`. |
| `defaults.ignore_labels` | list of at most 100 patterns, each 1 to 1,024 bytes with at most 16 `*`, no repeats | none | Labels that no per-label rule judges, on every metric. A label that a rule names in `labels.allowed` or `labels.max_values` must not match one of them: that entry could never apply, and the file is refused. |
| `total.max_series` | count, at least 1 | no cap | `summary.total_series` of the report. |
| `total.max_monthly_cost_usd` | amount, above 0 | no cap | The estimated monthly cost of all the report's series. |
| `metrics` | list of rules | none | Rules for metrics by name; the first whose `match` matches governs the metric. |
| `metrics[].match` | pattern, 1 to 1,024 bytes with at most 16 `*` | required | Two rules with the same `match` are an error: the second could never apply. |
| `metrics[].ignore` | `true` or `false` | `false` | `true` skips the metric in every per-metric and per-label rule. It cannot be combined with `max_series` or `labels`. |
| `metrics[].max_series` | count, at least 1 | `defaults.max_series` | Series of each metric the rule governs. |
| `metrics[].labels.allowed` | list of label names, each 1 to 1,024 bytes, no repeats | absent: any label | When present, even empty, only these labels may exist on the metric. |
| `metrics[].labels.max_values` | mapping of label name (1 to 1,024 bytes) to count, at least 1 | absent | Distinct values of that label; a label not in it gets `defaults.max_label_values`. |
| `owners` | list | none | Caps per owner. Needs a report built with `--teams`. |
| `owners[].owner` | text, 1 to 1,024 bytes, no repeats | required | An owner as the report's `owners` list names it. |
| `owners[].max_series` | count, at least 1 | no cap | Series of the owner. Each owner needs this cap, the next, or both. |
| `owners[].max_monthly_cost_usd` | amount, above 0 | no cap | Estimated monthly cost of the owner's series. |
| `growth.max_series_increase` | count | no cap | Series the report may have more than the baseline, both by `summary.total_series`. |
| `growth.max_series_increase_percent` | amount | no cap | The same increase in percent of the baseline's series. |
| `waivers` | list | none | Judgements to accept; see [Waivers](#waivers). |
| `waivers[].metric` | exact metric name, 1 to 1,024 bytes | required | Not a pattern. |
| `waivers[].label` | exact label name, 1 to 1,024 bytes | absent | With a label, the waiver is for that label of the metric; without, for the metric. |
| `waivers[].reason` | text, not blank, at most 1,024 bytes | required | Why the violation is accepted. It is shown wherever the waiver applies. |
| `waivers[].expires` | date | never | The last day the waiver applies, in UTC. |

A metric without a rule gets the defaults. A rule overrides the defaults
field by field: its `max_series` replaces `defaults.max_series`, and each
label in its `labels.max_values` replaces `defaults.max_label_values` for
that label; every other cap stays the default. A rule with only `match` is
valid: it applies the defaults, and it budgets the metric for `new_metric`
when it is literal (below).

**Patterns.** `match` and `ignore_labels` use the pattern syntax of the
ownership file: `*` matches any run of characters, and every other
character is literal. There is no escape, so a `*` in a name cannot be
matched on its own. A `match` without `*` is a *literal* rule and matches
exactly one name.

**First match wins.** A metric is governed by the first rule in file order
whose `match` matches its name, literal or not: a literal rule at position
7 loses to a wildcard rule at position 3 that also matches. Literal rules
are looked up by name rather than scanned: a test counts the lookups, and
`make scale` measures 20,000 literal rules against 20,000 metrics at
1.6 ms on the development machine. A metric
is matched against every wildcard rule before its literal one, and every
label against every `ignore_labels` pattern, which is why a budget has at
most 1,000 wildcard rules and 100 `ignore_labels` patterns.

**`ignore: true`** takes the metric out of every per-metric and per-label
rule: caps, `label_not_allowed`, `finding`, `new_metric` and `new_label`.
It is counted in `summary.metrics_ignored`, and it still counts in the
totals, the owners and the growth, which come from the report's own totals.

**`ignore_labels`** takes a label out of every per-label rule of every
metric: `max_label_values`, `label_not_allowed`, `finding` and
`new_label`. This is how one budget serves both a scrape report and a
`prom-api` report, whose series also carry the labels of their targets,
such as `job`, `instance` and `pod`.

**`pricing`** names the provider whose prices the cost caps are written
in. A report states the provider it was priced with (`--pricing` of
`analyze`, `selfhosted` by default), and a cap in one provider's prices
compared with a cost in another's would mean nothing, so `check` refuses
the pair. Without a cost cap the key is optional and not compared.

### Strict values

The YAML library alone is lenient in ways that would switch a rule off: it
truncates `1.5` into an integer, reads `010` as octal, turns `-1` into a
huge or a zero unsigned number depending on the CPU, and decodes a null as
if the key were absent. A typo must not switch a rule off, so every value is
accepted only in the one way it is written above:

| Type | Accepted | Refused, for example |
|---|---|---|
| count | an unquoted whole number written with the digits 0 to 9 only, without a leading zero, up to 18,446,744,073,709,551,615 | `1.0`, `1e6`, `-1`, `+1`, `010`, `0x10`, `1_000`, `"5"` |
| amount | an unquoted number written as digits, optionally followed by a point and more digits, such as `500` or `0.5` | `.5`, `5.`, `1e3`, `-1`, `.inf`, `.nan`, `"0.5"` |
| level | `deny`, `warn` or `allow`, quoted or not | `Deny`, `deny!` |
| date | `YYYY-MM-DD` of a day that exists, quoted or not | `2027-3-1`, `2027-02-30`, `2027-03-01T00:00:00Z` |
| `true` or `false` | unquoted `true` or `false` (the YAML library reads `True`, `TRUE`, `False` and `FALSE` the same) | `yes`, `on`, `"true"` |

And everywhere in the file:

- **No null.** An empty value (`allowed:`), `~` and `null` are errors, as a
  value, a list item or a key: `allowed:` must not silently mean "no
  restriction" when `allowed: []` means "no label". Write `[]` or `{}` for
  an empty list or mapping.
- Unknown keys, repeated keys, YAML aliases, merge keys (`<<`), explicit
  tags (`!!int 5`) and a second document are errors. No file the tool
  reads accepts YAML aliases: neither the budget file, nor the ownership
  file of `--teams`, nor a `--prices` file.
- `version` is checked before anything else, so a file written for a later
  version is refused with its version rather than with what this release
  does not know.
- Only counts, amounts, levels, dates and `true`/`false` are strict about
  how they are written. A key whose value is text (`pricing`, `match`,
  label names, `owner`, `metric`, `label`, `reason`) takes an unquoted
  scalar as its text: `owner: 2024` is the owner named "2024", and
  `reason: true` the reason "true".

An error names the place: a value of the wrong type by its line; a null,
an alias, a tag or an oversized list or mapping by its key and line; a
rule between keys, such as a cap below 1 or a repeated `match`, by its key.
Real messages (each after `error: read budget "<file>": `):

```
line 3: "1.0" is not a whole number written with digits only, such as 10000
line 3: the quoted text "5" is not a whole number written with digits only, such as 10000
metrics[0].labels.allowed (line 5): a value is missing: an empty value, ~ and null are not allowed; write [] or {} for an empty list or mapping
line 5: "2027-02-30" is not a date written as YYYY-MM-DD of a day that exists
defaults.max_series: must be at least 1
metrics[1].match: "foo" is also the match of metrics[0], so this rule could never apply
pricing: is required with a max_monthly_cost_usd cap: name the provider the reports are priced with, such as selfhosted
version 2 is not supported: this cardinalityd reads version 1
```

An unknown key, here `max_seris` under `defaults`:

```
$ cardinalityd check --budget typo-budget.yaml --report bin/gate/head.json --no-baseline
error: read budget "typo-budget.yaml": line 3: unknown key "max_seris"
```

### Limits

The budget file is editable in a pull request, so its size is bounded, and
the sizes of its mappings and lists are checked on the parsed file before
it is decoded: the YAML library's check for repeated keys compares every
key of a mapping with every other. Each limit is an error when exceeded.

| What | Limit |
|---|---|
| The file | 8 MiB |
| `metrics` rules | 20,000, of which at most 1,000 have a `*` in `match` |
| `waivers` | 20,000 |
| `owners` | 10,000 |
| `ignore_labels` | 100 patterns |
| `*` in one pattern (`match` or an `ignore_labels` entry) | 16, since each part between two stars is searched for in the rest of the name |
| One `labels.allowed` list, one `labels.max_values` mapping | 1,000 entries each |
| A name or pattern: `match`, an `ignore_labels` pattern, an item of `labels.allowed`, a key of `labels.max_values`, `owners[].owner`, a waiver's `metric` and `label` | 1,024 bytes, the most a report may hold |
| A waiver's `reason` | 1,024 bytes |
| Any list in the file | 20,000 items |
| Any mapping other than `max_values` | 8 keys, the most any part of the file has; more is a mistake ("look for unknown or repeated keys") |

## Rules

Every violation names its rule:

| Rule | Judges | Fires when | Level | Waiver |
|---|---|---|---|---|
| `max_series` | a metric | its series are more than its cap: the rule's `max_series`, else `defaults.max_series` | deny | no |
| `max_label_values` | a label of a metric | its distinct values are more than its cap: the rule's `labels.max_values` for the label, else `defaults.max_label_values` | deny | no |
| `label_not_allowed` | a label of a metric | the metric's rule has `labels.allowed` and the label is not in it | deny | with `label` |
| `finding` | a finding (metric, label, heuristic) | the report has the finding, with a confidence of at least `defaults.min_confidence`, and it is not pre-existing | `defaults.findings` | with `label` |
| `new_metric` | a metric | a baseline is given, it lacks the metric, and the metric's rule is not literal | `defaults.new_metrics` | without `label` |
| `new_label` | a label of a metric | a baseline is given, it has the metric without the label, and the label is not budgeted | `defaults.new_labels` | with `label` |
| `total_max_series` | the report | `summary.total_series` is more than `total.max_series` | deny | no |
| `total_max_monthly_cost_usd` | the report | the total cost is more than `total.max_monthly_cost_usd` | deny | no |
| `owner_max_series` | an owner | the owner's series are more than its `max_series` | deny | no |
| `owner_max_monthly_cost_usd` | an owner | the owner's estimated cost is more than its `max_monthly_cost_usd` | deny | no |
| `growth_max_series_increase` | the report | a baseline is given, and the report's `total_series` exceeds the baseline's by more than the cap | deny | no |
| `growth_max_series_increase_percent` | the report | a baseline is given, and that increase in percent of the baseline's `total_series` is more than the cap | deny | no |

Every cap is a separate rule: with both growth caps set, exceeding either
is a violation, and a decrease never is. The rules on one label fire
independently, with one exception: a label that is not allowed is not also
a new label. Numbers are compared as the report states them, estimates
included: a label's distinct values are an estimate when the report says
`distinct_values_exact: false` (a label read from series with more than
100,000 values), and the message then says "about".
A violation of a cap carries `actual` and `limit` in the rule's unit:
series, distinct values, dollars a month, or percent for
`growth_max_series_increase_percent`.

The rules `new_metric`, `new_label` and the two growth caps need a
baseline. When a budget switches any of them on, `check` skips them only
when it is asked to with `--no-baseline` (see [check](#check)).

### Pre-existing findings

With a baseline, a finding on a metric and label for which the baseline
also has a finding, with a confidence of at least `defaults.min_confidence`,
is *pre-existing*: whatever the heuristic, it is not a violation. Such
findings are counted in `summary.preexisting_findings`; the table and
Markdown formats say in one line how many there were, and JSON has the
number in `summary`. A pull request must not fail for what is already on
its base branch.

Without a baseline every finding counts, which is what the nightly guard
and the waivers are for. Findings on an ignored metric or label are neither
judged nor counted. The report itself holds only the findings at or above
the `--min-confidence` of `analyze` (0.5 by default), so a lower
`defaults.min_confidence` has no effect on such a report.

### Budgeted metrics and labels

Writing a metric or a label into the budget is the review that `new_metric`
and `new_label` ask for:

- A metric whose rule is literal (its `match` has no `*`) is exempt from
  `new_metric`. A metric governed by a wildcard rule is not: a rule written
  for a family of metrics must not approve its future members.
- A label named in its metric's rule, in `labels.allowed` or in
  `labels.max_values`, is exempt from `new_label`. A rule with an
  `allowed` list leaves no label to `new_label`: a label outside the list
  violates `label_not_allowed` instead.
- The labels of a new metric are not new labels: `new_label` is about a
  label added to a metric the baseline already has.

The baseline rules compare the two reports as `diff` does: a new metric is
one `diff` lists as added, a new label one it lists as added on a metric it
lists as changed.

### Growth

Both growth caps compare `summary.total_series` of the report with that of
the baseline. In a pull-request gate both are counts of a test run; the
caps are meant for a production report checked against an earlier
production report given as `--baseline`. A baseline with 0 series makes
any increase a violation of the cap in percent; its message says that the
baseline had no series, and it has no `actual`.

### Total cost

The total cost is `summary.total_estimated_monthly_cost_usd` of the report,
the estimated cost of `total_series`, where `estimated_monthly_cost_usd` is
the cost of the analysed series only. A report written by v0.1.0 lacks the
field; then `check` uses `estimated_monthly_cost_usd`, and when that report
also analysed only part of its series, a warning says that the cap was
judged on the cost of the analysed series.

### What could not be judged

What `check` could not judge is never silently a pass. It is listed under
`incomplete`, one entry each, with a kind:

| Kind | When | What it means |
|---|---|---|
| `coverage` | the report analysed only part of its source's series (`summary.analyzed_series` is below `summary.total_series`) | The per-metric, per-label and owner rules were judged for the analysed metrics only; metrics outside the report were not checked. One entry. |
| `metric` | a metric that is not ignored is `complete: false` in the report | Its violations are reported as usual, but its caps and findings were judged on part of it. One entry per metric. |
| `baseline` | a new metric, while the baseline analysed only part of its series; or a new label, on a metric that is incomplete in the baseline | The metric or label may only have been outside what the baseline analysed. One entry per metric or label, instead of a violation. |

Incomplete entries do not fail the check. With `--strict`, a check that
passes with any incomplete entry, or with any warning of its own, exits
with code 3. Rules skipped with `--no-baseline` are neither: the flag is
the explicit statement to skip them, and the verdict line says `baseline
rules skipped`, so `--strict --no-baseline` exits 0 when nothing else is
open. A report that analysed fewer series than its source counts, such as
a `prom-api` report of the default 20 largest metrics on a backend with
more, has the `coverage` entry, so with `--strict` its check exits 3 when
it passes; a violated budget still exits 4. A report that covers its whole
source, such as `--limit 0` on a backend whose metrics it all analyses,
has no such entry (the end-to-end tests assert that). Without `--strict`,
read `incomplete`.

The warnings of the check are plain sentences in a fixed order, each only
when it applies:

- the report has warnings of its own (how many), and the same for the
  baseline;
- fewer than half of the report's metrics are in the baseline, so the
  labels of the others could not be compared; or fewer than half of the
  baseline's metrics are in the report, so the capture of the report may
  be incomplete;
- a baseline was given, but the budget has no rule relative to a baseline,
  so it was not used, or only decided which findings were already there;
- an owner of the budget is not in the report, so its caps were not
  checked;
- the report has no total cost and analysed only part of its series, so a
  total cost cap was judged on the cost of the analysed series;
- the budget ignores every metric of the report, or `ignore_labels`
  matches every label of the metrics checked, so no per-metric or
  per-label rule judged anything.

## Waivers

A waiver accepts a judgement, never a number. It applies to `finding`,
`new_label`, `label_not_allowed` and `new_metric` only: a cap is lifted by
raising the cap.

- With `label`, a waiver applies to `finding`, `new_label` and
  `label_not_allowed` on that label of that metric, whatever the heuristic
  of a finding.
- Without `label`, it applies to `new_metric` on that metric and to nothing
  else: a waiver for a whole metric must not quietly accept every label
  added to it later.
- `metric` and `label` are exact names, not patterns.
- `expires` is the last day the waiver applies: it applies through the end
  of that day in UTC, and from the first second of the next day it is
  expired and applies no more. Without `expires` it does not expire.
- A violation is waived by the first unexpired waiver in file order that
  matches it. It stays in the result, marked `waived`, with that waiver's
  reason, and does not count against the check.

The result lists every waiver in file order with `matched`, the number of
violations and pre-existing findings it matches, whether or not an earlier
waiver already accepts them, and a status:

| Status | When |
|---|---|
| `applied` | not expired, and `matched` is above 0 |
| `unused` | not expired, and `matched` is 0: it matches no violation and no pre-existing finding |
| `expired` | past its date; `matched` is then what it would cover |

A pre-existing finding is no violation, but its waiver counts it: in a
pull-request gate the waiver of a finding the base already has is
`applied`, since it is what lets the same budget pass a run without a
baseline, such as the nightly guard. Unused and expired waivers never fail
the check and are not warnings; the table and Markdown formats list them
under "Waivers not applied".

The budget of the test goldens
([internal/cli/testdata/check.budget.yaml](../internal/cli/testdata/check.budget.yaml))
has three waivers. Checked on the mutated head of `make gate`, the JSON
result lists them as below (cut at `…`): the first is for a finding the
base has too, the second expired on 2026-01-01 and would cover a finding
and a new label, and the third accepts a finding and a new label.

```
$ cardinalityd check --budget internal/cli/testdata/check.budget.yaml --report bin/gate/mutated.json --baseline bin/gate/base.json --format json
…
  "waivers": [
    {
      "metric": "fixture_uuid_requests_total",
      "label": "request_id",
      "reason": "known, tracked in OPS-1",
      "status": "applied",
      "matched": 1
    },
    {
      "metric": "fixture_queue_depth",
      "label": "job_id",
      "reason": "accepted until the queue rewrite",
      "expires": "2026-01-01",
      "status": "expired",
      "matched": 2
    },
    {
      "metric": "fixture_cpu_seconds_total",
      "label": "pod",
      "reason": "pods are bounded on this host",
      "status": "applied",
      "matched": 2
    }
  ],
…
```

## `check`

```
cardinalityd check --budget FILE --report FILE|- [--baseline FILE|- | --no-baseline]
                   [--format table|json|markdown|github] [--limit N] [--strict]
```

| Flag | Default | |
|---|---|---|
| `--budget` | required | The budget file. |
| `--report` | required | The report to check, or `-` for stdin. |
| `--baseline` | | The report to compare with, such as one of the base commit, or `-` for stdin. |
| `--no-baseline` | off | Skip the rules relative to a baseline; the result lists them in `skipped_rules`. |
| `--format` | `table` | `table`, `json`, `markdown` or `github`. |
| `--limit` | `50` | Entries of each list that `table`, `markdown` and `github` show; `0` for all. JSON is not cut by it, only by the bound of 10,000 entries (see the JSON format). Where a list is cut, the output says how many were left out. |
| `--strict` | off | After the output, exit with code 3 if the check passed with incomplete entries or warnings. |

`check` reads the budget, the report and the baseline, and nothing else.
The time it runs is `evaluated_at` of the result, and the instant waiver
expiry is judged at. With `--format json` and `--format github`, the
warnings of the check also go to stderr as `warning: …` lines.

**A budget with rules relative to a baseline needs `--baseline` or
`--no-baseline`.** Without either, `check` stops with a usage error that
names the rules. The default `new_labels: deny` is such a rule, so this
holds for a budget that does not mention baselines at all: a gate must not
skip a rule without being told to.

```
$ cardinalityd check --budget demo/cardinality-budget.yaml --report bin/gate/mutated.json
error: the budget has rules relative to a baseline (new_metric, new_label): pass --baseline with a report of the base, or --no-baseline to skip them
Run 'cardinalityd --help' for usage.
```

Other usage errors (exit code 2): `--budget` or `--report` missing, a
positional argument, an unknown `--format`, a negative `--limit`, `-` for
both `--report` and `--baseline`, `--baseline` together with
`--no-baseline`, and `--report` and `--baseline` naming the same file (by
path, or the same file under two paths).

**Inputs it refuses.** These are errors (exit code 1), because a check of
them would be meaningless; each message says what to do:

| Input | Why | Message |
|---|---|---|
| A report with no metrics | A service that did not start must not pass the gate. | `the report has no metrics, so there is nothing to check: make sure the service ran and exposed its metrics when the report was taken` |
| A baseline with no metrics | Every metric and label of the report would count as new, and the gate's signal for new labels would be silent. | `the baseline has no metrics, so every metric and label would count as new: take the baseline from the base commit the same way as the report, or pass --no-baseline` |
| A baseline from another kind of source than the report | Their series counts differ. | `the baseline and the report were read from different kinds of source ("scrape" and "otlp"), whose series counts differ: take both reports from the same kind of source` |
| A baseline that has no metric in common with the report | Every metric would be new, and so no label could be. | `the baseline and the report have no metric in common, so they do not describe the same service or one capture failed: take both reports from the same service, the same way, or pass --no-baseline when the change replaces every metric` |
| A cost cap, and a report priced with another provider than the budget's `pricing` | The cap would be measured in other prices. | `the budget's cost caps are in "selfhosted" prices but the report was priced with "datadog": build the report with the pricing provider "selfhosted", or change pricing in the budget` |
| `owners` in the budget, and a report without owners | Owners need a report built with `--teams` from series the tool received itself. | `the budget has owners but the report has no owners: owners need a report built with --teams from series the tool received itself, which VictoriaMetrics and Mimir's cardinality API do not provide; build the report with --teams, or remove owners from the budget` |

A file that cannot be read, a budget that is not valid, and a document that
is not a report (a `diff` or `check` result, another schema version, a
report over a limit of [Reading reports](#reading-reports)) are errors too.

**Exit codes.** The result is written first; then:

| Code | When |
|---|---|
| `0` | Within budget: no violation of level `deny` that is not waived. |
| `4` | The budget is violated: at least one such violation. stderr ends with a line such as `error: the budget is violated: 14 denied violations`. |
| `3` | `--strict` was given, the check passed, and it has incomplete entries or warnings. stderr ends with a line that counts them, such as `error: --strict: the check has 1 incomplete entry`. Violations of level `warn` do not count here, and neither do the rules `--no-baseline` skipped. |
| `2` | A usage error. Nothing is written to stdout. |
| `1` | A file cannot be read or is not valid, or the inputs cannot be judged together. Nothing is written to stdout. |

Codes 1 and 2 are decided before any output. After the output, 4 wins over
3. The errors of every command are printed as at most 50 lines of at most
2,000 characters each, then a line that says how many more there were
(`error: … 10 more lines`): the YAML and JSON libraries quote the input
they stumble on, which a crafted file can make very long.

### Formats

`table`, `markdown` and `json` carry the same result; `github` writes the
verdict line and one annotation per counted or warned violation. In
`table`, `markdown` and `github`, names longer than 120 characters are
shortened, ending in `…`; JSON carries them whole, except inside
`message`, where they are shortened the same way.

**`table`** is for a terminal or a CI log: the verdict with the counts in
the first line (and `baseline rules skipped` when rules were skipped), what
was checked, then the violations that count, the warned ones, the waived
ones with their reasons, the incomplete entries, the count of pre-existing
findings, waivers not applied, rules that matched no metric (a typo in
`match` shows here), skipped rules and warnings. Sections with nothing in
them are left out. Every line starts with fixed text. This is the mutated
head of `make gate`:

```
$ cardinalityd check --budget demo/cardinality-budget.yaml --report bin/gate/mutated.json --baseline bin/gate/base.json
FAIL: 14 denied, 0 warned, 0 waived, 0 incomplete

Budget:   demo/cardinality-budget.yaml (version 1)
Report:   scrape bin/gate/mutated.prom, generated 2026-11-16T16:30:34Z: 1,677 of 1,677 series analysed in 14 metrics
Baseline: scrape bin/gate/base.prom, generated 2026-11-16T16:30:34Z: 1,677 of 1,677 series analysed in 14 metrics

VIOLATIONS
- finding: label "pod" of metric "fixture_cpu_seconds_total" looks unbounded: the "pod-suffix" heuristic flags it with 90% confidence
- finding: label "trace_id" of metric "fixture_cpu_seconds_total" looks unbounded: the "hex-id" heuristic flags it with 85% confidence
- finding: label "client_ip" of metric "fixture_http_requests_total" looks unbounded: the "ip-address" heuristic flags it with 85% confidence
- finding: label "path" of metric "fixture_http_requests_total" looks unbounded: the "path-with-id" heuristic flags it with 85% confidence
- finding: label "request_id" of metric "fixture_http_requests_total" looks unbounded: the "uuid" heuristic flags it with 95% confidence
- finding: label "enqueued_at" of metric "fixture_queue_depth" looks unbounded: the "timestamp" heuristic flags it with 75% confidence
- finding: label "job_id" of metric "fixture_queue_depth" looks unbounded: the "numeric-id" heuristic flags it with 63% confidence
- new_label: label "pod" of metric "fixture_cpu_seconds_total" is new: the baseline has the metric without it
- new_label: label "trace_id" of metric "fixture_cpu_seconds_total" is new: the baseline has the metric without it
- new_label: label "client_ip" of metric "fixture_http_requests_total" is new: the baseline has the metric without it
- new_label: label "path" of metric "fixture_http_requests_total" is new: the baseline has the metric without it
- new_label: label "request_id" of metric "fixture_http_requests_total" is new: the baseline has the metric without it
- new_label: label "enqueued_at" of metric "fixture_queue_depth" is new: the baseline has the metric without it
- new_label: label "job_id" of metric "fixture_queue_depth" is new: the baseline has the metric without it

Pre-existing findings: 7 findings on labels that have findings in the baseline too; they were not judged.
error: the budget is violated: 14 denied violations
```

Each of the seven new labels is reported twice: as a new label, and as a
finding the baseline does not have. The fixture's seven exploding metrics
have their findings in the base too, so those are counted and not judged.
The unchanged head passes:

```
$ cardinalityd check --budget demo/cardinality-budget.yaml --report bin/gate/head.json --baseline bin/gate/base.json
PASS: 0 denied, 0 warned, 0 waived, 0 incomplete

Budget:   demo/cardinality-budget.yaml (version 1)
Report:   scrape bin/gate/head.prom, generated 2026-11-16T16:30:34Z: 1,677 of 1,677 series analysed in 14 metrics
Baseline: scrape bin/gate/base.prom, generated 2026-11-16T16:30:34Z: 1,677 of 1,677 series analysed in 14 metrics

Pre-existing findings: 7 findings on labels that have findings in the baseline too; they were not judged.
```

A budget that makes more rules fire, at both levels, with waivers
([internal/cli/testdata/check.budget.yaml](../internal/cli/testdata/check.budget.yaml),
the budget of the test goldens), cut with `--limit 3`:

```
$ cardinalityd check --budget internal/cli/testdata/check.budget.yaml --report bin/gate/mutated.json --baseline bin/gate/base.json --limit 3
FAIL: 29 denied, 3 warned, 2 waived, 0 incomplete

Budget:   internal/cli/testdata/check.budget.yaml (version 1)
Report:   scrape bin/gate/mutated.prom, generated 2026-11-16T16:30:34Z: 1,677 of 1,677 series analysed in 14 metrics
Baseline: scrape bin/gate/base.prom, generated 2026-11-16T16:30:34Z: 1,677 of 1,677 series analysed in 14 metrics

VIOLATIONS
- max_series: metric "fixture_hex_spans_total" has 200 series, more than the cap of 80
- max_series: metric "fixture_ip_connections" has 200 series, more than the cap of 100
- max_series: metric "fixture_numeric_orders_total" has 200 series, more than the cap of 80
… 26 more violations not shown; `--format json` has all of them

WARNED
- new_label: label "trace_id" of metric "fixture_cpu_seconds_total" is new: the baseline has the metric without it
- new_label: label "enqueued_at" of metric "fixture_queue_depth" is new: the baseline has the metric without it
- new_label: label "job_id" of metric "fixture_queue_depth" is new: the baseline has the metric without it

WAIVED
- finding: label "pod" of metric "fixture_cpu_seconds_total" looks unbounded: the "pod-suffix" heuristic flags it with 90% confidence (waiver: pods are bounded on this host)
- new_label: label "pod" of metric "fixture_cpu_seconds_total" is new: the baseline has the metric without it (waiver: pods are bounded on this host)

Pre-existing findings: 7 findings on labels that have findings in the baseline too; they were not judged.

WAIVERS NOT APPLIED
- expired 2026-01-01: metric "fixture_queue_depth", label "job_id" (accepted until the queue rewrite)

RULES THAT MATCHED NO METRIC
- "debug_*"
error: the budget is violated: 29 denied violations
```

A check that passes but could not judge everything, here of a report that
analysed two metrics of the fixture with `--metric`, as a top-N report of
`prom-api` analyses only part of its source:

```
$ cardinalityd analyze --source scrape --target bin/gate/head.prom --metric fixture_uuid_requests_total --metric fixture_queue_depth --format json > partial.json
$ cardinalityd check --budget nightly-budget.yaml --report partial.json --no-baseline --strict
PASS: 0 denied, 0 warned, 1 waived, 1 incomplete; baseline rules skipped

Budget:   nightly-budget.yaml (version 1)
Report:   scrape bin/gate/head.prom, generated 2026-11-16T16:39:07Z: 208 of 1,677 series analysed in 2 metrics

WAIVED
- finding: label "request_id" of metric "fixture_uuid_requests_total" looks unbounded: the "uuid" heuristic flags it with 95% confidence (waiver: request IDs are dropped at ingestion, tracked in OPS-7)

INCOMPLETE
- coverage: the report analysed 2 metrics holding 208 of 1,677 series: the per-metric, per-label and owner rules were judged for those only, and metrics outside the report were not checked

BASELINE RULES SKIPPED (--no-baseline)
- new_label
error: --strict: the check has 1 incomplete entry
```

The exit code is 3. `nightly-budget.yaml` there is:

```yaml
version: 1
pricing: selfhosted
defaults:
  max_series: 1000
  max_label_values: 500
total:
  max_series: 5000
  max_monthly_cost_usd: 1
waivers:
  - metric: fixture_uuid_requests_total
    label: request_id
    reason: "request IDs are dropped at ingestion, tracked in OPS-7"
    expires: 2030-12-31
```

**`markdown`** is the same content for a GitHub job summary or a
pull-request comment. The first line is a heading with the verdict. The
violation tables are built from the fields of each violation (rule, metric,
label, owner, finding, actual, limit), not from its message. Every string
from the budget or the reports, including whole sentences such as warnings
and incomplete entries, is written as a code span, so none of it can become
a link, an image, HTML, a mention that notifies someone, or a broken table;
`|` is escaped in a table cell. The stdout of the mutated head with
`--format markdown --limit 3`:

```markdown
## cardinalityd budget: FAIL

14 denied, 0 warned, 0 waived, 0 incomplete.

- Budget: `demo/cardinality-budget.yaml` (version 1)
- Report: `scrape bin/gate/mutated.prom`, generated `2026-11-16T16:30:34Z`: 1,677 of 1,677 series analysed in 14 metrics
- Baseline: `scrape bin/gate/base.prom`, generated `2026-11-16T16:30:34Z`: 1,677 of 1,677 series analysed in 14 metrics

### Violations

| Rule | Metric | Label | Owner | Finding | Actual | Limit |
|---|---|---|---|---|--:|--:|
| finding | `fixture_cpu_seconds_total` | `pod` |  | `pod-suffix` (90%) |  |  |
| finding | `fixture_cpu_seconds_total` | `trace_id` |  | `hex-id` (85%) |  |  |
| finding | `fixture_http_requests_total` | `client_ip` |  | `ip-address` (85%) |  |  |

… 11 more violations not shown; `--format json` has all of them

7 pre-existing findings on labels that have findings in the baseline too were not judged.
```

**`github`** writes GitHub Actions workflow commands, one per line, so that
a plain `run:` step annotates the pull request. The first line sums up the
result with its counts: `::error` when the check fails, `::warning` when
it passes with warned violations, incomplete entries or warnings,
`::notice` when it is clean. Then one `::error` per violation that counts and one `::warning`
per warned one, in result order, up to `--limit`, and a line saying how
many were left out. The summary comes first because GitHub shows only the
first ten annotations of each level of a step. Text is sanitised (see
[Output in CI logs](#output-in-ci-logs)) and then escaped as the runner's
own parser of workflow commands expects (`actions/runner`,
`ActionCommand.cs`): in the message `%`, CR and LF become `%25`, `%0D` and
`%0A`, and in the title `:` and `,` also become `%3A` and `%2C`, so no
character of a name can end the command or start another. The stdout of
the mutated head with `--format github --limit 3`:

```
::error title=cardinalityd budget::FAIL: 14 denied, 0 warned, 0 waived, 0 incomplete
::error title=cardinalityd budget%3A finding::label "pod" of metric "fixture_cpu_seconds_total" looks unbounded: the "pod-suffix" heuristic flags it with 90%25 confidence
::error title=cardinalityd budget%3A finding::label "trace_id" of metric "fixture_cpu_seconds_total" looks unbounded: the "hex-id" heuristic flags it with 85%25 confidence
::error title=cardinalityd budget%3A finding::label "client_ip" of metric "fixture_http_requests_total" looks unbounded: the "ip-address" heuristic flags it with 85%25 confidence
… 11 more violations not shown; `--format json` has all of them
```

The unchanged head gives one line:

```
::notice title=cardinalityd budget::PASS: 0 denied, 0 warned, 0 waived, 0 incomplete
```

**`json`** is the result, never cut by `--limit` (but bounded, below). Its shape is a
versioned public contract,
[schema/check.v1.schema.json](../schema/check.v1.schema.json), with
`"kind": "check"` and `schema_version` `"1"`: fields may be added within
version 1, and removing, renaming or retyping one changes the version. The
top of the mutated head's result, cut after the first violation:

```json
{
  "schema_version": "1",
  "kind": "check",
  "tool": {
    "name": "cardinalityd",
    "version": "v0.2.0"
  },
  "evaluated_at": "2026-11-16T16:39:06Z",
  "result": "fail",
  "budget": {
    "file": "demo/cardinality-budget.yaml",
    "version": 1
  },
  "report": {
    "generated_at": "2026-11-16T16:30:34Z",
    "source": {
      "type": "scrape",
      "target": "bin/gate/mutated.prom"
    },
    "total_series": 1677,
    "analyzed_series": 1677,
    "analyzed_metrics": 14
  },
  "baseline": {
    "generated_at": "2026-11-16T16:30:34Z",
    "source": {
      "type": "scrape",
      "target": "bin/gate/base.prom"
    },
    "total_series": 1677,
    "analyzed_series": 1677,
    "analyzed_metrics": 14
  },
  "summary": {
    "metrics_checked": 14,
    "metrics_ignored": 0,
    "denied": 14,
    "warned": 0,
    "waived": 0,
    "incomplete": 0,
    "preexisting_findings": 7,
    "unlisted_violations": 0,
    "unlisted_incomplete": 0
  },
  "violations": [
    {
      "rule": "finding",
      "level": "deny",
      "metric": "fixture_cpu_seconds_total",
      "label": "pod",
      "finding": "pod-suffix",
      "confidence": 0.9,
      "message": "label \"pod\" of metric \"fixture_cpu_seconds_total\" looks unbounded: the \"pod-suffix\" heuristic flags it with 90% confidence",
      "waived": false
    },
```

It ends with the lists that were empty here:

```json
  "incomplete": [],
  "rules": [],
  "waivers": [],
  "skipped_rules": [],
  "warnings": []
}
```

- `result` is `fail` exactly when `summary.denied` is above 0.
- `violations` are ordered: not waived before waived, then `deny` before
  `warn`, then by rule in the order of the rules table above, then by
  metric, label, owner and finding, and last in the order they were found.
  `incomplete` has the `coverage` entry first, then the others by kind,
  metric, label and rule.
- The result is bounded: `violations` and `incomplete` list at most 10,000
  entries each, the first in that order, so what fails the check comes
  first. A crafted report could otherwise produce millions of violations
  and gigabytes of JSON. Every count in `summary` stays exact, and
  `summary.unlisted_violations` and `summary.unlisted_incomplete` say how
  many entries are not listed (0 in a normal result). The verdict, the exit
  code and the stderr line use the exact counts, and when the JSON itself
  is cut, the "not shown" line of the other formats says how many entries
  the JSON lists.
- `rules` lists the budget's `metrics` rules in file order with `matched`,
  the metrics of the report each governs. A rule with `matched: 0` never
  fails the check and is not a warning: in a pull-request run many rules
  legitimately match nothing.
- `skipped_rules` lists, without a baseline, the rules relative to a
  baseline that the budget switches on; it is empty with a baseline.
- Lists are `[]` when empty, never `null`.

## `diff`

```
cardinalityd diff BASE.json HEAD.json [--format table|json|markdown] [--limit N]
```

Compares two reports, such as those of the base and the head commit of a
pull request. No budget is involved.

- Metrics are matched by name, labels by name within a metric, findings by
  metric, label and heuristic. A metric is `added`, `removed`, or
  `changed` when its series count differs or a label of it was added,
  removed or changed; a label is `changed` when its distinct values differ.
  Unchanged metrics and labels are left out; the unchanged metrics are
  counted.
- An added metric lists all its labels as added, a removed one all as
  removed; the summary's `labels_added` and `labels_removed` count only the
  labels of metrics both reports have.
- Every delta is head minus base. Metrics are ordered by the size of their
  change in series, largest first, then by name; labels by name; findings
  as a report orders them.
- Warnings, each only when it applies: the reports come from different
  kinds of source; they were priced differently, so the cost delta also
  reflects the change in prices; a report analysed only part of its
  source's series, so a metric missing from it may only have been outside
  the analysed part (one per side); a report has incomplete metrics (one
  per side).

Either argument may be `-` for stdin, not both. `--format` is `table` (the
default), `json` or `markdown`. `--limit` (default 50, `0` for all) caps the
metric rows, the label rows under each metric shown, and each list of
findings of `table` and `markdown`, and a line or row says how many were
left out; JSON is always complete. With `--format json` the warnings also
go to stderr. Exit codes: `0` whatever changed, `1` when a report cannot be
read or is not a report, `2` on a usage error. The JSON is a versioned
contract, [schema/diff.v1.schema.json](../schema/diff.v1.schema.json), with
`"kind": "diff"`.

```
$ cardinalityd diff bin/gate/base.json bin/gate/mutated.json
Base:     scrape bin/gate/base.prom, generated 2026-11-16T16:30:34Z: 1,677 series, 1,677 analysed
Head:     scrape bin/gate/mutated.prom, generated 2026-11-16T16:30:34Z: 1,677 series, 1,677 analysed
Change:   0 series, 0 analysed, $0.00/month estimated
Metrics:  3 changed, 0 added, 0 removed, 11 unchanged
Labels:   7 added, 0 removed on the metrics both reports have
Findings: 7 added, 0 resolved

METRICS
METRIC / LABEL               STATUS   BASE  HEAD  DELTA
fixture_cpu_seconds_total    changed    64    64      0
  pod                        added       -    64    +64
  trace_id                   added       -    64    +64
fixture_http_requests_total  changed   120   120      0
  client_ip                  added       -   120   +120
  path                       added       -   120   +120
  request_id                 added       -   120   +120
fixture_queue_depth          changed     8     8      0
  enqueued_at                added       -     8     +8
  job_id                     added       -     8     +8

The numbers are series for a metric and distinct values for a label; ~ marks an estimate.

FINDINGS ADDED
METRIC                       LABEL        FINDING       CONFIDENCE  DISTINCT
fixture_http_requests_total  request_id   uuid                 95%       120
fixture_cpu_seconds_total    pod          pod-suffix           90%        64
fixture_http_requests_total  client_ip    ip-address           85%       120
fixture_http_requests_total  path         path-with-id         85%       120
fixture_cpu_seconds_total    trace_id     hex-id               85%        64
fixture_queue_depth          enqueued_at  timestamp            75%         8
fixture_queue_depth          job_id       numeric-id           63%         8
```

The mutated labels take a fresh value on each existing series, so the
metrics keep their series counts. `-` marks the side without the metric or
label, and `*` after a number a metric that is incomplete in either
report. Two reports with nothing changed:

```
$ cardinalityd diff bin/gate/base.json bin/gate/head.json
Base:     scrape bin/gate/base.prom, generated 2026-11-16T16:30:34Z: 1,677 series, 1,677 analysed
Head:     scrape bin/gate/head.prom, generated 2026-11-16T16:30:34Z: 1,677 series, 1,677 analysed
Change:   0 series, 0 analysed, $0.00/month estimated
Metrics:  0 changed, 0 added, 0 removed, 14 unchanged
Labels:   0 added, 0 removed on the metrics both reports have
Findings: 0 added, 0 resolved

No metric, label or finding changed.
```

`--format markdown` gives the same content as GitHub-flavoured Markdown
tables, every name a code span.

## `budget init`

```
cardinalityd budget init --report FILE|- [--headroom PERCENT]
```

Writes a starter budget for a report to stdout, so that a team can adopt
the gate without writing a cap for every metric by hand. It is a starting
point to review, not a budget to rely on as it is.

`--headroom` (default 20, an integer from 0 to 1000) is added to every
cap: a cap is `max(1, n + ceil(n × headroom / 100))`, computed in whole
numbers and pinned at the largest count rather than wrapping around; a
cost is first rounded up to the cent. The document, in this order:

1. A comment: the source type and date of the report, the headroom, and
   that the file is a starting point.
2. `version: 1`, and `pricing:` with the report's provider when a cost cap
   is written.
3. `defaults`: `max_series` is the cap of the largest metric of the report
   and `max_label_values` the cap of the largest label, so a metric or label
   without a rule of its own may grow as large as the largest one today (a
   comment says so and suggests tightening them); `findings: deny`,
   `new_metrics: allow`, `new_labels: deny`; and a commented-out
   `ignore_labels` line that says when it is needed.
4. `total`: `max_series` from `summary.total_series`, and
   `max_monthly_cost_usd` from the total cost when that is above zero.
5. `metrics`: one literal rule per metric of the report, ordered by name,
   with its `max_series`, a cap per label in `labels.max_values`, and its
   labels in `labels.allowed`.
6. `owners`: one entry per owner of the report, with `max_series` and,
   when above zero, `max_monthly_cost_usd`.
7. `waivers`: one per metric and label with findings in the report, with a
   placeholder reason that names the heuristics and says to replace it, and
   no expiry.

What it leaves out, and why:

- the `allowed` list of a metric that is incomplete in the report: its
  labels are only partly known, and a comment says that its caps may be too
  low;
- the rule of a metric whose name contains `*`: the name would act as a
  pattern and govern other metrics. Such metrics get the defaults; a
  comment names them (the first 20, then how many more), and one
  `warning:` line on stderr counts them and names the first;
- the owners of a report that analysed only part of its series: the numbers
  of an owner in a partial report move with the selection of metrics. The
  file then has `owners: []` and a comment that says why;
- `min_confidence`, growth caps and expiry dates: it writes none of them.

A report with warnings or incomplete metrics still gives a budget, with a
`warning:` line on stderr that the caps may be too low. So does a report
that analysed only part of its source, such as a top-N report of
`prom-api`, here the two-metric report of the `--strict` example above:

```
$ cardinalityd budget init --report partial.json > cardinality-budget.yaml
warning: the report analysed only 208 of the 1,677 series of its source, so the defaults and caps of the starter budget describe the analysed metrics only
```

A label cannot be both ignored and budgeted, so uncommenting the
`ignore_labels` line of a starter budget makes the file fail to load when
one of its rules names one of those labels in `allowed` or `max_values`,
until the label is removed there, as the generated comment says. That is
the case for the demo fixture, whose `fixture_pod_restarts_total` has a
`pod` label. With the line uncommented in the starter budget of its base:

```
$ cardinalityd check --budget cardinality-budget.yaml --report bin/gate/base.json --no-baseline
error: read budget "cardinality-budget.yaml": metrics[7].labels.allowed[1]: label "pod" is also matched by defaults.ignore_labels[2] ("pod"), so this entry could never apply
```

A report with no metrics is an error, and so is a report whose starter budget would break a
limit of the budget file (the error says which, and that the report must
cover fewer metrics) or another of its rules. Names are written with the YAML library, so that any
metric, label or owner name reads back unchanged.

The start of the starter budget of the demo fixture's base:

```
$ cardinalityd budget init --report bin/gate/base.json
# Starter budget written by `cardinalityd budget init` from a scrape report generated at 2026-11-16T16:30:34Z,
# with 20% headroom on every cap.
# It is a starting point: review every cap, rule and waiver before relying on it.

version: 1
pricing: selfhosted
# max_series and max_label_values are the caps of the largest metric and the largest label
# of the report, so a metric or label without a rule of its own may grow as large as the
# largest one today: tighten them.
defaults:
  max_series: 240
  max_label_values: 240
  findings: deny
  new_metrics: allow
  new_labels: deny
  # ignore_labels: [job, instance, pod]
  #   Labels no rule judges. Needed when one budget serves both a scrape report and a prom-api
  #   report, whose series also carry the labels of their targets. A rule must not name an
  #   ignored label, so remove these labels from the rules below when you set it.
total:
  max_series: 2013
  max_monthly_cost_usd: 0.15
# One rule per metric of the report: its series, a cap per label and its labels.
metrics:
  - match: fixture_build_info
    max_series: 2
    labels:
      allowed: [goversion, version]
      max_values: {goversion: 2, version: 2}
```

and its end:

```yaml
# One per label with findings in the report: replace each reason, or fix the label and remove the waiver.
waivers:
  - metric: fixture_hex_spans_total
    label: trace_id
    reason: 'placeholder: the report flags this label (hex-id); replace this with why it is accepted'
```

followed by six more waivers. **The round trip:** `check --no-baseline`
with the starter budget on the same report passes, its findings waived:

```
$ cardinalityd budget init --report bin/gate/base.json > cardinality-budget.yaml
$ cardinalityd check --budget cardinality-budget.yaml --report bin/gate/base.json --no-baseline --limit 2
PASS: 0 denied, 0 warned, 7 waived, 0 incomplete; baseline rules skipped

Budget:   cardinality-budget.yaml (version 1)
Report:   scrape bin/gate/base.prom, generated 2026-11-16T16:30:34Z: 1,677 of 1,677 series analysed in 14 metrics

WAIVED
- finding: label "trace_id" of metric "fixture_hex_spans_total" looks unbounded: the "hex-id" heuristic flags it with 85% confidence (waiver: placeholder: the report flags this label (hex-id); replace this with why it is accepted)
- finding: label "client_ip" of metric "fixture_ip_connections" looks unbounded: the "ip-address" heuristic flags it with 85% confidence (waiver: placeholder: the report flags this label (ip-address); replace this with why it is accepted)
… 5 more violations not shown; `--format json` has all of them

BASELINE RULES SKIPPED (--no-baseline)
- new_label
```

The starter budget has `new_labels: deny`, so `check` needs `--baseline`
or `--no-baseline` with it. Every metric that was complete in the report
has an `allowed` list there, so a label added to one of them violates
`label_not_allowed`, not `new_label`.

## The GitHub Action

Two composite actions in this repository wrap the binary. Both are used at
a release tag. v0.2.0 is the first release that contains them and `check`;
the examples use the latest, `@v0.2.3`.

- **`alexremn/cardinalityd/setup`** installs a released binary, verified
  against the release's checksums, and puts it on `PATH`, so that later
  steps can run `cardinalityd analyze` to capture the reports.
- **`alexremn/cardinalityd`** checks a report against a budget: it installs
  the binary (unless given one), runs `check`, annotates the pull request,
  writes the job summary, optionally comments on the pull request, and
  fails the job when the budget is violated.

### `alexremn/cardinalityd/setup`

| Input | Default | |
|---|---|---|
| `version` | `${{ github.action_ref }}` | The release to install, such as `v0.2.0`. The default is the ref the action is used at, which is not a release tag when that ref is a branch or a commit: then set it. |
| `token` | `${{ github.token }}` | Token for the release download. |

| Output | |
|---|---|
| `path` | Absolute path of the installed binary. |
| `version` | The installed release. |

### `alexremn/cardinalityd`

| Input | Default | |
|---|---|---|
| `budget` | required | Path of the budget file. |
| `report` | required | Path of the report to check: a regular file. `-` is not supported, since the file is read three times. |
| `baseline` | `''` | Path of the baseline report. |
| `no-baseline` | `'false'` | `'true'` passes `--no-baseline`. |
| `strict` | `'false'` | `'true'` passes `--strict`. |
| `comment` | `'false'` | `'true'` posts the result as a pull-request comment and updates it on later runs. Needs `pull-requests: write`. |
| `version` | `${{ github.action_ref }}` | The release to install, as for `setup`. |
| `binary` | `''` | Path of an existing `cardinalityd`; skips the download. |
| `token` | `${{ github.token }}` | Token for the release download and the comment. |

The boolean inputs accept exactly `true` or `false`; anything else fails
the step. `baseline` together with `no-baseline: 'true'` fails it too.

| Output | |
|---|---|
| `exit-code` | Exit code of `check`: 0 within budget, 3 incomplete with `strict`, 4 violated. |
| `result-json` | Path of the JSON result, under `$RUNNER_TEMP`. |

**Permissions.** `contents: read` for the checkouts. `pull-requests: write`
only with `comment: 'true'`. The annotations and the job summary need no
permission of their own.

### What each step does

1. **Install** (skipped when `binary` is set). `action/install.sh` checks
   that the version looks like `vX.Y.Z` or a pre-release such as
   `vX.Y.Z-rc.1`, the tags the release workflow publishes, and the
   repository like `owner/name`, and that the runner is Linux or macOS on
   X64 or ARM64. It needs `gh` and `sha256sum` (Linux) or `shasum` (macOS)
   on `PATH`, as GitHub's hosted runners have them. It downloads `cardinalityd_X.Y.Z_<os>_<arch>.tar.gz` and `checksums.txt`
   from that release with `gh release download` into a fresh directory,
   requires `checksums.txt` to list the archive's name exactly once (the
   name is compared as a string, so a line for a longer name cannot match),
   and requires the archive's SHA-256 to equal that line's hash. Only then
   does it extract the member `cardinalityd`, require it to be a regular
   file rather than a link or a directory, run it with `--version` (without
   the token in its environment) and require that it reports the requested
   version. It installs the binary into
   `$RUNNER_TEMP/cardinalityd/<version>/` and leaves a marker beside it, so
   the setup action and the check action of one job download once. The
   releases come from the repository of the action
   (`github.action_repository`), or from the workflow's own repository for
   a local `uses: ./`, on the GitHub instance the runner serves: the host
   of the `github.server_url` context, which no step of the job can
   change, unlike the job's `GITHUB_*` environment.
2. **Check.** `action/check.sh` runs `cardinalityd check` three times over
   the same files: `--format github` to the log (the annotations),
   `--format markdown` to a file that is appended to `$GITHUB_STEP_SUMMARY`
   and kept for the comment, and `--format json` to the file of the
   `result-json` output. The exit code of the first run is the verdict and
   becomes the `exit-code` output. The step first checks its inputs and
   fails on an invalid one: a boolean other than `true` or `false`,
   `baseline` together with `no-baseline`, a budget, report or baseline
   that is missing or not a regular file, a binary that is not executable.
   Once its inputs are valid, it fails only when `check` could not judge:
   an exit code other than 0, 3 and 4 from any run, or runs that disagree;
   it then sets no output. It does not fail on 3 or 4, so that the comment
   is still posted. Only the first run's stderr reaches the log, so a
   message such as `error: the budget is violated: …` appears there once;
   the stderr of the other two is shown only when their exit code differs
   from the first.
3. **Comment** (only with `comment: 'true'`; also after a failed install
   or check, but not in a cancelled run). `action/comment.sh`, below.
4. **Verdict.** Exits with the recorded exit code, so the job fails on 3
   and 4.

The failing step is inside the Action, so `continue-on-error: true` on the
step that uses the Action makes the job green whatever the verdict. A
workflow that sets it must read the `exit-code` output itself, as this
repository's `budget-gate` job does (`.github/workflows/ci.yml`).

Inputs and contexts reach the scripts only through `env:`, never as an
expression inside a `run:` script, where they would become part of the
script's text; a test of the action files enforces this. The arguments to
`cardinalityd` are built as a bash array.

### The pull-request comment

The comment is a hidden marker line, `<!-- cardinalityd-budget-check -->`,
followed by the Markdown result. A later run updates the first comment of
the pull request that starts with the marker and was written by the
token's own account, and posts a new one when there is none: a comment
with the marker from anyone else, such as the author of the pull request,
is left alone. The account is the user of a personal token, or
`github-actions[bot]` for the job's own token; with the token of another
GitHub App, which cannot name its account, a new comment is posted on
every run. GitHub refuses comment bodies over
65,536 characters; when the body would exceed 60,000 bytes, the comment
holds the marker, the verdict heading and a sentence with the address of
the run, whose job summary has the full result. The Markdown is already
cut at `--limit` (50 entries of each list, since the action does not
change it). When the install or the check failed, there is no result, and
the comment says `## Budget check: not judged` with the address of the
run, whose log says why, so that an earlier verdict does not stay on the
pull request.

A pull request has one such comment per account: two uses of the Action
with `comment: 'true'` in one pull request, such as a matrix over two
budgets, replace each other's comment, so that the last one to finish is
shown. Set `comment: 'true'` on one of them; the job status of each stays
its own verdict.

The comment is a convenience, and the verdict does not depend on it: when
the run is not for a pull request, or posting fails, the step writes a
`::warning` that names the cause and passes. A pull request from a fork
gets a read-only token, so there the comment fails with that warning.

### Without the Action

Everything the Action does is a few shell lines. With the binary on
`PATH`, as in the commented block of `examples/pr-gate.yml`:

```sh
args=(--budget head/cardinality-budget.yaml --report head.json --baseline base.json)
cardinalityd check "${args[@]}" --format markdown >>"$GITHUB_STEP_SUMMARY" || true
cardinalityd check "${args[@]}" --format github
```

The last line annotates the pull request and fails the step with the exit
code of `check`. To install a release without the setup action, verify
it as the [Install section of the README](../README.md#binaries) does, for
example on Linux:

```sh
gh release download v0.2.3 --repo alexremn/cardinalityd --pattern 'cardinalityd_0.2.3_linux_amd64.tar.gz' --pattern checksums.txt
sha256sum --ignore-missing -c checksums.txt
tar -xzf cardinalityd_0.2.3_linux_amd64.tar.gz cardinalityd
```

### Example workflows

Both are complete workflow files to copy into `.github/workflows/`; the
lines to adapt are marked `ADAPT`. `actions/checkout` is pinned by commit
SHA and the cardinalityd actions by release tag (to pin those by SHA too,
also set their `version` input, as the comment above them says), the
top-level permissions are `contents: read`, and checkouts do not keep
credentials.

- [examples/pr-gate.yml](../examples/pr-gate.yml) runs on `pull_request`.
  It checks out the base commit into `base/` and the pull request, merged
  into its base as `pull_request` checks it out by default, into `head/`,
  installs the binary with the setup action, then for each of the two
  starts the service, exercises it and captures
  `cardinalityd analyze --source scrape --target "$METRICS_URL" --format json`,
  and checks `head.json` against `head/cardinality-budget.yaml` with
  `base.json` as the baseline. Adapt `METRICS_URL`, the two placeholder
  commands `./start-service` and `./exercise-service`, and the path of the
  budget. The budget is read from the pull request itself, so a change to
  it is reviewed with the code; consider a CODEOWNERS entry for it.
- [examples/nightly-guard.yml](../examples/nightly-guard.yml) runs on a
  schedule and on `workflow_dispatch`. It captures
  `cardinalityd analyze --source prom-api` against the backend whose URL
  and token come from repository secrets (the token through the
  environment variable `CARDINALITYD_BEARER_TOKEN`, never on the command
  line), and checks it with `no-baseline: 'true'`. Adapt the schedule, the
  secret names and the path of the budget.

When pinning the two actions by commit SHA rather than by tag, also set
`version: v0.2.3` on both: their default version is the ref they are used
at, and a SHA is not a release tag.

### What the checks prove, and what they do not

The checksum verification detects an archive that was corrupted, or
swapped, relative to `checksums.txt` of the same release. It does not
detect a compromised release: whoever can replace the archive there can
replace `checksums.txt` too. The token stays out of the downloaded
binary's environment for that reason.

The gate catches mistakes, not a hostile author. The pull-request gate runs
the pull request's code in the same job as the check, and code that runs
there could also write the reports or replace the binary. Keep the
`pull_request` trigger: with `pull_request_target` the code of a fork would
run with a write token.

## Output in CI logs

The names `check`, `diff` and every other command print come from the code
under review, and the GitHub Actions runner reads a log line as a workflow
command when it starts with `::` after white space, or contains `##[`
anywhere. Every text output is therefore neutralised: in tables, messages
and Markdown the first `#` of every `##[` is shown as `�` (U+FFFD), and so
is the first `:` of a text that starts with `::`. The YAML of `fix` and
`budget init` writes that `#` as `\x23`, which YAML reads as `#` inside
double quotes. JSON writes it as the escape `\u0023` and stays exact
for a JSON parser. The [README](../README.md#limits-the-tool-keeps) shows both.

## Reading reports

The commands read a report through one reader, which refuses rather than
cuts: a report is at most 64 MiB; one element of its top-level `metrics`,
`findings`, `owners` or `warnings` arrays is at most 8 MiB of JSON; the
whole document has at most 5,000,000 array elements; a metric, label,
owner or heuristic name is at most 1,024 bytes, as the analysis makes
them. The other strings are bounded too: `source.target` at most 4,096
bytes; `source.type`, `source.backend`, `source.backend_version`,
`generated_at`, `tool.name`, `tool.version` and the strings of `pricing`
at most 1,024 bytes each, since `check` copies the source and the date
into its result and `budget init` the pricing into a budget. A report can
come from an unprivileged job and be read by a privileged one, so what
reading it can allocate is bounded.

A count that is missing would read as zero and pass every cap, so the
reader also requires what the rules judge: the required top-level keys of
[schema/report.v1.schema.json](../schema/report.v1.schema.json), not
`null`; `total_series`, `analyzed_series`, `analyzed_metrics` and
`estimated_monthly_cost_usd` in the summary; `series`, `complete` and
`labels` on every metric, and `distinct_values` on every label; `series`
and `estimated_monthly_cost_usd` on every owner. Metric names must be set
and unique, label names set and unique within their metric, and every
finding must name its metric, label and heuristic, with a confidence from
0 to 1 that is not left out.
A negative number is refused where none can be: `analyzed_metrics`,
`findings` and the two costs of the summary, and the
`estimated_monthly_cost_usd` of a metric or an owner. Unknown fields are
accepted, since fields may be added within version 1. A `diff` or `check`
result is refused with a message that says what it is.

## Known limits

- **Findings near a heuristic's threshold.** Confidence grows with the
  number of values seen, and some heuristics need a minimum: a pod name
  whose suffix could be an ordinary word needs five distinct values, and
  numbers need an ID-like label name and sparse values, or else 1,000
  distinct values. A label of the base can therefore have a finding in one
  capture and not in the next, or one just above `min_confidence` in one
  and just below it in the other. The finding is then new in the head and
  is judged. Exercising both services the same way keeps the two captures
  alike.
- **`prom-api` reports carry target labels.** Series read through the API
  carry the labels of their scrape target, such as `job`, `instance` and
  often `pod`, and behind Thanos the external labels of its stores, which a
  scrape of the service does not have. A budget used for both kinds of
  report needs those labels in `ignore_labels`, or the `allowed` lists and
  the label caps judge them too.
- **A top-N report cannot prove the per-metric caps.** A `prom-api` report
  of the default 20 largest metrics says nothing about the metrics outside
  it; the `coverage` entry says so, and with `--strict` a check that
  passes exits 3.
  On Prometheus, `total_series` is the head block's count, which includes
  series that stopped receiving samples in the last hours, so even a run of
  every metric can analyse fewer series than the total and get the entry.
- **Thanos counts can be upper bounds.** Behind replicated Prometheus
  servers (an HA pair), Thanos Query sums the statistics of its stores
  without deduplicating them, so the total and an incomplete metric's
  count include each replica. `total_max_series`, the growth caps and the
  `max_series` of an incomplete metric can then fire on series counted
  twice. See [the README's backend section](../README.md#what-the-numbers-mean).
- **Owners need series.** VictoriaMetrics and Mimir's cardinality API are
  analysed from server-side summaries without series, so their reports have
  no owners, and `check` refuses them with a budget that has `owners`.
- **Names containing `*`.** A pattern has no escape, so `budget init`
  writes no rule for such a metric, and no rule can name it alone.
- **Waivers are per label, not per heuristic.** A waiver for a label also
  accepts a finding of another heuristic that appears on it later.
- **Estimates.** Read from series, a label with more than 100,000 distinct
  values has an estimated count (±0.81 % standard error), and the caps
  compare that estimate.
- **The comment is a convenience.** It is updated only when the token's own
  account wrote it, but anyone can post a look-alike comment; the verdict is
  the job's result, not the comment.
