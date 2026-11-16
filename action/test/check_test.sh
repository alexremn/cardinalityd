#!/usr/bin/env bash
# Tests of action/check.sh against a stub cardinalityd.

# shellcheck source=action/test/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

# begin_check <name> starts a case with existing budget, report and baseline
# files whose names need quoting, and every input at its default.
begin_check() {
  begin "$1"
  budget="$SANDBOX/my budget.yaml"
  report="$SANDBOX/re\$port \`x\`.json"
  baseline_file="$SANDBOX/base line.json"
  touch "$budget" "$report" "$baseline_file"
  baseline='' no_baseline=false strict=false comment=false
  bin="$TEST_DIR/stubs/cardinalityd"
}

run_check() {
  run env CARDINALITYD_BIN="$bin" CHECK_BUDGET="$budget" CHECK_REPORT="$report" \
    CHECK_BASELINE="$baseline" CHECK_NO_BASELINE="$no_baseline" CHECK_STRICT="$strict" \
    CHECK_COMMENT="$comment" "$ACTION_DIR/check.sh"
}

# three_runs <args...> prints the stub log expected for one check.
three_runs() {
  local format
  for format in github markdown json; do
    quoted check "$@" "--format=$format"
  done
}

# refused <reason> checks a run that must fail before cardinalityd runs.
refused() {
  expect "exits 1" same "$code" 1
  expect "says: $1" contains "$out" "$1"
  expect "reports an error annotation" contains "$out" "::error::"
  expect "does not run cardinalityd" same "$(calls)" ""
  expect "writes no outputs" same "$(cat "$GITHUB_OUTPUT")" ""
}

# broke <reason> checks a run whose step must fail after cardinalityd ran:
# no output may suggest a verdict, and the summary stays untouched.
broke() {
  expect "exits 1" same "$code" 1
  expect "says: $1" contains "$out" "$1"
  expect "writes no outputs" same "$(cat "$GITHUB_OUTPUT")" ""
  expect "appends nothing to the summary" same "$(cat "$GITHUB_STEP_SUMMARY")" ""
}

for verdict in 0 3 4; do
  begin_check "records the verdict $verdict and does not fail the step"
  STUB_EXIT="$verdict" run_check
  expect "exits 0" same "$code" 0
  expect "writes the exit-code output" same "$(output_value exit-code)" "$verdict"
  expect "runs check three times" same "$(calls)" "$(three_runs "--budget=$budget" "--report=$report")"
done

for verdict in 1 2; do
  begin_check "fails the step when check exits $verdict"
  STUB_EXIT="$verdict" run_check
  broke "could not judge"
done

begin_check "a violation in the annotations run is not reported when the other runs broke"
STUB_EXIT=4 STUB_EXIT_markdown=1 STUB_EXIT_json=1 run_check
broke "could not judge"

begin_check "a pass in the annotations run is not reported when the JSON run broke"
STUB_EXIT=0 STUB_EXIT_json=1 run_check
broke "could not judge"

begin_check "fails the step when only the JSON run exits with another code"
STUB_EXIT=4 STUB_EXIT_json=5 run_check
broke "could not judge"

begin_check "fails the step when the runs disagree on the verdict"
STUB_EXIT=0 STUB_EXIT_json=4 run_check
broke "disagree"

# times <text> prints how often the output holds a line with that text.
times() {
  grep -cF -- "$1" <<<"$out" || true
}

for verdict in 0 4; do
  begin_check "with the verdict $verdict the log shows the stderr of one run only"
  STUB_EXIT="$verdict" run_check
  expect "exits 0" same "$code" 0
  expect "shows the first run's stderr once" same "$(times "stderr of the github run")" 1
  expect "hides the Markdown run's stderr" same "$(times "stderr of the markdown run")" 0
  expect "hides the JSON run's stderr" same "$(times "stderr of the json run")" 0
done

begin_check "the stderr of a run whose code differs from the first is on the log"
STUB_EXIT=4 STUB_EXIT_json=1 run_check
broke "could not judge"
expect "shows the JSON run's stderr" same "$(times "stderr of the json run")" 1
expect "hides the Markdown run's stderr, which agrees" same "$(times "stderr of the markdown run")" 0

begin_check "prints the annotations, appends the summary and keeps the results"
echo "earlier step" >"$GITHUB_STEP_SUMMARY"
STUB_EXIT=4 run_check
expect "exits 0" same "$code" 0
expect "prints the annotations" contains "$out" "::error::stub annotation"
expect "appends the Markdown to the summary" same "$(cat "$GITHUB_STEP_SUMMARY")" \
  "$(printf 'earlier step\n## Budget check: stub verdict\n\nstub body')"
json="$(output_value result-json)"
expect "writes the JSON result into RUNNER_TEMP" contains "$json" "$RUNNER_TEMP/"
expect "the JSON result holds the json run" same "$(cat "$json")" '{"stub": true}'
expect "keeps the Markdown for the comment" \
  same "$(cat "$(output_value markdown)")" "$(printf '## Budget check: stub verdict\n\nstub body')"

begin_check "passes baseline and strict as exact arguments"
baseline="$baseline_file"
strict=true
run_check
expect "exits 0" same "$code" 0
expect "passes the arguments" same "$(calls)" \
  "$(three_runs "--budget=$budget" "--report=$report" "--baseline=$baseline" --strict)"

begin_check "passes no-baseline"
no_baseline=true
run_check
expect "exits 0" same "$code" 0
expect "passes the arguments" same "$(calls)" \
  "$(three_runs "--budget=$budget" "--report=$report" --no-baseline)"

begin_check "a relative binary path is taken from the working directory"
bin=cardinalityd
pushd "$TEST_DIR/stubs" >/dev/null
run_check
popd >/dev/null
expect "exits 0" same "$code" 0
expect "runs it" contains "$(calls)" "check"

for input in no_baseline strict comment; do
  for value in yes TRUE 1 ''; do
    begin_check "rejects ${input//_/-} '$value'"
    printf -v "$input" '%s' "$value"
    run_check
    refused "must be true or false"
  done
done

begin_check "rejects baseline together with no-baseline"
baseline="$baseline_file"
no_baseline=true
run_check
refused "not both"

begin_check "rejects a missing report"
report="$SANDBOX/missing.json"
run_check
refused "existing regular file"

begin_check "rejects a missing baseline"
baseline="$SANDBOX/missing.json"
run_check
refused "existing regular file"

begin_check "rejects a missing budget"
budget="$SANDBOX/missing.yaml"
run_check
refused "existing regular file"

begin_check "rejects stdin as the report"
report=-
run_check
refused "existing regular file"

begin_check "rejects a directory as the report"
report="$SANDBOX"
run_check
refused "existing regular file"

begin_check "rejects a binary that is not executable"
bin="$budget"
run_check
refused "not an executable file"

begin_check "an untrusted path cannot start a workflow command of its own"
report=$'missing\n::warning::injected'
run_check
refused "existing regular file"
expect "keeps the message on one line" lacks "$out" $'\n::warning::'

finish
