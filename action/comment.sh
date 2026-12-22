#!/usr/bin/env bash
# Posts the Markdown result of the check as a pull-request comment, or
# updates the first comment on the pull request that starts with the marker
# below and was written by the token's own account: a comment of anyone
# else, such as the author of the pull request, is never taken over. The
# verdict of the gate does not depend on the comment, so a failure to post
# is a warning, not an error.
#
# Environment: GH_TOKEN, CARDINALITYD_SERVER_URL (github.server_url),
# GITHUB_REPOSITORY, PR_NUMBER, MARKDOWN_FILE, and the runner's RUNNER_TEMP
# and GITHUB_RUN_ID.

set -euo pipefail

readonly MARKER='<!-- cardinalityd-budget-check -->'
# GitHub refuses comment bodies over 65,536 characters.
readonly MAX_BODY_BYTES=60000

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

# skip says why no comment was posted and ends the step successfully.
skip() {
  printf '::warning::%s\n' "$(esc "no pull-request comment posted: $*")"
  exit 0
}

[[ -n "${PR_NUMBER:-}" ]] || skip "this run is not for a pull request"
[[ "$PR_NUMBER" =~ ^[0-9]+$ ]] || fail "pull request number '$PR_NUMBER' is not a number"
repo_re='^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$'
[[ "$GITHUB_REPOSITORY" =~ $repo_re ]] || fail "repository '$GITHUB_REPOSITORY' is not owner/name"
# gh talks to github.com unless GH_HOST names another host, and reads the
# token of a GitHub Enterprise Server host from GH_ENTERPRISE_TOKEN. The
# token belongs to the instance this runner serves, so every gh call goes
# there. The host comes from the github context, which no step of the job can
# change, not from the job's environment.
server="${CARDINALITYD_SERVER_URL:-}"
server_re='^https://[A-Za-z0-9][A-Za-z0-9.-]*$'
[[ "$server" =~ $server_re ]] || fail "CARDINALITYD_SERVER_URL '$server' is not https://<host>"
gh_host="${server#https://}"
gh() { GH_HOST="$gh_host" GH_ENTERPRISE_TOKEN="${GH_TOKEN:-}" command gh "$@"; }
# No result means the install or the check failed. The comment then says
# so, so that an earlier verdict does not stay on the pull request.
[[ -z "${MARKDOWN_FILE:-}" || -f "$MARKDOWN_FILE" ]] || fail "no Markdown result at '$MARKDOWN_FILE'"

work="$(mktemp -d "$RUNNER_TEMP/cardinalityd-comment.XXXXXX")"
trap 'rm -rf "$work"' EXIT
body="$work/body.md"
run_url="$server/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID"
if [[ -z "${MARKDOWN_FILE:-}" ]]; then
  printf '%s\n## Budget check: not judged\n\ncardinalityd check did not reach a verdict; the log of %s says why.\n' \
    "$MARKER" "$run_url" >"$body"
else
  {
    echo "$MARKER"
    cat "$MARKDOWN_FILE"
  } >"$body"
fi
if (($(wc -c <"$body") > MAX_BODY_BYTES)); then
  {
    echo "$MARKER"
    head -n 1 "$MARKDOWN_FILE"
    echo
    echo "The full result is too long for a comment; it is in the job summary of $run_url"
  } >"$body"
fi

# The account the token acts as: a user's token can say; the job's own
# token, an installation token, cannot, and comments as github-actions[bot].
# ponytail: another GitHub App's token is taken for github-actions[bot] too,
# so it posts a new comment on every run instead of updating its own.
author="$(gh api user --jq .login 2>/dev/null)" || author='github-actions[bot]'
# The login goes into the jq filter, so it must be one GitHub could issue
# (with "_" for Enterprise Managed Users), with no quote or backslash.
[[ "$author" =~ ^[A-Za-z0-9_-]+(\[bot\])?$ ]] || skip "unexpected login for the token: '$author'"

issues="repos/$GITHUB_REPOSITORY/issues"
denied="(a pull request from a fork gets a read-only token; otherwise the job needs pull-requests: write)"
ids="$(gh api --paginate "$issues/$PR_NUMBER/comments?per_page=100" \
  --jq ".[] | select(.user.login == \"$author\" and (.body | startswith(\"$MARKER\"))) | .id" 2>"$work/err")" ||
  skip "listing the comments failed: $(<"$work/err")"
id="${ids%%$'\n'*}"

if [[ -z "$id" ]]; then
  gh api --method POST "$issues/$PR_NUMBER/comments" -F "body=@$body" >/dev/null 2>"$work/err" ||
    skip "creating the comment failed: $(<"$work/err") $denied"
  echo "posted the result as a comment on pull request #$PR_NUMBER"
elif [[ "$id" =~ ^[0-9]+$ ]]; then
  gh api --method PATCH "$issues/comments/$id" -F "body=@$body" >/dev/null 2>"$work/err" ||
    skip "updating comment $id failed: $(<"$work/err") $denied"
  echo "updated comment $id on pull request #$PR_NUMBER"
else
  skip "unexpected answer when listing the comments: '$id'"
fi
