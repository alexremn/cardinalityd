#!/usr/bin/env bash
# Writes the Homebrew cask of a release to stdout, from its checksums.txt.
# Usage: tools/homebrew-cask.sh vX.Y.Z dist/checksums.txt
set -euo pipefail

tag="${1:?usage: $0 vX.Y.Z CHECKSUMS}"
sums="${2:?usage: $0 vX.Y.Z CHECKSUMS}"
[[ "$tag" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "$0: '$tag' is not a release tag vX.Y.Z" >&2; exit 1; }
version="${tag#v}"

sha() {
  local archive="cardinalityd_${version}_$1.tar.gz" sum
  sum=$(awk -v f="$archive" '$2 == f { print $1 }' "$sums")
  [[ "$sum" =~ ^[0-9a-f]{64}$ ]] || { echo "$0: no checksum for $archive in $sums" >&2; exit 1; }
  printf '%s' "$sum"
}

# Computed first: a failure inside the here-document would not stop the script.
mac_arm=$(sha darwin_arm64); mac_intel=$(sha darwin_amd64)
linux_arm=$(sha linux_arm64); linux_intel=$(sha linux_amd64)

url='https://github.com/alexremn/cardinalityd/releases/download/v#{version}/cardinalityd_#{version}'
cat <<EOF
# Written by the release workflow of alexremn/cardinalityd. Do not edit.
cask "cardinalityd" do
  version "$version"

  on_macos do
    on_arm do
      sha256 "$mac_arm"
      url "${url}_darwin_arm64.tar.gz"
    end
    on_intel do
      sha256 "$mac_intel"
      url "${url}_darwin_amd64.tar.gz"
    end
  end
  on_linux do
    on_arm do
      sha256 "$linux_arm"
      url "${url}_linux_arm64.tar.gz"
    end
    on_intel do
      sha256 "$linux_intel"
      url "${url}_linux_amd64.tar.gz"
    end
  end

  name "cardinalityd"
  desc "Find the metrics and labels that drive time series count and cost"
  homepage "https://github.com/alexremn/cardinalityd"

  livecheck do
    skip "Updated by the release workflow."
  end

  binary "cardinalityd"

  # The binaries are not notarized.
  postflight do
    if OS.mac?
      system_command "/usr/bin/xattr", args: ["-dr", "com.apple.quarantine", "#{staged_path}/cardinalityd"]
    end
  end
end
EOF
