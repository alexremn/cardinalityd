#!/usr/bin/env bash
# Sourced by the *_test.sh files: a fresh runner environment per case, the
# stub gh and cardinalityd on PATH, and a small assert helper.

set -euo pipefail

TEST_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck disable=SC2034 # used by the test files that source this one
ACTION_DIR="$(cd "$TEST_DIR/.." && pwd)"
export PATH="$TEST_DIR/stubs:$PATH"

ROOT="$(mktemp -d)"
trap 'rm -rf "$ROOT"' EXIT
failures=0
cases=0
CASE=
out=
code=0

# begin <name> starts a case with empty runner files and an empty stub log.
begin() {
  CASE="$1"
  cases=$((cases + 1))
  SANDBOX="$ROOT/$cases"
  mkdir -p "$SANDBOX/runner-temp"
  export RUNNER_TEMP="$SANDBOX/runner-temp"
  export GITHUB_OUTPUT="$SANDBOX/output" GITHUB_PATH="$SANDBOX/path"
  export GITHUB_STEP_SUMMARY="$SANDBOX/summary" STUB_LOG="$SANDBOX/calls"
  : >"$GITHUB_OUTPUT"
  : >"$GITHUB_PATH"
  : >"$GITHUB_STEP_SUMMARY"
  : >"$STUB_LOG"
  : >"$STUB_LOG.env"
}

# run <command...> keeps stdout and stderr in $out and the exit code in $code.
run() {
  code=0
  out="$("$@" 2>&1)" || code=$?
}

# expect <description> <command...> counts a failure when the command fails.
expect() {
  local what="$1"
  shift
  if "$@"; then
    return 0
  fi
  failures=$((failures + 1))
  printf 'FAIL [%s] %s\n  exit code: %s\n  output: %s\n' "$CASE" "$what" "$code" "$out"
}

contains() { [[ "$1" == *"$2"* ]]; }
lacks() { [[ "$1" != *"$2"* ]]; }
same() { [[ "$1" == "$2" ]]; }

# output_value <key> prints the value a script wrote to $GITHUB_OUTPUT.
output_value() {
  sed -n "s/^$1=//p" "$GITHUB_OUTPUT"
}

# calls prints the stub log: one line per call, arguments shell-quoted.
calls() {
  cat "$STUB_LOG"
}

# gh_env prints, per gh call, the GH_HOST and GH_ENTERPRISE_TOKEN it saw.
gh_env() {
  cat "$STUB_LOG.env"
}

# quoted <args...> prints arguments the way the stubs log them.
quoted() {
  printf '%q ' "$@"
  echo
}

finish() {
  if ((failures > 0)); then
    echo "$(basename "$0"): $failures failure(s) in $cases cases"
    exit 1
  fi
  echo "$(basename "$0"): $cases cases ok"
}
