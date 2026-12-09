#!/usr/bin/env bash
# 墨聊 · 本地启动（Linux / macOS）
set -e
cd "$(dirname "$0")"

BIN="./dist/amo-chat-linux"
[ -f "$BIN" ] || { echo "找不到 $BIN"; exit 1; }
chmod +x "$BIN" 2>/dev/null || true

mkdir -p data/local
PORT="${PORT:-8443}"

echo
echo "  墨聊启动中…"
echo "  本机访问： http://127.0.0.1:$PORT"
echo "  局域网：   http://$(hostname -I 2>/dev/null | awk '{print $1}'):$PORT"
echo "  前端直读： ./server/web（改完刷新浏览器即可，不用重新编译）"
echo "  Ctrl+C 停止"
echo

exec "$BIN" -addr "0.0.0.0:$PORT" -data ./data/local -web ./server/web
