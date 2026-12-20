#!/usr/bin/env bash
# Build the packages for all systems into dist/.
set -euo pipefail
cd "$(dirname "$0")"
rm -rf dist; mkdir dist
export CGO_ENABLED=0
go mod download
purego=$(go list -m -f '{{.Dir}}' github.com/ebitengine/purego)
for t in linux/amd64 linux/arm64 darwin/arm64 darwin/amd64 windows/amd64; do
  os=${t%/*}; arch=${t#*/}; name=mango-bridge-${os/darwin/macos}-$arch; exe=mango-bridge
  [ "$os" = windows ] && exe=mango-bridge.exe
  mkdir "dist/$name"
  GOOS=$os GOARCH=$arch go build -trimpath -ldflags '-s -w' -o "dist/$name/$exe" .
  cp README.md LICENSE config.example "dist/$name/"
  [ "$os" = darwin ] && install -m 644 "$purego/LICENSE" "dist/$name/LICENSE-purego"
  if [ "$os" = windows ]; then (cd dist && python3 -m zipfile -c "$name.zip" "$name")
  else tar -C dist -czf "dist/$name.tar.gz" "$name"; fi
  rm -r "dist/$name"
done
(cd dist && sha256sum -- * > SHA256SUMS)
