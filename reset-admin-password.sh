#!/usr/bin/env bash
# Local recovery only. Do not put the password in argv, the environment or logs.
set -euo pipefail
root=$(cd -- "$(dirname -- "$0")" && pwd)
IFS= read -r -s -p '新的 /admin 密码（10–256 个字符）: ' first </dev/tty || exit 1
printf '\n' >&2
IFS= read -r -s -p '再次输入: ' second </dev/tty || exit 1
printf '\n' >&2
[[ $first == "$second" ]] || { echo '两次密码不一致，未修改。' >&2; exit 1; }
printf '%s' "$first" | "$root/start.sh" --reset-admin-password "$@"
