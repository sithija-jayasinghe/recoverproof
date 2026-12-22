#!/usr/bin/env bash
# Installs the pinned Litestream (Linux x86_64) used by the real end-to-end
# test, checked against its published SHA-256, and prints the binary's path.
# Usage: scripts/install-litestream.sh <directory>
#
# CI and the release workflow both use this file, so the pin lives in one
# place. Dependabot cannot update it; the "Litestream version" workflow
# fails when a newer release exists. To update, take the new version and the
# checksum of litestream-<version>-linux-x86_64.tar.gz from that release's
# checksums.txt, and change both lines together.
set -euo pipefail

LITESTREAM_VERSION=0.5.21
LITESTREAM_SHA256=c6bf22d41d4d33a1b7bdcab72babba74f412d20b3404ac4079dd32902c914cb6

dir="${1:-}"
if [[ -z "$dir" ]]; then
  echo "usage: $0 <directory>" >&2
  exit 2
fi
mkdir -p "$dir"
archive="$dir/litestream.tar.gz"
curl -fsSL -o "$archive" \
  "https://github.com/benbjohnson/litestream/releases/download/v${LITESTREAM_VERSION}/litestream-${LITESTREAM_VERSION}-linux-x86_64.tar.gz"
echo "${LITESTREAM_SHA256}  ${archive}" | sha256sum -c - >&2
tar -xzf "$archive" -C "$dir" litestream
rm -f "$archive"
echo "$dir/litestream"
