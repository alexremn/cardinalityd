#!/usr/bin/env bash
# Runs cardinalityd check three times over the same files: annotations to
# the log, Markdown to the job summary and a file for the comment, JSON to a
# file. The exit code of the first run is the verdict. This step passes on
# the verdicts 0, 3 and 4, so the comment step still runs; the action's last
# step turns the verdict into the result of the job.
#
# Environment: CARDINALITYD_BIN, CHECK_BUDGET, CHECK_REPORT, CHECK_BASELINE,
# CHECK_NO_BASELINE, CHECK_STRICT, CHECK_COMMENT, and the runner's
# RUNNER_TEMP, GITHUB_OUTPUT and GITHUB_STEP_SUMMARY.

set -euo pipefail

# esc keeps untrusted text inside one workflow command: the runner reads
# every output line that starts with "::" as a command.
esc() {
  local s="${1//%/%25}"
  s="${s//$'\r'/%0D}"
  printf '%s' "${s//$'\n'/%0A}"
}

fail() {
  printf '::error::%s\n' "$(esc "$*")"
  exit 1
}

boolean() {
  [[ "$2" == true || "$2" == false ]] || fail "input $1 must be true or false, not '$2'"
}

# The files are read three times, so stdin ("-") cannot stand in for one.
regular_file() {
  [[ "$2" != - && -f "$2" ]] || fail "input $1 must be the path of an existing regular file, not '$2'"
}

boolean no-baseline "$CHECK_NO_BASELINE"
boolean strict "$CHECK_STRICT"
boolean comment "$CHECK_COMMENT"
regular_file budget "$CHECK_BUDGET"
regular_file report "$CHECK_REPORT"

# The --flag=value form keeps a path that starts with "-" a value.
args=(check "--budget=$CHECK_BUDGET" "--report=$CHECK_REPORT")
if [[ -n "$CHECK_BASELINE" ]]; then
  [[ "$CHECK_NO_BASELINE" == false ]] || fail "set baseline or no-baseline, not both"
  regular_file baseline "$CHECK_BASELINE"
  args+=("--baseline=$CHECK_BASELINE")
fi
if [[ "$CHECK_NO_BASELINE" == true ]]; then
  args+=(--no-baseline)
fi
if [[ "$CHECK_STRICT" == true ]]; then
  args+=(--strict)
fi

# A relative path is taken from the working directory, never looked up in
# PATH, so the file checked here is the file that runs.
bin="$CARDINALITYD_BIN"
[[ "$bin" == /* ]] || bin="$PWD/$bin"
[[ -f "$bin" && -x "$bin" ]] || fail "cardinalityd binary '$CARDINALITYD_BIN' is not an executable file"

out="$(mktemp -d "$RUNNER_TEMP/cardinalityd-check.XXXXXX")"
github=0 markdown=0 json=0
"$bin" "${args[@]}" --format=github || github=$?
"$bin" "${args[@]}" --format=markdown >"$out/result.md" 2>"$out/markdown.err" || markdown=$?
"$bin" "${args[@]}" --format=json >"$out/result.json" 2>"$out/json.err" || json=$?

# The log already holds the first run's stderr; another run's stderr repeats
# it, unless that run ended differently and its text says why.
[[ "$markdown" == "$github" ]] || cat "$out/markdown.err" >&2
[[ "$json" == "$github" ]] || cat "$out/json.err" >&2

# Runs that disagree would leave a summary and a JSON result that contradict
# the verdict. Outputs are written only after this, so a failed step never
# offers an exit-code that reads like a verdict.
for code in "$github" "$markdown" "$json"; do
  case "$code" in
    0 | 3 | 4) [[ "$code" == "$github" ]] || fail "the three runs of cardinalityd check disagree (exit codes: github $github, markdown $markdown, json $json)" ;;
    *) fail "cardinalityd check could not judge the report (exit codes: github $github, markdown $markdown, json $json)" ;;
  esac
done

cat "$out/result.md" >>"$GITHUB_STEP_SUMMARY"
{
  echo "exit-code=$github"
  echo "result-json=$out/result.json"
  echo "markdown=$out/result.md"
} >>"$GITHUB_OUTPUT"
