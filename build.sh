#!/usr/bin/env sh
set -eu
CDPATH= cd -- "$(dirname -- "$0")"
mkdir -p bin
tmp=$(mktemp bin/.capy-proxy.XXXXXX)
trap 'rm -f -- "$tmp"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
CGO_ENABLED=0 go build -trimpath -o "$tmp" ./cmd/capy-proxy
chmod 755 "$tmp"
mv -f -- "$tmp" bin/capy-proxy
