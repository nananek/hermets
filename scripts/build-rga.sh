#!/bin/sh
set -eu
cd "$(dirname "$0")/.."

RGA_COMMIT="${RGA_COMMIT:-50d1da01b72ee73cfd96c08204078081951ad61b}"
GO_IMAGE="${GO_IMAGE:-golang:1.27.4}"
OUT_DIR="${OUT_DIR:-dist}"
RGA_SOURCE_DIR="${RGA_SOURCE_DIR:-}"

tmpdir=""
if [ -z "$RGA_SOURCE_DIR" ]; then
  tmpdir="$(mktemp -d)"
  trap 'rm -rf "$tmpdir"' EXIT
  RGA_SOURCE_DIR="$tmpdir/src"
  mkdir -p "$RGA_SOURCE_DIR"
  curl -fsSL "https://codeload.github.com/nananek/remote-gpg-agent/tar.gz/${RGA_COMMIT}" \
    | tar -xz -C "$RGA_SOURCE_DIR" --strip-components=1
fi

if [ ! -f "$RGA_SOURCE_DIR/cmd/rga/main.go" ]; then
  echo "remote-gpg-agent source not found at $RGA_SOURCE_DIR" >&2
  exit 1
fi

mkdir -p "$OUT_DIR"
out_abs="$(cd "$OUT_DIR" && pwd)"

docker run --rm \
  -v "$RGA_SOURCE_DIR":/src:ro \
  -v "$out_abs":/out \
  -w /src \
  -e CGO_ENABLED=0 \
  -e GOFLAGS="-mod=vendor -buildvcs=false" \
  -e GOPROXY=off \
  "$GO_IMAGE" sh -c '
    set -eu
    for arch in amd64 arm64; do
      echo "building rga linux/${arch}"
      GOOS=linux GOARCH="$arch" go build \
        -mod=vendor -trimpath -buildvcs=false -ldflags="-s -w" \
        -o "/out/rga-linux-${arch}" ./cmd/rga
    done
  '
