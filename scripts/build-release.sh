#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
VERSION="${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}"
mkdir -p dist
for arch in amd64 arm64; do
  echo "building linux/${arch} version ${VERSION}"
  CGO_ENABLED=0 GOOS=linux GOARCH="${arch}" go build \
    -trimpath \
    -ldflags "-s -w -X main.version=${VERSION}" \
    -o "dist/hermets-gatekeeper-linux-${arch}" \
    ./cmd/hermets-gatekeeper
done
