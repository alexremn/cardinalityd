# cardinalityd — Phase 2 plan: cardinality budgets as code

Status: **proposed, not approved.** Nothing in this file is implemented.
The budget file and the check result become public contracts the day they
ship, so the decisions in section 7 need an owner answer first.

## 1. Goal

Fail a pull request that adds unbounded labels, and fail a scheduled job
when production cardinality leaves its budget — with one file in the
repository that says what is allowed.

## 2. How a pull request is measured

A PR changes code; cardinality only shows when that code runs. The gate
therefore works on a report produced in CI:

1. CI starts the service (or runs its integration tests) and captures its
   metrics: `analyze --source scrape` on `/metrics`, or `--source otlp` on a
   Collector file. Output: `report.json` (schema v1, already shipped).
2. The same is done for the base commit, giving `base.json`.
3. `cardinalityd check` compares the two against the budget.

CI traffic is synthetic, so absolute series counts are small: a label that
would hold five million values in production holds fifty in CI. The rules
that catch it are therefore not size caps but:

- **new findings** — the heuristics flag ID-shaped values at low volume
  already (confidence scales with the number of values seen);
- **new labels and new metrics** relative to the base — independent of
  traffic, and the only signal for an unbounded label whose values do not
  look like IDs;
- **per-label value caps** sized for the test run.

Size caps (series per metric, per owner, total, cost) are for the second use:
a scheduled run against production through `--source prom-api`.

## 3. Commands

### `cardinalityd diff BASE.json HEAD.json`

Compares two reports. Per metric: added, removed, series delta; per label:
added, removed, distinct-values delta; findings added and resolved. Formats:
table, `json`, `markdown`. No budget needed; exit 0 unless the inputs are
unusable. It is also the engine behind the baseline rules of `check`.

### `cardinalityd check --budget FILE --report HEAD.json [--baseline BASE.json]`

Evaluates a report against the budget. `-` reads the report from stdin, so
`analyze … --format json | check --budget … --report -` is one step.

- Formats: table (default), `json` (versioned contract, own schema),
  `markdown` (job summary or PR comment), `github` (workflow annotation
  lines, so violations show in the PR checks without any Action).
- Exit codes: 0 within budget; **4** budget violated; 1 error; 2 usage;
  3 with `--strict` when the report it was given is incomplete (a truncated
  metric cannot prove it is within budget).
- A rule that needs a baseline and has none is a usage error, not a pass.

### `cardinalityd budget init --report REPORT.json`

Writes a starter budget from a report: current sizes plus headroom, current
findings as waivers with a placeholder reason. Lets a team adopt the gate
without hand-writing limits for every metric.

## 4. Budget file

```yaml
version: 1

defaults:                      # every metric without a rule of its own
  max_series: 10000
  max_label_values: 200        # per label
  findings: deny               # deny | warn | allow
  min_confidence: 0.7
  new_metrics: allow           # relative to --baseline
  new_labels: deny             # relative to --baseline

total:
  max_series: 2000000
  max_monthly_cost_usd: 500    # priced as the report was priced

metrics:                       # first match wins
  - match: "http_server_request_duration_seconds_*"
    max_series: 50000
    labels:
      allowed: [method, route, status, le]   # any other label violates
      max_values: { route: 300 }
  - match: "debug_*"
    ignore: true

owners:                        # needs a report built with --teams
  - owner: payments
    max_series: 300000
    max_monthly_cost_usd: 120

growth:                        # relative to --baseline
  max_series_increase_percent: 10
  max_series_increase: 5000

waivers:
  - metric: http_requests_total
    label: path
    reason: "legacy route, tracked in OPS-123"
    expires: 2027-03-01        # after this date the violation returns
```

Rules of the format:

- `version` is required. Unknown keys are errors: a typo must not silently
  switch a rule off.
- `match` uses the glob syntax of the ownership file (`*` only), so the two
  files read the same way.
- Every rule has one of three outcomes: `deny` fails the check, `warn` is
  reported and passes, `allow` is silent. Caps are always `deny`.
- A waiver needs a reason. An expired waiver stops applying and is reported.
- An incomplete metric in the report is never judged as within a cap.

## 5. GitHub Action

A composite action in this repository (`action.yml`): installs the pinned
release binary after verifying its checksum, runs `check`, writes the
markdown result to the job summary, and optionally comments on the PR.
Inputs: `version`, `budget`, `report`, `baseline`, `strict`, `comment`.

Shipped with two example workflows: the PR gate (capture base and head in
one job, then check) and the nightly production guard.

The Action is convenience. Everything it does is three shell lines with the
binary or the container image, and the docs show those too.

## 6. Stages

Each stage ends with `make check`, goldens, and a commit series.

| Stage | Delivers | Verified by |
|---|---|---|
| 2a | `diff`: engine, table/json/markdown | golden diffs over fixture pairs; a fixture mutator that adds one exploding label per heuristic |
| 2b | budget file, `check`, exit code 4, the four formats, `schema/check.v1.schema.json` | table-driven rule tests, schema-validated goldens, fuzzing of the budget parser |
| 2c | `budget init` | round trip: `init` on a report, then `check` on the same report passes |
| 2d | Action, example workflows, dogfooding in this repo's CI | the PR gate runs on the demo fixture in CI: clean head passes, mutated head fails with exit 4 |

Not in Phase 2: a server or dashboard, storing history, Slack/webhook
notifications, automatic budget tuning.

## 7. Decisions needed

Defaults I would take are first in each row.

| # | Question | Proposed default | Alternative |
|---|---|---|---|
| D1 | What does `check` read? | Report files / stdin only; collection stays in `analyze`. | Also `check --source …` in one step: more flags, same result. |
| D2 | Where does the baseline come from in a PR? | Docs recommend capturing base and head in the same job: no storage, always matches the base commit. | A stored baseline (artifact or cache from `main`): faster, can go stale. Both stay possible — `--baseline` is just a file. |
| D3 | Default for `new_labels`. | `deny`: a new label needs either a budget entry or a waiver. | `warn`: quieter, and lets the flagship case through when the values do not look like IDs. |
| D4 | Budget file name. | `cardinality-budget.yaml`, always passed with `--budget`. | An implicit default path. |
| D5 | Exit code for a violation. | 4, distinct from error (1), usage (2), incomplete (3). | 1, like most linters; then a violation and a crash look the same to CI. |
| D6 | Where the Action lives. | This repository. Others can use it only once the repo is public. | A separate public action repo while this one stays private. |
| D7 | PR comment. | Off by default; the job summary and annotations need no extra permission. | On by default (needs `pull-requests: write`). |
| D8 | Cost caps. | Total and per owner, in the currency of the report's pricing. | Series caps only. |
| D9 | Waiver expiry. | Supported, optional. | Leave out until asked. |
