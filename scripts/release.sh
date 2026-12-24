#!/usr/bin/env bash
# Build the release archives into dist/. Usage: scripts/release.sh 0.3.0
set -euo pipefail
version="${1:?usage: scripts/release.sh <version>}"
cd "$(dirname "$0")/.."
[[ -z "$(git status --porcelain)" ]] || { echo "commit first: the archives are built from what is committed" >&2; exit 1; }
sha=$(git rev-parse --short HEAD)
rm -rf dist && mkdir dist
for t in darwin/arm64 darwin/amd64 linux/arm64 linux/amd64; do
  name="hook-observatory-${version}-${t%/*}-${t#*/}"
  dir="dist/${name}"
  mkdir "$dir"
  GOOS="${t%/*}" GOARCH="${t#*/}" CGO_ENABLED=0 go build -trimpath \
    -ldflags "-s -w -X main.version=${version} -X main.gitSHA=${sha}" -o "${dir}/hook-observatory" ./cmd/hook-observatory
  cp install.sh config.example.yaml LICENSE README.md "$dir/"
  tar -czf "dist/${name}.tar.gz" -C dist "$name"
  rm -r "$dir"
done
(cd dist && shasum -a 256 *.tar.gz | tee SHA256SUMS)
