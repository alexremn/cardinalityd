#!/usr/bin/env bash
# Tests of action/install.sh against a stub gh that serves a fake release.

# shellcheck source=action/test/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

# release <version> [printed] puts the four tar archives of a release and its
# checksums.txt into $STUB_RELEASE; the binary in them prints <printed>, and
# refuses to run when it can see a token.
release() {
  local version="$1" printed="${2:-$1}" stage="$SANDBOX/stage" platform
  export STUB_RELEASE="$SANDBOX/release"
  mkdir -p "$STUB_RELEASE" "$stage"
  # shellcheck disable=SC2016 # expanded by the generated script
  printf '#!/bin/sh\n[ -z "${GH_TOKEN:-}${GH_ENTERPRISE_TOKEN:-}" ] || exit 9\necho "cardinalityd %s (commit 0123456789ab, built 2026-11-01T00:00:00Z)"\n' \
    "$printed" >"$stage/cardinalityd"
  chmod 755 "$stage/cardinalityd"
  for doc in LICENSE NOTICE README.md; do echo "$doc" >"$stage/$doc"; done
  for platform in linux_amd64 linux_arm64 darwin_amd64 darwin_arm64; do
    tar -C "$stage" -czf "$STUB_RELEASE/cardinalityd_${version#v}_$platform.tar.gz" \
      cardinalityd LICENSE NOTICE README.md
  done
  (cd "$STUB_RELEASE" && sha256sum -- *.tar.gz >checksums.txt)
}

ARCHIVE=cardinalityd_1.2.3_linux_amd64.tar.gz

# good_hash prints the true SHA-256 of the linux/amd64 archive.
good_hash() {
  sha256sum <"$STUB_RELEASE/$ARCHIVE" | cut -d' ' -f1
}

# repack <setup command...> rebuilds the linux/amd64 archive from a fresh
# stage that the command fills, and lists it in checksums.txt as a valid one.
repack() {
  local stage="$SANDBOX/repack"
  mkdir -p "$stage"
  (cd "$stage" && "$@")
  tar -C "$stage" -czf "$STUB_RELEASE/$ARCHIVE" cardinalityd
  (cd "$STUB_RELEASE" && sha256sum -- *.tar.gz >checksums.txt)
}

# run_install <version> runs install.sh; OS, ARCH, REPO, SERVER, AMBIENT and
# ADD_TO_PATH override the defaults Linux, X64, owner/repo,
# https://github.com, https://ambient.example and false (REPO, SERVER and
# AMBIENT also when empty). SERVER is the action's server URL, AMBIENT the
# job's GITHUB_SERVER_URL, which must never decide the host.
run_install() {
  run env CARDINALITYD_VERSION="$1" CARDINALITYD_REPOSITORY="${REPO-owner/repo}" \
    GH_TOKEN=test-token-value RUNNER_OS="${OS:-Linux}" RUNNER_ARCH="${ARCH:-X64}" \
    CARDINALITYD_SERVER_URL="${SERVER-https://github.com}" \
    GITHUB_SERVER_URL="${AMBIENT-https://ambient.example}" \
    CARDINALITYD_ADD_TO_PATH="${ADD_TO_PATH:-false}" "$ACTION_DIR/install.sh"
}

installed() { echo "$RUNNER_TEMP/cardinalityd/v1.2.3/cardinalityd"; }

nothing_installed() {
  [[ ! -e "$(installed)" && ! -s "$GITHUB_OUTPUT" && ! -s "$GITHUB_PATH" ]]
}

# refused <reason> checks a run that must fail before installing anything.
refused() {
  expect "exits 1" same "$code" 1
  expect "says: $1" contains "$out" "$1"
  expect "reports an error annotation" contains "$out" "::error::"
  expect "installs nothing" nothing_installed
}

for platform in "Linux X64 linux_amd64" "Linux ARM64 linux_arm64" \
  "macOS X64 darwin_amd64" "macOS ARM64 darwin_arm64"; do
  read -r os arch asset <<<"$platform"
  begin "installs on $os $arch"
  release v1.2.3
  OS="$os" ARCH="$arch" run_install v1.2.3
  expect "exits 0" same "$code" 0
  expect "downloads the $asset archive and checksums.txt into a fresh directory" \
    contains "$(calls)" "$(quoted release download v1.2.3 --repo owner/repo \
      --pattern "cardinalityd_1.2.3_$asset.tar.gz" --pattern checksums.txt --dir)$RUNNER_TEMP/"
  expect "makes the binary executable" test -x "$(installed)"
  expect "writes the path output" same "$(output_value path)" "$(installed)"
  expect "writes the version output" same "$(output_value version)" v1.2.3
  expect "extracts only the binary, beside its marker" \
    same "$(ls -A "$RUNNER_TEMP/cardinalityd/v1.2.3")" "$(printf '.verified\ncardinalityd')"
  expect "removes the download directory" same "$(ls -A "$RUNNER_TEMP")" cardinalityd
  expect "leaves PATH alone" same "$(cat "$GITHUB_PATH")" ""
  expect "never prints the token" lacks "$out" test-token-value
  expect "sends the token to github.com only" \
    same "$(gh_env)" "GH_HOST=github.com GH_ENTERPRISE_TOKEN=test-token-value"
done

begin "downloads from the GitHub Enterprise Server instance the runner serves"
release v1.2.3
SERVER=https://ghes.example.com run_install v1.2.3
expect "exits 0" same "$code" 0
expect "sends the token to that host only" \
  same "$(gh_env)" "GH_HOST=ghes.example.com GH_ENTERPRISE_TOKEN=test-token-value"

for server in '' github.com http://github.com https://github.com/ https://github.com/x \
  https://user@github.com https://github.com:8443 $'https://github.com\n::warning::x'; do
  begin "rejects the server URL '$server'"
  release v1.2.3
  SERVER="$server" run_install v1.2.3
  refused "CARDINALITYD_SERVER_URL"
  expect "does not call gh" same "$(calls)" ""
done

begin "a GITHUB_SERVER_URL that differs from the action's server URL has no effect"
release v1.2.3
SERVER=https://github.com AMBIENT=https://attacker.example run_install v1.2.3
expect "exits 0" same "$code" 0
expect "calls gh for the action's host" \
  same "$(gh_env)" "GH_HOST=github.com GH_ENTERPRISE_TOKEN=test-token-value"

begin "GITHUB_SERVER_URL does not stand in for a missing server URL"
release v1.2.3
SERVER='' AMBIENT=https://github.com run_install v1.2.3
refused "CARDINALITYD_SERVER_URL"
expect "does not call gh" same "$(calls)" ""

begin "appends the install directory to GITHUB_PATH when asked"
release v1.2.3
ADD_TO_PATH=true run_install v1.2.3
expect "exits 0" same "$code" 0
expect "adds the directory" same "$(cat "$GITHUB_PATH")" "$RUNNER_TEMP/cardinalityd/v1.2.3"

begin "installs a pre-release, which the release workflow publishes too"
release v1.2.3-rc.1
run_install v1.2.3-rc.1
expect "exits 0" same "$code" 0
expect "downloads the pre-release's archive" contains "$(calls)" "cardinalityd_1.2.3-rc.1_linux_amd64.tar.gz"
expect "writes the version output" same "$(output_value version)" v1.2.3-rc.1

for version in v1.2 1.2.3 'v1.2.3; rm -rf /' main 0123456789abcdef0123456789abcdef01234567 \
  '' $'v1.2.3\n' 'v1.2.3-' 'v1.2.3-rc..1' 'v1.2.3-rc/1' 'v1.2.3+build'; do
  begin "rejects the version '$version'"
  release v1.2.3
  run_install "$version"
  refused "set the version input"
  expect "does not call gh" same "$(calls)" ""
done

begin "an invalid version cannot start a workflow command of its own"
release v1.2.3
run_install $'main\n::warning::injected'
refused "set the version input"
expect "keeps the message on one line" lacks "$out" $'\n::warning::'

for repo in owner 'owner/repo/extra' 'owner/repo; rm -rf /' '' 'owner/re po'; do
  begin "rejects the repository '$repo'"
  release v1.2.3
  REPO="$repo" run_install v1.2.3
  refused "owner/name"
  expect "does not call gh" same "$(calls)" ""
done

for platform in "Windows X64" "Linux X86" "macOS ARM" "Linux arm64"; do
  read -r os arch <<<"$platform"
  begin "rejects the platform $os $arch"
  release v1.2.3
  OS="$os" ARCH="$arch" run_install v1.2.3
  refused "unsupported"
  expect "does not call gh" same "$(calls)" ""
done

begin "refuses an archive whose SHA-256 differs from checksums.txt"
release v1.2.3
echo swapped >"$STUB_RELEASE/$ARCHIVE"
run_install v1.2.3
refused "does not match"

begin "refuses an archive that checksums.txt does not list"
release v1.2.3
grep -v linux_amd64 "$STUB_RELEASE/checksums.txt" >"$SANDBOX/c" && mv "$SANDBOX/c" "$STUB_RELEASE/checksums.txt"
run_install v1.2.3
refused "exactly once"

begin "refuses an archive that checksums.txt lists twice"
release v1.2.3
printf '%s  %s\n' "$(good_hash)" "$ARCHIVE" "$(good_hash)" "$ARCHIVE" >"$STUB_RELEASE/checksums.txt"
run_install v1.2.3
refused "exactly once"

begin "a line naming a longer file or a pattern does not list the archive"
release v1.2.3
printf '%s  %s\n' "$(good_hash)" "old/$ARCHIVE" "$(good_hash)" "$ARCHIVE.sig" \
  "$(good_hash)" "x$ARCHIVE" "$(good_hash)" "cardinalityd_1x2x3_linux_amd64.tar.gz" \
  >"$STUB_RELEASE/checksums.txt"
run_install v1.2.3
refused "exactly once"

begin "refuses a release without checksums.txt"
release v1.2.3
rm "$STUB_RELEASE/checksums.txt"
run_install v1.2.3
refused "lacks $ARCHIVE or checksums.txt"

begin "refuses a release without the archive of the platform"
release v1.2.3
rm "$STUB_RELEASE/$ARCHIVE"
run_install v1.2.3
refused "lacks $ARCHIVE or checksums.txt"

for printed in v1.2.4 v1.2.30 dev; do
  begin "refuses a binary that reports the version $printed"
  release v1.2.3 "$printed"
  run_install v1.2.3
  refused "instead of v1.2.3"
done

begin "a failed download installs nothing"
release v1.2.3
STUB_GH_FAIL_ON=download run_install v1.2.3
refused "could not download"

begin "refuses an archive without the binary"
release v1.2.3
tar -C "$SANDBOX/stage" -czf "$STUB_RELEASE/$ARCHIVE" LICENSE
(cd "$STUB_RELEASE" && sha256sum -- *.tar.gz >checksums.txt)
run_install v1.2.3
refused "holds no cardinalityd"

begin "refuses a binary that is a symbolic link in the archive"
release v1.2.3
echo kept >"$SANDBOX/target"
chmod 644 "$SANDBOX/target"
repack ln -s "$SANDBOX/target" cardinalityd
run_install v1.2.3
refused "not a regular file"
expect "leaves the link's target alone" same "$(stat -c %a "$SANDBOX/target")" 644

begin "refuses a binary that is a directory in the archive"
release v1.2.3
repack mkdir cardinalityd
run_install v1.2.3
refused "not a regular file"

begin "a second run in the job reuses the verified binary without calling gh"
release v1.2.3
run_install v1.2.3
: >"$STUB_LOG"
: >"$GITHUB_OUTPUT"
ADD_TO_PATH=true run_install v1.2.3
expect "exits 0" same "$code" 0
expect "does not call gh" same "$(calls)" ""
expect "writes the path output" same "$(output_value path)" "$(installed)"
expect "adds the directory to PATH" same "$(cat "$GITHUB_PATH")" "$RUNNER_TEMP/cardinalityd/v1.2.3"

begin "a binary without the marker is downloaded again"
release v1.2.3
mkdir -p "$RUNNER_TEMP/cardinalityd/v1.2.3"
printf '#!/bin/sh\necho unverified\n' >"$(installed)"
chmod 755 "$(installed)"
run_install v1.2.3
expect "exits 0" same "$code" 0
expect "calls gh" contains "$(calls)" "release download"
expect "replaces the binary" contains "$("$(installed)" --version)" "cardinalityd v1.2.3 "

finish
