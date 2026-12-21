#!/usr/bin/env bash
# Builds release archives and a SHA256SUMS file into dist/.
# Usage: scripts/build-release.sh v1.2.3
set -euo pipefail

version="${1:-}"
if [[ ! "$version" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "usage: $0 vMAJOR.MINOR.PATCH" >&2
  exit 2
fi

cd "$(dirname "$0")/.."
commit="$(git rev-parse --short HEAD)"
pkg="github.com/sithija-jayasinghe/recoverproof/internal/version"
ldflags="-s -w -X ${pkg}.Version=${version} -X ${pkg}.Commit=${commit}"
targets="linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64"

rm -rf dist
mkdir -p dist

for target in $targets; do
  goos="${target%/*}"
  goarch="${target#*/}"
  name="recoverproof_${version#v}_${goos}_${goarch}"
  work="dist/${name}"
  mkdir -p "$work"
  bin="recoverproof"
  [[ "$goos" == "windows" ]] && bin="recoverproof.exe"

  CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" \
    go build -trimpath -ldflags "$ldflags" -o "${work}/${bin}" ./cmd/recoverproof
  cp LICENSE README.md CHANGELOG.md "$work/"

  if [[ "$goos" == "windows" ]]; then
    (cd dist && zip -qr "${name}.zip" "$name")
  else
    tar -C dist -czf "dist/${name}.tar.gz" "$name"
  fi
  rm -rf "$work"
  echo "built ${name}"
done

cd dist
if command -v sha256sum >/dev/null; then
  sha256sum -- *.tar.gz *.zip > SHA256SUMS
else
  shasum -a 256 -- *.tar.gz *.zip > SHA256SUMS
fi
cat SHA256SUMS
