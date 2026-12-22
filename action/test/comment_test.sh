#!/usr/bin/env bash
# Tests of action/comment.sh against a stub gh.

# shellcheck source=action/test/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

MARKER='<!-- cardinalityd-budget-check -->'
HEADING='## Budget check: violated'
LIST="repos/owner/repo/issues/7/comments?per_page=100"
BOT='github-actions[bot]'
# jq_for <login> is the filter that finds the earlier comment of login.
jq_for() { echo ".[] | select(.user.login == \"$1\" and (.body | startswith(\"$MARKER\"))) | .id"; }

# begin_comment <name> starts a case with a short Markdown result, pull
# request 7 and no earlier comment.
begin_comment() {
  begin "$1"
  markdown="$SANDBOX/result.md"
  printf '%s\n\n| metric | verdict |\n' "$HEADING" >"$markdown"
  export STUB_COMMENT_IDS="$SANDBOX/ids" STUB_BODY="$SANDBOX/posted"
  : >"$STUB_COMMENT_IDS"
  pr=7
}

# run_comment runs comment.sh; SERVER overrides the action's server URL
# https://github.example, also when empty. The job's GITHUB_SERVER_URL is
# another host, which must never decide where gh goes or what a link says.
run_comment() {
  run env GH_TOKEN=test-token-value GITHUB_REPOSITORY=owner/repo PR_NUMBER="$pr" \
    MARKDOWN_FILE="$markdown" CARDINALITYD_SERVER_URL="${SERVER-https://github.example}" \
    GITHUB_SERVER_URL=https://ambient.example GITHUB_RUN_ID=42 "$ACTION_DIR/comment.sh"
}

posted() { cat "$STUB_BODY"; }

# warned <cause> checks a run that posts nothing, says why, and passes.
warned() {
  expect "exits 0" same "$code" 0
  expect "prints a warning annotation" contains "$out" "::warning::"
  expect "names the cause: $1" contains "$out" "$1"
}

begin_comment "warns and passes when the run is not for a pull request"
pr=
run_comment
warned "not for a pull request"
expect "does not call gh" same "$(calls)" ""

begin_comment "creates a comment from a file"
run_comment
expect "exits 0" same "$code" 0
expect "makes three calls" same "$(calls | wc -l)" 3
expect "asks whose token it holds first" same "$(calls | sed -n 1p)" "$(quoted api user --jq .login)"
expect "lists the comments of the Actions bot, whose token has no user" same "$(calls | sed -n 2p)" \
  "$(quoted api --paginate "$LIST" --jq "$(jq_for "$BOT")")"
expect "then posts one, with the body from a file" contains "$(calls | sed -n 3p)" \
  "$(quoted api --method POST repos/owner/repo/issues/7/comments -F)body=@$RUNNER_TEMP/"
expect "never puts the body on the command line" lacks "$(calls)" "metric"
expect "posts the marker and the Markdown" same "$(posted)" "$(printf '%s\n' "$MARKER" && cat "$markdown")"
expect "never prints the token" lacks "$out" test-token-value
expect "sends every call and the token to the action's host only, not GITHUB_SERVER_URL's" \
  same "$(gh_env)" "$(printf 'GH_HOST=github.example GH_ENTERPRISE_TOKEN=test-token-value\n%.0s' 1 2 3)"

begin_comment "with a user's token, looks for that user's comment"
STUB_USER=octo-cat run_comment
expect "exits 0" same "$code" 0
expect "lists the comments of the token's user" same "$(calls | sed -n 2p)" \
  "$(quoted api --paginate "$LIST" --jq "$(jq_for octo-cat)")"

begin_comment "with the token of an Enterprise Managed User, looks for that user's comment"
STUB_USER=alice_corp run_comment
expect "exits 0" same "$code" 0
expect "lists the comments of the token's user" same "$(calls | sed -n 2p)" \
  "$(quoted api --paginate "$LIST" --jq "$(jq_for alice_corp)")"

begin_comment "refuses a login that could not be a GitHub login"
STUB_USER='x") or (true' run_comment
warned "unexpected login"
expect "does not list, post or patch" lacks "$(calls)" "--paginate"

begin_comment "comments on github.com"
SERVER=https://github.com run_comment
expect "exits 0" same "$code" 0
expect "talks to github.com" contains "$(gh_env)" "GH_HOST=github.com "

for server in '' http://github.com https://github.com/ 'https://github.com/x y'; do
  begin_comment "rejects the server URL '$server'"
  SERVER="$server" run_comment
  expect "exits 1" same "$code" 1
  expect "names CARDINALITYD_SERVER_URL" contains "$out" "CARDINALITYD_SERVER_URL"
  expect "does not call gh" same "$(calls)" ""
done

begin_comment "updates the first earlier comment in place"
printf '111\n222\n' >"$STUB_COMMENT_IDS"
run_comment
expect "exits 0" same "$code" 0
expect "patches comment 111" contains "$(calls)" "$(quoted api --method PATCH repos/owner/repo/issues/comments/111 -F)"
expect "does not post a new one" lacks "$(calls)" POST
expect "posts the marker and the Markdown" same "$(posted)" "$(printf '%s\n' "$MARKER" && cat "$markdown")"

begin_comment "an oversized result posts the verdict and points to the job summary"
{
  echo "$HEADING"
  head -c 70000 /dev/zero | tr '\0' x
} >"$markdown"
run_comment
expect "exits 0" same "$code" 0
expect "posts marker, verdict and a pointer" same "$(posted)" "$(printf '%s\n%s\n\n%s' "$MARKER" "$HEADING" \
  "The full result is too long for a comment; it is in the job summary of https://github.example/owner/repo/actions/runs/42")"

begin_comment "a body of exactly 60000 bytes is posted whole"
head -c $((60000 - ${#MARKER} - 1)) /dev/zero | tr '\0' x >"$markdown"
run_comment
expect "exits 0" same "$code" 0
expect "posts all of it" same "$(wc -c <"$STUB_BODY")" 60000

begin_comment "a failure to post warns, names the cause and passes"
STUB_GH_FAIL_ON=POST run_comment
warned "HTTP 403: Resource not accessible by integration"

begin_comment "a failure to list the comments warns and passes"
STUB_GH_FAIL_ON=--paginate run_comment
warned "HTTP 403"
expect "does not post" lacks "$(calls)" POST

begin_comment "an unexpected comment id warns and posts nothing"
echo '1; rm -rf /' >"$STUB_COMMENT_IDS"
run_comment
warned "unexpected"
expect "does not post or patch" lacks "$(calls)" "--method"

begin_comment "without a result, replaces the earlier comment with one that says nothing was judged"
markdown=
printf '111\n' >"$STUB_COMMENT_IDS"
run_comment
expect "exits 0" same "$code" 0
expect "patches comment 111" contains "$(calls)" "$(quoted api --method PATCH repos/owner/repo/issues/comments/111 -F)"
expect "posts marker, verdict and a pointer to the log" same "$(posted)" "$(printf '%s\n%s\n\n%s' "$MARKER" \
  "## Budget check: not judged" \
  "cardinalityd check did not reach a verdict; the log of https://github.example/owner/repo/actions/runs/42 says why.")"

begin_comment "a result file that does not exist is an error"
markdown="$SANDBOX/missing.md"
run_comment
expect "exits 1" same "$code" 1
expect "does not call gh" same "$(calls)" ""

begin_comment "rejects a pull request number that is not a number"
pr='7/../../x'
run_comment
expect "exits 1" same "$code" 1
expect "does not call gh" same "$(calls)" ""

finish
