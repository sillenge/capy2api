#!/usr/bin/env sh
# The only service launcher. Never reads stdin or opens a browser.
set -eu
root=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
if [ -n "${CAPY_PROXY_BIN:-}" ]; then
  exec "$CAPY_PROXY_BIN" --root "$root" "$@"
fi
if [ ! -x "$root/bin/capy-proxy" ]; then
  echo 'Go 主服务尚未构建。请先运行 ./build.sh，或设置 CAPY_PROXY_BIN。' >&2
  exit 1
fi
exec "$root/bin/capy-proxy" --root "$root" "$@"
