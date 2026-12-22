#!/usr/bin/env bash
# Checks of the two action files: inputs and contexts reach the scripts only
# through env:, never as ${{ }} inside a run: script, where they would be
# pasted into the script text before bash parses it.

# shellcheck source=action/test/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

REPO_DIR="$(cd "$ACTION_DIR/.." && pwd)"

# run_expressions <file...> prints file:line for every "${{" inside a run:
# value, inline or block. A block ends at the first non-blank line that is
# not indented deeper than the run: key.
run_expressions() {
  awk '
    function indent(s) { match(s, /^ */); return RLENGTH }
    inrun && ($0 ~ /^ *$/ || indent($0) > col) {
      if (index($0, "${{")) print FILENAME ":" FNR
      next
    }
    { inrun = 0 }
    match($0, /^ *(- )?run:/) {
      col = RLENGTH - 4
      inrun = 1
      if (index(substr($0, RLENGTH + 1), "${{")) print FILENAME ":" FNR
    }
  ' "$@"
}

begin "the check finds expressions in inline and block run: values"
cat >"$SANDBOX/sample.yml" <<'EOF'
runs:
  steps:
    - run: echo ${{ inputs.a }}
    - env:
        SAFE: ${{ inputs.b }}
      run: |
        echo "$SAFE"

        echo ${{ inputs.c }}
      shell: bash
    - shell: bash
      run: echo fine
      env:
        SAFE: ${{ inputs.d }}
EOF
out="$(run_expressions "$SANDBOX/sample.yml")"
expect "flags lines 3 and 9 only" same "$out" "$(printf '%s\n' "$SANDBOX/sample.yml:3" "$SANDBOX/sample.yml:9")"

begin "no \${{ inside a run: script of the action files"
out="$(run_expressions "$REPO_DIR/action.yml" "$REPO_DIR/setup/action.yml")"
expect "finds none" same "$out" ""
for file in action.yml setup/action.yml; do
  expect "$file has run: steps to check" grep -q 'run:' "$REPO_DIR/$file"
done

begin "the steps that call gh get the server URL from the github context"
# The install and comment steps of the check action, the install step of setup.
# shellcheck disable=SC2016 # a GitHub expression, matched literally
want='CARDINALITYD_SERVER_URL: ${{ github.server_url }}'
expect "action.yml passes it to two steps" same "$(grep -cF "$want" "$REPO_DIR/action.yml")" 2
expect "setup/action.yml passes it to one step" same "$(grep -cF "$want" "$REPO_DIR/setup/action.yml")" 1

begin "the comment step also runs when the check could not judge, so no earlier verdict stays"
expect "its condition is !cancelled() and the comment input" \
  grep -qF "if: \${{ !cancelled() && inputs.comment == 'true' }}" "$REPO_DIR/action.yml"

begin "the scripts the action files call exist and are executable"
for script in install.sh check.sh comment.sh; do
  expect "$script is executable" test -x "$ACTION_DIR/$script"
done

finish
