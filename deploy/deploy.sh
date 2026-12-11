#!/usr/bin/env bash
# 一键发布：本机编译 Linux 二进制 → 传到服务器 → 重启服务
#
# 用法：
#   ./deploy/deploy.sh root@1.2.3.4              # 只更新程序和前端
#   ./deploy/deploy.sh root@1.2.3.4 --db         # 顺便把本地 dist/data 推上去（首次迁移用）
#
# 前提：服务器按 deploy/README.md 初始化过一次（用户 amo、目录 /opt/amo-chat、systemd 单元）
set -euo pipefail

HOST="${1:-}"
shift || true
WITH_DB=0
for a in "$@"; do
  case "$a" in
    --db) WITH_DB=1 ;;
    *) echo "未知参数: $a"; exit 1 ;;
  esac
done
[ -n "$HOST" ] || { echo "用法: $0 user@host [--db]"; exit 1; }

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

export GOPROXY=https://goproxy.cn,direct GOTOOLCHAIN=local CGO_ENABLED=0
export GOOS=linux GOARCH=amd64
echo "==> 编译 linux/amd64"
(cd server && go build -ldflags "-s -w" -o ../dist/amo-chat-linux .)
ls -la dist/amo-chat-linux

echo "==> 传二进制"
scp dist/amo-chat-linux "$HOST:/opt/amo-chat/amo-chat-linux.new"

if [ "$WITH_DB" = "1" ]; then
  echo "==> 先让服务器热备份现有库，再用本地库覆盖"
  ssh "$HOST" 'set -e; mkdir -p /opt/amo-chat/backups;
    /opt/amo-chat/amo-chat-linux -data /opt/amo-chat/data -backup /opt/amo-chat/backups/before-migrate-$(date +%F-%H%M%S).db || true'
  echo "==> 传数据库（会覆盖远端 amo.db，WAL 文件一并清掉）"
  scp dist/data/amo.db "$HOST:/opt/amo-chat/data/amo.db.new"
fi

echo "==> 切换 + 重启"
ssh "$HOST" 'set -e
  cd /opt/amo-chat
  systemctl stop amo-chat
  mv amo-chat-linux.new amo-chat-linux
  chmod 755 amo-chat-linux
  if [ -f data/amo.db.new ]; then
    mv data/amo.db.new data/amo.db
    rm -f data/amo.db-wal data/amo.db-shm
    chown amo:amo data/amo.db
  fi
  chown amo:amo amo-chat-linux
  systemctl start amo-chat
  sleep 2
  systemctl --no-pager --lines=5 status amo-chat | head -12
  curl -sf http://127.0.0.1:8443/healthz && echo " <- healthz ok"'

echo "==> 完成"
