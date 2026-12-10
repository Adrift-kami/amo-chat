#!/usr/bin/env bash
# 服务器上每天跑一次的热备份（不停服）。
# 装法：crontab -e -u root
#   30 4 * * * /opt/amo-chat/backup.sh >> /var/log/amo-backup.log 2>&1
set -euo pipefail

APP=/opt/amo-chat
BK="$APP/backups"
KEEP_DAYS=14
STAMP=$(date +%F-%H%M)

mkdir -p "$BK"
"$APP/amo-chat-linux" -data "$APP/data" -backup "$BK/amo-$STAMP.db"
echo "$(date '+%F %T') 备份完成 amo-$STAMP.db $(du -h "$BK/amo-$STAMP.db" | cut -f1)"

# 只留最近 14 天
find "$BK" -name 'amo-*.db' -type f -mtime +$KEEP_DAYS -delete

# 顺手检查上传目录占用
du -sh "$APP/data/uploads" 2>/dev/null || true
