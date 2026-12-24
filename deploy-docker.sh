#!/usr/bin/env bash
# Build first, then switch containers. Never remove a data mount or force-untag an image.
set -euo pipefail
cd -- "$(dirname -- "$0")"

fail() { echo "部署中止：$*" >&2; exit 1; }
if (( $# > 1 )) || [[ ${1:-} != '' && ${1:-} != --build-only ]]; then
    fail '用法：./deploy-docker.sh [--build-only]'
fi
exec 9<.
flock -n 9 || fail '另一个部署正在进行中'
name=capy-proxy
stamp=$(date +%Y%m%d-%H%M%S)
image=$name-$stamp
existing=$(docker image ls -q "$image:latest")
[[ -z $existing ]] || fail "镜像 $image 已存在，请稍后重试"
work=$(mktemp -d)
built=false
old=''
new=''
source_container=''
backup_tmp=''
old_image=''
old_id=''
was_running=false
swapping=false
committed=false
cleanup() {
    local status=$?
    trap - EXIT INT TERM
    set +e
    rm -rf -- "$work"
    if [[ -n $backup_tmp ]]; then rm -f -- "$backup_tmp"; fi
    if [[ -n $source_container ]]; then docker rm "$source_container" >/dev/null; fi
    if $built && ! $committed; then
        if [[ -n $new ]]; then
            docker stop -t 30 "$new" >/dev/null
            docker rm "$new" >/dev/null
        fi
        if $swapping; then
            echo '正在恢复旧容器…' >&2
            if [[ $(docker inspect -f '{{.Name}}' "$old") != "/$name" ]]; then
                docker rename "$old" "$name"
            fi
            if $was_running; then docker start "$old" >/dev/null; fi
        fi
        docker image rm "$image" >/dev/null
    fi
    exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# build.sh writes bin/capy-proxy relative to itself. Keep the host binary intact.
cp -a build.sh cmd internal go.mod go.sum "$work/"
GOOS=linux "$work/build.sh"
cp -a Dockerfile .dockerignore start.sh models.json admin "$work/"
docker build -t "$image" "$work"
echo "已构建镜像：$image"
[[ ${1:-} != --build-only ]] || exit 0
built=true

port=${CAPY_DOCKER_PORT:-8787}
[[ $port =~ ^[1-9][0-9]{0,4}$ ]] && (( port <= 65535 )) || fail '宿主端口无效'
data=$(realpath -m -- "${CAPY_RELAY_DATA:-data}")
config=${CAPY_CONFIG_FILE:-config.json}
args=(--publish "127.0.0.1:$port:8787" --user "$(id -u):$(id -g)" --stop-timeout 30)
if [[ -e $config || -n ${CAPY_CONFIG_FILE:-} ]]; then
    [[ -f $config && -r $config ]] || fail "无法读取配置：$config"
    # Snapshot configuration outside the image. A rollback retains the old settings.
    jq -e '.host = "0.0.0.0" | .port = 8787' "$config" > "$work/config.json"
    chmod 600 "$work/config.json"
fi

internal_network=${CAPY_DOCKER_INTERNAL_NETWORK:-}
old=$(docker ps -aq --no-trunc --filter "name=^/$name$")
if [[ -n $old ]]; then
    if [[ -z $internal_network ]]; then
        internal_network=$(docker inspect -f '{{if index .NetworkSettings.Networks "capy-internal"}}capy-internal{{end}}' "$old")
    fi
    old_image=$(docker inspect -f '{{.Config.Image}}' "$old")
    old_id=$(docker inspect -f '{{.Image}}' "$old")
    [[ $old_image =~ ^capy-proxy(-[0-9]{8}-[0-9]{6})?(:[a-zA-Z0-9_.-]+)?$ ]] || fail "同名容器使用其他镜像：$old_image"
    [[ $(docker inspect -f '{{.HostConfig.AutoRemove}}' "$old") == false ]] || fail '无法安全回滚 --rm 容器'
    mounted=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/app/data"}}{{.Type}}:{{.Source}}{{end}}{{end}}' "$old")
    [[ $mounted == "bind:$data" ]] || fail '旧容器 /app/data 不是同一宿主目录，请核对 CAPY_RELAY_DATA'
    was_running=$(docker inspect -f '{{.State.Running}}' "$old")
else
    if [[ -f $data/pool-runtime.lock ]]; then
        flock -n 8 8<"$data/pool-runtime.lock" || fail '请先停止占用该数据目录的本机服务（./start.sh）'
    fi
    # A legacy capy-proxy:latest image may exist without a container.
    old_id=$(docker image ls -q --no-trunc "$name:latest")
    if [[ -n $old_id ]]; then
        old_image=$name:latest
        source_container=$(docker create "$old_id")
    fi
fi

if [[ -n $internal_network ]]; then
    [[ $(docker network inspect -f '{{.Driver}}:{{.Internal}}' -- "$internal_network") == bridge:true ]] || fail '指定网络必须是已存在的内部 bridge 网络'
fi

if [[ -n $old || -e $data/capy-proxy.sqlite3 ]]; then
    [[ -s $data/capy-proxy.sqlite3 && -s $data/mailbox.key ]] || fail '原数据库或 mailbox.key 缺失，拒绝创建空号池'
    args+=(--env CAPY_REQUIRE_CURRENT_DB=1)
else
    mkdir -p -m 700 -- "$data"
    contents=$(ls -A -- "$data")
    [[ -z $contents ]] || fail '数据目录非空且没有 SQLite 数据库，拒绝自动导入或初始化'
fi
args+=(--mount "type=bind,src=$data,dst=/app/data")

# Preserve the executable actually being replaced, not the just-built one.
if [[ -n $old_id || -f bin/capy-proxy ]]; then
    mkdir -p -m 700 backups
    backup="backups/$image"
    [[ ! -e $backup && ! -L $backup ]] || fail "备份已存在：$backup"
    backup_tmp=$(mktemp backups/.capy-proxy.XXXXXX)
    if [[ -n $old_id ]]; then
        docker cp -L "${old:-$source_container}:/app/bin/capy-proxy" "$backup_tmp"
    else
        cp bin/capy-proxy "$backup_tmp"
    fi
    [[ -f $backup_tmp && -s $backup_tmp ]] || fail '二进制备份失败'
    chmod 700 "$backup_tmp"
    mv -T -- "$backup_tmp" "$backup"
    backup_tmp=''
    echo "旧版二进制已备份：$backup"
fi
if [[ -n $source_container ]]; then
    docker rm "$source_container" >/dev/null
    source_container=''
fi

new=$(docker create --name "$image-new" "${args[@]}" "$image")
if [[ -f $work/config.json ]]; then
    docker cp -a "$work/config.json" "$new:/app/config.json"
fi
if [[ -n $old ]]; then
    swapping=true
    if $was_running; then docker stop -t 30 "$old" >/dev/null; fi
    docker rename "$old" "$image-old"
fi
docker rename "$new" "$name"
docker start "$new" >/dev/null
if [[ -n $internal_network ]]; then
    docker network connect -- "$internal_network" "$new"
fi
for ((i=0; i<35; i++)); do
    state=$(docker inspect -f '{{.State.Status}}:{{.State.Health.Status}}' "$new")
    [[ $state == running:starting ]] || break
    sleep 1
done
[[ $state == running:healthy ]] || fail "新容器健康检查失败：$state"
docker update --restart unless-stopped "$new" >/dev/null
committed=true
if [[ -n $old ]]; then docker rm "$old" >/dev/null; fi
# A tag moved by another build must never be deleted.
if [[ -n $old_image && $(docker image inspect -f '{{.Id}}' "$old_image" 2>/dev/null) == "$old_id" ]]; then
    docker image rm "$old_image" || echo "旧镜像仍被占用，已保留：$old_image" >&2
fi
echo "已部署 $image，管理页：http://127.0.0.1:$port/admin"
