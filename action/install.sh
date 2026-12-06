#!/usr/bin/env bash
# Installs the cardinalityd binary of a release for the runner's platform.
#
# The archive is verified against checksums.txt of the same release before
# anything is extracted. That detects an archive that was corrupted or
# swapped relative to that file. It does not detect a compromised release:
# whoever can replace the archive there can replace checksums.txt too.
#
# Environment: CARDINALITYD_VERSION (vX.Y.Z), CARDINALITYD_REPOSITORY
# (owner/name that holds the releases), CARDINALITYD_SERVER_URL
# (github.server_url), GH_TOKEN, CARDINALITYD_ADD_TO_PATH, and the runner's
# RUNNER_OS, RUNNER_ARCH, RUNNER_TEMP, GITHUB_OUTPUT and GITHUB_PATH.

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

version="${CARDINALITYD_VERSION:-}"
repo="${CARDINALITYD_REPOSITORY:-}"
# The tags the release workflow publishes: vMAJOR.MINOR.PATCH[-prerelease].
version_re='^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z]+(\.[0-9A-Za-z]+)*)?$'
repo_re='^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$'
[[ "$version" =~ $version_re ]] ||
  fail "version '$version' is not a release tag like v1.2.3 or v1.2.3-rc.1: set the version input (its default, the ref the action is used at, is not a release tag when that ref is a branch or a commit)"
[[ "$repo" =~ $repo_re ]] || fail "repository '$repo' is not owner/name"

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

case "${RUNNER_OS:-}" in
  Linux)
    os=linux
    sha256=(sha256sum)
    ;;
  macOS)
    os=darwin
    sha256=(shasum -a 256)
    ;;
  *) fail "unsupported runner OS '${RUNNER_OS:-}'; supported: Linux, macOS" ;;
esac
case "${RUNNER_ARCH:-}" in
  X64) arch=amd64 ;;
  ARM64) arch=arm64 ;;
  *) fail "unsupported runner architecture '${RUNNER_ARCH:-}'; supported: X64, ARM64" ;;
esac

dir="$RUNNER_TEMP/cardinalityd/$version"
bin="$dir/cardinalityd"
# Written only after verification. RUNNER_TEMP is emptied for every job, so
# the marker means "verified in this job".
marker="$dir/.verified"

work=
trap '[[ -z "$work" ]] || rm -rf "$work"' EXIT

install_release() {
  local archive="cardinalityd_${version#v}_${os}_${arch}.tar.gz" expected actual printed
  work="$(mktemp -d "$RUNNER_TEMP/cardinalityd-download.XXXXXX")"
  gh release download "$version" --repo "$repo" --pattern "$archive" --pattern checksums.txt --dir "$work" ||
    fail "could not download $archive and checksums.txt from release $version of $repo"
  # gh succeeds when any one pattern matches.
  [[ -f "$work/$archive" && -f "$work/checksums.txt" ]] ||
    fail "release $version lacks $archive or checksums.txt; nothing installed"

  # The name is compared as a string with the second field, so a line for
  # another file whose name contains this one cannot match.
  expected="$(awk -v name="$archive" '$2 == name { n++; hash = $1 } END { if (n == 1) print hash }' \
    "$work/checksums.txt")"
  [[ "$expected" =~ ^[0-9a-f]{64}$ ]] ||
    fail "checksums.txt of $version must list $archive exactly once with a SHA-256; nothing installed"
  actual="$("${sha256[@]}" <"$work/$archive")"
  [[ "${actual%% *}" == "$expected" ]] ||
    fail "SHA-256 of $archive does not match checksums.txt of $version; nothing installed"

  mkdir "$work/bin"
  tar -xzf "$work/$archive" -C "$work/bin" cardinalityd || fail "$archive holds no cardinalityd; nothing installed"
  # tar extracts a link or a directory as such, and chmod and the run below
  # would follow a link.
  [[ -f "$work/bin/cardinalityd" && ! -L "$work/bin/cardinalityd" ]] ||
    fail "the cardinalityd in $archive is not a regular file; nothing installed"
  chmod 755 "$work/bin/cardinalityd"
  # The checksum does not prove the release genuine, so the token stays out
  # of the binary's environment.
  printed="$(env -u GH_TOKEN -u GH_ENTERPRISE_TOKEN "$work/bin/cardinalityd" --version)" ||
    fail "the cardinalityd of $archive does not run on this runner; nothing installed"
  [[ "$printed" == "cardinalityd $version "* ]] ||
    fail "the cardinalityd of $archive reports '${printed%%$'\n'*}' instead of $version; nothing installed"

  mkdir -p "$dir"
  mv -f "$work/bin/cardinalityd" "$bin"
  : >"$marker"
  echo "installed cardinalityd $version at $bin"
}

if [[ -f "$marker" && -x "$bin" ]]; then
  echo "cardinalityd $version is already installed and verified at $bin"
else
  install_release
fi

{
  echo "path=$bin"
  echo "version=$version"
} >>"$GITHUB_OUTPUT"
if [[ "${CARDINALITYD_ADD_TO_PATH:-false}" == true ]]; then
  echo "$dir" >>"$GITHUB_PATH"
fi
