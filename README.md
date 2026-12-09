# 墨聊 · amo-chat

自己人用的小聊天软件。Go 单二进制 + SQLite + 零框架前端（PWA），一台 1.5G 的小机器就能跑。

## 现在能干什么

- 邀请码注册、登录（bcrypt 存密码，登录失败 5 次锁 5 分钟）
- 单聊 / 群聊，WebSocket 实时收发
- 图片发送（jpg/png/gif/webp，上限 12MB），点开是页内查看器（← → 翻图、Esc 关闭、查看原图）
- 历史消息滚动加载、未读数、在线状态、正在输入
- 群聊 @：输入 `@` 弹选人浮层（↑↓ 选、回车插入），消息里 `@昵称` 高亮，被 @ 的消息带一圈青色描边
- 往上翻时来新消息：右下「N 条新消息」悬浮按钮，点了回到最新
- 桌面端消息内容列限宽 920px 居中（不再是横跨整个屏幕）
- 手机「添加到主屏幕」当 App 用（PWA）

## 本地怎么跑（现在默认这样）

双击 `D:\amo-chat\start.bat`，浏览器会自动打开 `http://127.0.0.1:8443`。
关掉那个黑窗口就是停服务。

- 本机端口：8443（绑 0.0.0.0，同 WiFi 的手机可以用 `http://192.168.31.238:8443`）
- 数据：`D:\amo-chat\data\local\`
- 前端（开发模式）：`-web D:\amo-chat\server\web` 直接从磁盘读，改完刷新浏览器就生效，不用重新编译

生成邀请码：

```bash
cd /d/amo-chat/dist
./amo-chat.exe -gen-invite amo-xxxxxx -data D:/amo-chat/data/local
```

## 拿到压缩包之后（换台机器 / 笔记本上改）

解压后直接能跑，**不需要装任何东西**。包里已经附了空库 `data/local/amo.db`，内置三个邀请码：`amo-kami`、`amo-friend`、`amo-guest`（一次性，注册即作废）。

| 系统 | 怎么启动 |
|---|---|
| Windows | 双击 `start.bat` |
| Linux / macOS | `chmod +x start.sh && ./start.sh`（端口可用 `PORT=9000 ./start.sh` 改） |

两个二进制都在 `dist/`：`amo-chat.exe`（Windows）、`amo-chat-linux`（Linux amd64）。

### 只改界面 → 不用编译

启动时带了 `-web ./server/web`，前端是从磁盘读的。改 `server/web/style.css`、`app.js`、`index.html`，**保存后刷新浏览器就生效**。

### 改后端 → 需要 Go

要 Go 1.22+ 和 gcc（sqlite3 驱动要 cgo）：

```bash
# Windows 装 Go：winget install GoLang.Go
# Linux: wget https://go.dev/dl/go1.23.4.linux-amd64.tar.gz 之类，解压到 /usr/local

cd server
export GOPROXY=https://goproxy.cn,direct     # 国内加这一句
go build -o ../dist/amo-chat .               # Linux
# Windows: CGO_CFLAGS="-D_WIN32_WINNT=0x0A00" go build -o ..\dist\amo-chat.exe .

# 可选：跑测试
cd ../tests && CODE_A=<邀请码> CODE_B=<另一个邀请码> python smoke_test.py
```

**Windows 上编译有两个坑（实测）：**

1. `CGO_CFLAGS="-D_WIN32_WINNT=0x0A00"` **不能省**，否则编译 sqlite3 报 `GetTickCount64 undeclared`。
2. 如果 gcc 是 MinGW-w64 8.1 / binutils 2.30 这种老版本，Go 1.23+ 用 cgo 外链接出来的 exe 会**加载不了**
   （`cannot execute binary file` / 不是有效应用程序）。换新一点的 MinGW-w64（GCC 13+、binutils 2.4x）
   或改用纯 Go 的 sqlite 驱动（`modernc.org/sqlite`，这时 `CGO_ENABLED=0`，任意平台一条命令交叉编译）。
   本地开发不受影响：`start.bat` 走 `-web` 直读源码前端，不需要重新编译。

依赖版本已钉在 `go.mod`（gorilla/websocket、mattn/go-sqlite3、x/crypto v0.31.0）。
注意 `go mod tidy` 会把 `go` 指令顶到当前工具链版本（例如 1.26），服务器上是 1.23 就会编不过，
需要 `go mod tidy -go=1.23` 把版本压回去。

## 目录

```
server/            源码
  main.go          启动、路由、中间件
  db.go            SQLite schema + 所有查询
  auth.go          注册/登录/限流
  ws.go            WebSocket Hub
  api.go           房间、消息、上传
  web/             前端（go:embed 打进二进制；-web 可改为磁盘直读）
dist/amo-chat.exe  交叉编译出的 Windows 版（在服务器上编的）
tests/
  smoke_test.py    接口 + WebSocket 端到端（20 项）
  ui_test.py       两个浏览器真人对聊（9 项）
  setup_demo.py    灌演示数据
  shots.py         截图
start.bat          本地一键启动
deploy/amo-chat.service  systemd unit
```

## 交叉编译（本机没装 Go）

```bash
# 在服务器上编出 Windows exe
ssh amo-node "export PATH=\$PATH:/usr/local/go/bin; cd /opt/amo-chat/server && \
  CGO_ENABLED=1 GOOS=windows GOARCH=amd64 CC=x86_64-w64-mingw32-gcc \
  CGO_CFLAGS='-D_WIN32_WINNT=0x0A00' go build -o /tmp/amo-chat.exe ."
scp amo-node:/tmp/amo-chat.exe /d/amo-chat/dist/
```

`-D_WIN32_WINNT=0x0A00` 不能省，否则 sqlite3 编译报 `GetTickCount64 undeclared`。

## 服务器上的布局

| 路径 | 内容 |
|---|---|
| `/opt/amo-chat/amo-chat` | 二进制（15MB，前端已内嵌） |
| `/opt/amo-chat/data/amo.db` | SQLite 数据库（WAL） |
| `/opt/amo-chat/data/uploads/YYYYMM/` | 图片 |
| `/opt/amo-chat/server/` | 源码（在服务器上编译用） |
| `/var/log/amo-chat.log` | 日志 |
| `/etc/systemd/system/amo-chat.service` | 服务单元 |

## 常用运维

```bash
systemctl status amo-chat        # 看状态
systemctl restart amo-chat       # 重启
tail -f /var/log/amo-chat.log    # 日志

# 生成邀请码
cd /opt/amo-chat && ./amo-chat -gen-invite amo-xxxxxx -data ./data

# 备份（数据库 + 图片）
tar czf /root/amo-backup-$(date +%F).tgz -C /opt/amo-chat data
```

## 本机开发 → 部署

```bash
# 1. 同步源码
scp -r server amo-node:/opt/amo-chat/
# 2. 服务器编译 + 重启
ssh amo-node 'export PATH=$PATH:/usr/local/go/bin; cd /opt/amo-chat/server && go build -o /opt/amo-chat/amo-chat . && systemctl restart amo-chat'
# 3. 冒烟测试
scp tests/smoke_test.py amo-node:/opt/amo-chat/ && ssh amo-node 'cd /opt/amo-chat && python3 smoke_test.py'
```

## HTTP API

| 方法 | 路径 | 说明 |
|---|---|---|
| POST | `/api/register` | `{code, username, password, nickname}` |
| POST | `/api/login` | `{username, password}` → `{token, user}` |
| POST | `/api/logout` | 需要 token |
| GET | `/api/me` | 返回自己 + 房间列表 + 用户列表 |
| GET | `/api/rooms` | 房间列表（含未读数） |
| POST | `/api/rooms/dm` | `{user_id}` → 私聊房间 |
| POST | `/api/rooms/group` | `{name, members[]}` |
| GET | `/api/messages` | `?room=&before=&after=&limit=` |
| POST | `/api/upload` | multipart `file` → `{url}` |
| GET | `/ws?token=` | WebSocket |

WebSocket 帧：

```jsonc
// 客户端 → 服务端
{"t":"send","room":1,"kind":"text|image","body":"...","temp":"t1"}
{"t":"read","room":1,"id":42}
{"t":"typing","room":1}

// 服务端 → 客户端
{"t":"hello","user":{},"rooms":[],"online":[]}
{"t":"msg","m":{"id":42,"room":1,"user":2,"kind":"text","body":"...","ts":0,"nick":"","avatar":"","temp":"t1"}}
{"t":"presence","user":2,"online":true}
{"t":"typing","room":1,"user":2,"nick":"..."}
{"t":"room_new","room_id":1,"kind":"dm|group"}
```

## 已知限制

- **HTTP 明文**：没有域名备案，先用 `IP:8443`。要做 HTTPS 得上域名（+备案或证书）。
- 没有消息撤回、编辑、@、表情包、语音、视频、端到端加密。
- 单机 SQLite，适合几十人。上百人要换 Postgres。
- 无后台推送：PWA 关掉就没有通知（浏览器限制，不是 bug）。
