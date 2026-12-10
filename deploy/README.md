# 上服务器

单文件二进制 + SQLite，不需要 Docker、不需要数据库服务。一台 1 核 1G 的小机器就能跑。

## 0. 需要什么

| 东西 | 说明 |
|---|---|
| 一台 Linux 服务器 | Ubuntu 22.04/24.04 或 Debian 12 最省事（init.sh 按这两个写的） |
| 一个域名 | **必须有**，因为要 HTTPS。Let's Encrypt 不给裸 IP 签证书 |
| 服务器 root | 或者有 sudo 的账号 |

没有域名的话只能自己签证书，安卓端会直接拒绝连接（除非改 App 的信任配置）——不折腾这个，买个几十块的域名省事。

## 1. 服务器初始化（一次）

```bash
# 把 deploy/ 目录传到服务器，然后
scp -r deploy/* root@<IP>:/root/deploy/
ssh root@<IP> 'cd /root/deploy && bash init.sh chat.example.com'
```

`init.sh` 会：建 `amo` 用户和 `/opt/amo-chat` 目录 → 装 Caddy 并配好反代 → 防火墙只开 22/80/443 →
装 systemd 单元 → 加每天 4:30 的自动备份。

DNS 记得提前把 `chat.example.com` 的 A 记录指向服务器 IP，Caddy 申请证书需要能访问到 80 端口。

## 2. 发布

本地（Git Bash）：

```bash
./deploy/deploy.sh root@<IP> --db     # 首次：带数据库
./deploy/deploy.sh root@<IP>          # 以后：只更新程序
```

脚本会编译 linux/amd64 → 传上去 → 停服务 → 换二进制 → 重启 → 打 `/healthz` 验证。

`--db` 会**先用热备份存一份服务器上的现有库**（`/opt/amo-chat/backups/before-migrate-*.db`），再覆盖，不会直接毁数据。

## 3. 验证

```bash
curl -sI https://chat.example.com/healthz | head -3        # 200 ok
curl -sI https://chat.example.com/ | grep -i strict        # HSTS
ssh root@<IP> journalctl -u amo-chat -f                    # 看日志
ssh root@<IP> 'systemctl status caddy amo-chat'
```

手机上打开 `https://chat.example.com`，用原来的账号密码登录，历史消息应该都在。

## 4. 手机 App 换地址

```bash
# 改 android/server.properties
serverUrl=https://chat.example.com
# 重新打包
cd android && JAVA_HOME=~/tools/jdk17 ANDROID_HOME=~/tools/android-sdk \
  ~/tools/gradle-8.7/bin/gradle assembleDebug
```

装新 APK，旧的那个可以直接覆盖安装（同签名）。

## 5. 日常维护

| 事 | 命令 |
|---|---|
| 看日志 | `journalctl -u amo-chat -f` |
| 重启 | `systemctl restart amo-chat` |
| 手动备份 | `/opt/amo-chat/backup.sh` |
| 备份在哪 | `/opt/amo-chat/backups/`（保留 14 天） |
| 看附件占用 | `du -sh /opt/amo-chat/data/uploads` |
| 下载备份到本地 | `scp root@<IP>:/opt/amo-chat/backups/amo-*.db ./` |
| 恢复 | 停服务 → 把备份换成 `data/amo.db` → 删掉 `data/amo.db-wal/-shm` → 启服务 |
| 生成邀请码 | `sudo -u amo /opt/amo-chat/amo-chat-linux -data /opt/amo-chat/data -gen-invite 邀请码` |
| 设管理员 | `sudo -u amo /opt/amo-chat/amo-chat-linux -data /opt/amo-chat/data -role 用户名:admin` |

## 6. 公网上被打了怎么办

代码这边的闸门（都有 `-` 参数可调，`-h` 能看默认值）：

| 闸门 | 默认 | 说明 |
|---|---|---|
| `-max-conns` | 512 | 总连接上限，超了直接关 socket |
| `-max-conns-per-ip` | 24 | 单 IP 连接上限（防一个 IP 占满） |
| `-ip-rpm` | 600 | 单 IP 每分钟请求数 |
| `-max-uploads-mb` | 10240 | 上传目录总上限（默认 10GB） |
| 每人每天上传 | 500MB | 写死在代码里 |
| 附件保留期 | 7 天 | `-file-ttl`，到期从沙箱删掉，消息标成「已过期」 |
| 附件清理间隔 | 1 小时 | `-file-sweep` |
| WS 灌消息 | 40 条/10 秒 | 超了断开（1008） |
| 同一账号 WS | 8 条 | 超了拒绝 |
| 长轮询 | 同 agent 4 个 / 全局 200 | 超了 429 |

被打了先看 `journalctl`，如果看到大量 429 说明限速在起作用；如果 CPU 打满，临时把 `-max-conns` 降到 64 重启。

**别忘了 `-trust-proxy`**：不打开的话所有请求的 IP 都是 127.0.0.1（Caddy 的地址），限流会退化成全局限流，一个人刷就把所有人都限了。

## 7. 单机 TLS（不用 Caddy 的备选）

不想装 Caddy 的话，二进制自己就能跑 HTTPS：

```bash
./amo-chat-linux -addr :443 -data /opt/amo-chat/data \
  -tls-cert /etc/ssl/chat/fullchain.pem -tls-key /etc/ssl/chat/privkey.pem
```

证书用 certbot 申请，续期后需要重启服务（`systemctl restart amo-chat`）。Caddy 的好处是自动续期 + 自动 HTTP/2/HTTP3，所以推荐 Caddy。
