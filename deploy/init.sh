#!/usr/bin/env bash
# 服务器初始化（只在 Ubuntu/Debian 上跑一次）。用 root 执行：
#   bash init.sh chat.example.com
#
# 做四件事：建用户和目录 → 装 Caddy 并配反代 → 防火墙只开 22/80/443 → 装 systemd 单元和每日备份
set -euo pipefail

DOMAIN="${1:-}"
[ -n "$DOMAIN" ] || { echo "用法: bash init.sh chat.example.com"; exit 1; }

APP=/opt/amo-chat

echo "==> 1/5 系统包"
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
apt-get install -y -qq curl ca-certificates ufw gnupg debian-keyring debian-archive-keyring apt-transport-https >/dev/null

echo "==> 2/5 建用户和目录"
id -u amo >/dev/null 2>&1 || useradd --system --home "$APP" --shell /usr/sbin/nologin amo
mkdir -p "$APP/data" "$APP/data/uploads" "$APP/backups"
chown -R amo:amo "$APP"
chmod 750 "$APP" "$APP/data"

echo "==> 3/5 Caddy"
if ! command -v caddy >/dev/null 2>&1; then
  curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/gpg.key' | gpg --dearmor -o /usr/share/keyrings/caddy-stable-archive-keyring.gpg
  curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/debian.deb.txt' > /etc/apt/sources.list.d/caddy-stable.list
  apt-get update -qq && apt-get install -y -qq caddy
fi
cat > /etc/caddy/Caddyfile <<EOF
$DOMAIN {
	encode zstd gzip
	reverse_proxy 127.0.0.1:8443 {
		header_up X-Forwarded-For {remote_host}
		header_up X-Forwarded-Proto {scheme}
		flush_interval -1
	}
	request_body {
		max_size 60MB
	}
	header {
		Strict-Transport-Security "max-age=31536000; includeSubDomains"
		-Server
	}
	log {
		output file /var/log/caddy/amo-chat.log {
			roll_size 20MiB
			roll_keep 5
		}
	}
}
EOF
systemctl enable --now caddy
systemctl reload caddy || systemctl restart caddy

echo "==> 4/5 防火墙（只开 22/80/443；8443 保持本机）"
ufw --force reset >/dev/null
ufw default deny incoming >/dev/null
ufw default allow outgoing >/dev/null
ufw allow 22/tcp >/dev/null
ufw allow 80/tcp >/dev/null
ufw allow 443/tcp >/dev/null
ufw --force enable >/dev/null
ufw status

echo "==> 5/5 systemd + 每日备份"
# 单元文件就在本脚本旁边（deploy/amo-chat.service），别去 /opt 找——那里还没有文件
if [ -f "$(dirname "$0")/amo-chat.service" ]; then
  cp "$(dirname "$0")/amo-chat.service" /etc/systemd/system/amo-chat.service
else
  echo "!! 找不到 amo-chat.service，请把 deploy/ 整个目录传上来再跑"; exit 1
fi
chmod 644 /etc/systemd/system/amo-chat.service
systemctl daemon-reload
systemctl enable amo-chat || true

cat > "$APP/backup.sh" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
APP=/opt/amo-chat
BK="$APP/backups"
mkdir -p "$BK"
STAMP=$(date +%F-%H%M)
"$APP/amo-chat-linux" -data "$APP/data" -backup "$BK/amo-$STAMP.db"
echo "$(date '+%F %T') 备份 amo-$STAMP.db $(du -h "$BK/amo-$STAMP.db" | cut -f1)"
find "$BK" -name 'amo-*.db' -type f -mtime +14 -delete
EOF
chmod 700 "$APP/backup.sh"
chown amo:amo "$APP/backup.sh"
echo "30 4 * * * root $APP/backup.sh >> /var/log/amo-backup.log 2>&1" > /etc/cron.d/amo-backup
chmod 644 /etc/cron.d/amo-backup

echo
echo "初始化完成。接下来在本地执行："
echo "  ./deploy/deploy.sh root@<服务器IP> --db    # 首次：连数据库一起传"
echo "然后浏览器打开 https://$DOMAIN 验证证书"
