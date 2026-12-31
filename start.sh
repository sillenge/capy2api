#!/usr/bin/env sh
# The only service launcher. Never reads stdin or opens a browser.
set -eu
root=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
bin=${CAPY_PROXY_BIN:-"$root/bin/capy-proxy"}

usage() {
  echo '用法: ./start.sh [start|stop|restart] [--data 目录] [--config 文件] [--admin-config 文件]' >&2
  exit 2
}

# Check the open lock rather than the binary path: ./build.sh may have
# replaced the executable since this gateway started.
holds_gateway_lock() {
  for fd in /proc/"$pid"/fd/*; do
    if [ "$fd" -ef "$data/gateway/gateway.lock" ]; then
      return 0
    fi
  done
  return 1
}

stop_service() {
  # Parse a copy of the arguments so restart can exec with the original flags.
  data=${CAPY_RELAY_DATA:-data}
  while [ "$#" -gt 0 ]; do
    case $1 in
      --data|-data) [ "$#" -ge 2 ] || usage; data=$2; shift ;;
      --data=*|-data=*) data=${1#*=} ;;
      --config|-config|--admin-config|-admin-config) [ "$#" -ge 2 ] || usage; shift ;;
      --config=*|-config=*|--admin-config=*|-admin-config=*) ;;
      *) usage ;;
    esac
    shift
  done
  case $data in /*) ;; *) data=$root/${data:-data} ;; esac

  # pool-runtime.lock retains the last PID after the service exits.
  lock=$data/pool-runtime.lock
  if [ ! -s "$lock" ]; then
    echo 'Capy-Proxy 未运行。'
    return
  fi
  pid=$(cat "$lock")
  case $pid in ''|0*|*[!0-9]*) echo "无效的进程号：$lock" >&2; exit 1 ;; esac
  if [ ! "/proc/$pid/cwd" -ef "$data/gateway" ]; then
    echo 'Capy-Proxy 未运行。'
    return
  fi
  if ! holds_gateway_lock; then
    echo "无法确认 PID $pid 是该网关进程，已取消操作。" >&2
    exit 1
  fi

  kill -TERM "$pid"
  remaining=30
  while [ -e "/proc/$pid/cwd" ]; do
    if [ "$remaining" -eq 0 ]; then
      echo "等待 Capy-Proxy 停止超时（PID $pid）。" >&2
      exit 1
    fi
    sleep 1
    remaining=$((remaining - 1))
  done
  echo "Capy-Proxy 已停止（PID $pid）。"
}

case ${1:-} in
  stop) shift; stop_service "$@"; exit 0 ;;
  start|restart) action=$1; shift ;;
  *) action=start ;;
esac
case $bin in */*) ;; *) bin=$(command -v "$bin" || :) ;; esac
if [ ! -f "$bin" ] || [ ! -x "$bin" ]; then
  echo 'Go 主服务尚未构建。请先运行 ./build.sh，或设置 CAPY_PROXY_BIN。' >&2
  exit 1
fi
if [ "$action" = restart ]; then
  stop_service "$@"
fi

# A TTY can share the user's Wayland session without inheriting its display.
if [ -z "${DISPLAY:-}${WAYLAND_DISPLAY:-}" ] && [ -n "${XDG_RUNTIME_DIR:-}" ] &&
   [ -O "$XDG_RUNTIME_DIR" ] && [ -S "$XDG_RUNTIME_DIR/wayland-0" ] &&
   [ -O "$XDG_RUNTIME_DIR/wayland-0" ]; then
  export WAYLAND_DISPLAY=wayland-0
fi
exec "$bin" --root "$root" "$@"
