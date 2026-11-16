# cardinalityd — Phase 2 plan: cardinality budgets as code

Status: **approved by the owner on 2026-11-16 with the proposed defaults
(D1–D9), and implemented.** `diff`, `check`, `budget init`, the budget
file, the check and diff results and the GitHub Action are in the tree;
`check` is in no published release yet, and v0.2.0 is the release that
will contain it.

This file keeps the plan's reasoning. Sections 3 to 5 describe what is
implemented, in outline; the reference is [docs/BUDGET.md](docs/BUDGET.md).
Section 8 lists what changed between the plan and the implementation.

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

- **`cardinalityd diff BASE.json HEAD.json`** compares two reports: per
  metric added, removed or changed and the series delta; per label added,
  removed or changed and the distinct-values delta; findings added and
  resolved. Formats `table`, `json` (`schema/diff.v1.schema.json`) and
  `markdown`. No budget; exit 0 whatever changed, 1 when a report cannot be
  read, 2 on a usage error. `check` builds its baseline rules on the same
  comparison.
- **`cardinalityd check --budget FILE --report FILE|- [--baseline FILE|- | --no-baseline]`**
  judges a report against the budget. Formats `table`, `json`
  (`schema/check.v1.schema.json`), `markdown` and `github`. Exit codes: 0
  within budget, **4** budget violated, 3 with `--strict` when the check
  passed with incomplete entries or warnings, 2 usage, 1 error. A budget
  that switches on a rule relative to a baseline, run with neither
  `--baseline` nor `--no-baseline`, is a usage error, not a pass.
- **`cardinalityd budget init --report FILE|- [--headroom PERCENT]`**
  writes a starter budget: current sizes plus headroom (20 % by default),
  a literal rule with the labels of each metric, and current findings as
  waivers with a placeholder reason. `check --no-baseline` with it passes
  the same report.

## 4. Budget file

The documented example is
[examples/cardinality-budget.yaml](examples/cardinality-budget.yaml); every
key, type and default is in [docs/BUDGET.md](docs/BUDGET.md#keys). In
outline:

- `version` (required, `1`), `pricing`, `defaults` (`max_series`,
  `max_label_values`, `findings`, `min_confidence`, `new_metrics`,
  `new_labels`, `ignore_labels`), `total`, `metrics` (first match wins;
  `match`, `ignore`, `max_series`, `labels.allowed`, `labels.max_values`),
  `owners`, `growth` and `waivers`.
- Unknown keys, nulls, aliases and values not written in the one accepted
  form are errors: a typo must not silently switch a rule off.
- `match` and `ignore_labels` use the glob syntax of the ownership file
  (`*` only), so the two files read the same way.
- A rule is `deny` (fails the check), `warn` (reported, passes) or `allow`
  (off). Caps are always `deny`.
- A waiver needs a reason, names a metric and optionally a label exactly,
  and accepts a judgement (a finding, a new label, a label not allowed, a
  new metric), never a number. An expired waiver stops applying and is
  listed.
- What a check could not judge is listed under `incomplete`, never passed
  silently.

## 5. GitHub Action

Two composite actions in this repository. `alexremn/cardinalityd/setup`
(`setup/action.yml`) installs the release binary after verifying its
SHA-256 against the release's `checksums.txt`, and puts it on `PATH`, so
that the reports can be captured with `cardinalityd analyze`.
`alexremn/cardinalityd` (`action.yml`) installs it unless given a `binary`,
runs `check` for annotations, the job summary and a JSON result, optionally
comments on the pull request, and fails the job on exit code 3 or 4.
Inputs: `budget`, `report`, `baseline`, `no-baseline`, `strict`,
`comment`, `version`, `binary`, `token`; outputs `exit-code` and
`result-json`.

Shipped with two example workflows: the PR gate (capture base and head in
one job, then check), `examples/pr-gate.yml`, and the nightly production
guard, `examples/nightly-guard.yml`.

The Action is convenience. Everything it does is a few shell lines with the
binary, and docs/BUDGET.md shows those too.

## 6. Stages

Each stage ends with `make check` and goldens.

| Stage | Delivers | Verified by | Status |
|---|---|---|---|
| 2a | `diff`: engine, table/json/markdown | golden diffs over fixture pairs; a fixture mutator that adds one exploding label per heuristic | done |
| 2b | budget file, `check`, exit code 4, the four formats, `schema/check.v1.schema.json` | table-driven rule tests, schema-validated goldens, fuzzing of the budget parser | done |
| 2c | `budget init` | round trip: `init` on a report, then `check` on the same report passes | done |
| 2d | Action, example workflows, dogfooding in this repo's CI | the PR gate on the demo fixture: locally by `make gate` (the unchanged head passes, the mutated head fails with exit code 4 and seven `new_label` violations); in CI by the job `budget-gate`, which runs the same reports through the Action | implemented |

Not in Phase 2: a server or dashboard, storing history, Slack/webhook
notifications, automatic budget tuning.

## 7. Decisions

Approved on 2026-11-16 with the proposed default of every row.

| # | Question | Taken | Alternative not taken |
|---|---|---|---|
| D1 | What does `check` read? | The proposed default: report files and stdin only; collection stays in `analyze`. | Also `check --source …` in one step: more flags, same result. |
| D2 | Where does the baseline come from in a PR? | The proposed default: the docs and `examples/pr-gate.yml` capture base and head in the same job: no storage, always matches the base commit. `--baseline` is just a file, so a stored baseline stays possible. | A stored baseline (artifact or cache from `main`): faster, can go stale. |
| D3 | Default for `new_labels`. | The proposed default: `deny`. A new label needs a budget entry or a waiver. | `warn`: quieter, and lets the flagship case through when the values do not look like IDs. |
| D4 | Budget file name. | The proposed default: `cardinality-budget.yaml`, always passed with `--budget`; there is no implicit path. | An implicit default path. |
| D5 | Exit code for a violation. | The proposed default: 4, distinct from error (1), usage (2), incomplete (3). | 1, like most linters; then a violation and a crash look the same to CI. |
| D6 | Where the Action lives. | The proposed default: this repository. Others can use it only once the repo is public. | A separate public action repo while this one stays private. |
| D7 | PR comment. | The proposed default: off (`comment: 'false'`); the job summary and annotations need no extra permission. | On by default (needs `pull-requests: write`). |
| D8 | Cost caps. | The proposed default: total and per owner, in the prices of the report's provider. | Series caps only. |
| D9 | Waiver expiry. | The proposed default: supported, optional (`expires`). | Leave out until asked. |

## 8. What changed between the plan and the implementation

An independent review of the specification, before any code was written,
found one critical and six high problems in its first draft; the critical
one was that an empty baseline would have let every pull request pass.
The implementation was then reviewed in two rounds after it was written:
first for conformance to the specification, security, silent failures and
Go quality, then a second round on the fixes. Neither round found a
critical problem. The two high findings of the first round were that a
baseline sharing no metric with the report was accepted, and that the
repository's own gate job asserted only the exit code, not the rule that
fired. These changes came out of the reviews and the implementation:

- **`--no-baseline`.** A budget whose rules need a baseline (the default
  `new_labels: deny` is one) must not be judged without one by accident,
  so skipping those rules takes an explicit flag, and the result lists
  them in `skipped_rules`.
- **The `pricing` key.** "Priced as the report was priced" left a cap in
  dollars open to any provider's prices. The budget names its provider,
  and `check` refuses a report priced with another one when a cost cap is
  set.
- **`defaults.ignore_labels`.** Series read through the API carry target
  labels (`job`, `instance`, `pod`) that a scrape of the service does not;
  without a way to leave them out, one budget could not serve both the
  pull-request gate and the nightly guard.
- **Pre-existing findings are not judged when a baseline is given.** This
  is the plan's "new findings": a pull request must not fail for a finding
  its base already has. Such findings are only counted.
- **Waivers are exact names, never lift a cap, and without `label` cover
  only `new_metric`.** A pattern or a whole-metric waiver would quietly
  accept labels added later, and a waiver that lifts a cap would hide a
  number the budget states; a cap is raised in the budget instead. A
  waiver whose finding is pre-existing counts as applied, since it is what
  lets the same budget pass a run without a baseline.
- **Only a literal rule exempts a metric from `new_metric`.** Writing a
  metric's name into the budget is the review the rule asks for; a
  wildcard rule written for a family must not approve its future members.
- **Strict scalars and no nulls.** The YAML library truncates floats into
  integers, reads `010` as octal and decodes a null as an absent key, each
  of which could switch a rule off; every value is accepted in one written
  form only, and `allowed:` must not mean "no restriction" when
  `allowed: []` means "no label".
- **An empty report or baseline is an error.** A service that did not
  start must not pass the gate, and against an empty baseline every metric
  is new while no label is. For the same reason a baseline with no metric
  in common with the report is an error, and the report reader refuses a
  report without the counts the rules judge, which would read as zero.
- **`incomplete` and its kinds.** The plan said an incomplete metric is
  never judged within a cap. The implementation reports its violations as
  usual and lists it under `incomplete` (kind `metric`), together with a
  report that covers only part of its source (`coverage`) and a new metric
  or label that a partial baseline cannot confirm (`baseline`); with
  `--strict`, a check that passes exits 3 when there is any of them.
- **`summary.total_estimated_monthly_cost_usd` in the report.** A report
  priced only its analysed series, and a `prom-api` report usually
  analyses the 20 largest metrics, so a total cost cap needed the cost of
  all series. The field was added within report schema version 1 and is
  not required.
- **A separate `setup` action and the `binary` input.** The reports must be
  captured with `cardinalityd analyze` before the check, so the binary is
  installed by an action of its own; `binary` lets the check use a binary
  that is already there, as this repository's CI does with the one it
  built.
- **Workflow-command hardening of all text output.** In CI the names this
  tool prints come from the code under review, and the GitHub Actions
  runner reads a log line that starts with `::` or contains `##[` as a
  command. Every command of the tool now neutralises both, in tables,
  errors, JSON and the YAML of `fix` and `budget init`.
- **A bounded result.** A crafted report could break a budget in millions
  of places and make `check` write gigabytes of JSON. The result lists at
  most 10,000 violations and 10,000 incomplete entries, the first in result
  order, so what fails the check comes first; `summary` keeps the exact
  counts, two fields (`unlisted_violations`, `unlisted_incomplete`) count
  what is not listed, and the verdict and the exit code use the exact
  counts. Error output is bounded in the same spirit, at 50 lines of 2,000
  characters.
