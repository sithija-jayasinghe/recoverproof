#!/usr/bin/env bash
# Installs the pinned VersityGW (Linux x86_64), a real S3 server that the
# tests run against, checked against its published SHA-256, and prints the
# binary's path.
# Usage: scripts/install-s3-server.sh <directory>
#
# Dependabot cannot update it; the "Pinned test programs" workflow fails when
# a newer release exists. To update, take the new version and the checksum of
# versitygw_v<version>_Linux_x86_64.tar.gz from that release's checksums.txt,
# and change both lines together.
set -euo pipefail

VERSITYGW_VERSION=1.12.0
VERSITYGW_SHA256=15b44981a0e50e3c96eaa44c416b396a12122fe3f625e71f2db1c26cf36d508e

dir="${1:-}"
if [[ -z "$dir" ]]; then
  echo "usage: $0 <directory>" >&2
  exit 2
fi
mkdir -p "$dir"
archive="$dir/versitygw.tar.gz"
name="versitygw_v${VERSITYGW_VERSION}_Linux_x86_64"
curl -fsSL -o "$archive" \
  "https://github.com/versity/versitygw/releases/download/v${VERSITYGW_VERSION}/${name}.tar.gz"
echo "${VERSITYGW_SHA256}  ${archive}" | sha256sum -c - >&2
tar -xzf "$archive" -C "$dir" --strip-components=1 "$name/versitygw"
rm -f "$archive"
echo "$dir/versitygw"
