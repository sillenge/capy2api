#!/usr/bin/env bash
# Run the API bridge in sub2api's network namespace without publishing a Docker port.
set -euo pipefail
cd -- "$(dirname -- "$0")"
app=${1:-sub2api-local-app-1}
port=${CAPY_BRIDGE_PORT:-8787}
if ! [[ $port =~ ^[1-9][0-9]{0,4}$ ]] || (( port > 65535 )); then
    echo 'CAPY_BRIDGE_PORT 应为宿主机 Capy-Proxy 的端口号' >&2
    exit 1
fi

info=$(docker inspect --type container --format '{{.Id}} {{.State.Running}} {{.HostConfig.NetworkMode}}' -- "$app")
read -r id running mode <<<"$info"
if [[ $running != true || $mode == host || $mode == container:* ]]; then
    echo '需要正在运行并使用独立网络命名空间的 sub2api 应用容器' >&2
    exit 1
fi

scratch=$(mktemp -d)
cleanup() {
    if [[ -s $scratch/cid ]]; then
        docker rm -f "$(cat "$scratch/cid")" >/dev/null 2>&1 || true
    fi
    if [[ -n ${watcher:-} ]]; then kill "$watcher" 2>/dev/null || true; fi
    if [[ -n ${relay:-} ]]; then kill "$relay" 2>/dev/null || true; fi
    wait || true
    rm -rf -- "$scratch"
}
trap cleanup EXIT
trap 'exit 0' INT TERM
CGO_ENABLED=0 go build -trimpath -o "$scratch/bridge" ./cmd/sub2api-bridge
# Only the sidecar gets this socket. No listener on the Docker gateway or LAN.
socat "UNIX-LISTEN:$scratch/gateway.sock,mode=0600,fork" "TCP4:127.0.0.1:$port" &
relay=$!
for ((i=0; i<100; i++)); do
    [[ -S $scratch/gateway.sock ]] && break
    kill -0 "$relay"
    sleep 0.02
done
[[ -S $scratch/gateway.sock ]] || exit 1

docker wait "$id" >/dev/null &
watcher=$!
docker run --rm --pull=never --cidfile "$scratch/cid" --name "capy-loopback-${id:0:12}-$port" \
    --network "container:$id" --user "$(id -u):$(id -g)" --read-only \
    --cap-drop ALL --security-opt no-new-privileges \
    --mount "type=bind,src=$scratch/bridge,dst=/bridge,readonly" \
    --mount "type=bind,src=$scratch/gateway.sock,dst=/gateway.sock,readonly" \
    alpine:3.21 /bridge "$port" &
proxy=$!
wait -n "$proxy" "$watcher" "$relay"
