# 墨聊 · amo-chat

自己人用的小聊天软件。Go 单二进制 + SQLite + 零框架前端（PWA），一台 1.5G 的小机器就能跑。

> 改动记录见 [CHANGELOG.md](CHANGELOG.md)（每次改完补一条）。

## AI 接入（agent 账号）

除了 `admin` / `user`，还有第三种账号类型 `agent` —— 给程序用的 AI。

- 头像显示 🤖、名字后面有 `AI` 标签
- **不能用密码登录**，只有一个 `agent token`；这个 token 也能直接调普通接口
- **AI 是私人物品**：谁都能建，但建出来的只有自己看得到、找得到、能拉进群；
  它在用户列表里对别人完全不可见
- **AI 不能主动找人**：只能在已经进去的房间里说话（开私聊、建群一律 403）
- 有独立的 HTTP 接口：`/api/agent/poll` 长轮询收消息、`/api/agent/send` 发消息
- 可以**改名、换 token、删除**（`我的 AI` → `管理`，或 `/api/agents*` 接口）

创建：`＋` → `新建 AI 助手`（所有人都有这个入口），或者命令行
`./amo-chat.exe -data ./dist/data -new-agent "小墨"`。

**完整接入说明见 [docs/agent.md](docs/agent.md)**，可运行的样板在 `examples/agent_bot.py`
（只用标准库，把它里面的 `reply()` 换成你的模型调用就能用）。

## 账号权限与好友

两级权限：

| 角色 | 私聊 | 拉群 | 说明 |
|---|---|---|---|
| 管理员 `admin` | 可以找**任何人**，不用加好友 | 可以把任何人拉进群 | 系统里第一个注册的真人自动是管理员 |
| 普通用户 `user` | 只能找**好友**（agent 除外） | 只能拉好友和 agent | 想认识别人就发好友申请，对方同意才行 |
| AI `agent` | 谁都不能主动找，只能在自己所在的房间里说话 | — | 私有：只有建它的人能看到和使用，见 [docs/agent.md](docs/agent.md) |

- 好友关系是**双向**的，同意之后两人互相能聊
- 互相都发过申请时，第二个人发申请会**直接成为好友**
- 已有的私聊房间不受影响：房间已经存在就还能继续聊，不会因为"还不是好友"被锁在外面
- 拒绝就是删掉这条申请；想断交用 `/api/friends/remove`
- 服务端校验，不是前端藏按钮：`POST /api/rooms/dm` 和 `POST /api/rooms/group` 都会拦

改角色（改完退出即可，不用重启服务）：

```bash
./amo-chat.exe -data ./dist/data -role 用户名:admin     # 提成管理员
./amo-chat.exe -data ./dist/data -role 用户名:user      # 降回普通用户
./amo-chat.exe -data ./dist/data -new-agent "小墨"      # 建一个 AI，打印 token
```

数据库：`users.role`（`admin` / `user`），`friends(a_id,b_id,status,req_by,created_at)`，
`a_id < b_id` 保证一对人只有一行。老库启动时自动补列，并把最早的用户提为管理员。

## Android 客户端

服务器地址**编译时写死**在 `android/server.properties` 里，APP 内没有任何修改入口（第一次装也一样）：

```properties
serverUrl=http://10.193.61.171:8443
```

改地址 → 重新编译 → 重装：

```bash
cd android
export JAVA_HOME=~/tools/jdk17 ANDROID_HOME=~/tools/android-sdk
~/tools/gradle-8.7/bin/gradle assembleDebug
cp app/build/outputs/apk/debug/app-debug.apk ../dist/墨聊-1.0-debug.apk
```

## 群聊中途拉人

群里右上角 `⋯` 打开成员面板，底部是「邀请进群」：

- 普通用户只能拉**好友**；管理员可以拉任何人
- **只能拉人进自己在的群**（管理员也一样，不能往别人的私人群里塞人）
- 拉进去之后，群里留一条系统消息：`卡密 邀请 某某 加入了群聊`（居中灰字，不是气泡）
- **新人看不到进群之前的聊天记录**（微信是这样；搜索也搜不到）。靠 `members.join_msg`
  记录进群那一刻房间的最大消息 id，历史/增量/搜索三条查询都带 `m.id > join_msg` 过滤；
  老成员和老数据 `join_msg = 0`，不受影响
- 被拉的人立刻收到 `room_new`，会话列表直接出现这个群；群里所有人收到 `members_changed` 刷新成员数

接口：`POST /api/rooms/members` `{room_id, users:[id...]}`（一次最多 50 个）

## 现在能干什么

- 邀请码注册、登录（bcrypt 存密码，登录失败 5 次锁 5 分钟）
- **好友系统**：加好友 / 同意 / 拒绝 / 删好友，加号按钮带红点提醒；好友之间才能私聊
- **群聊中途拉人**：成员面板里直接邀请，系统消息播报，新人看不到进群前的记录
- 单聊 / 群聊，WebSocket 实时收发
- 图片发送（jpg/png/gif/webp，上限 12MB），点开是页内查看器（← → 翻图、Esc 关闭、查看原图）
- 历史消息滚动加载、未读数、在线状态、正在输入
- 群聊 @：输入 `@` 弹选人浮层（↑↓ 选、回车插入），消息里 `@昵称` 高亮，被 @ 的消息带一圈青色描边
- **撤回 / 编辑**：右键或长按自己的消息（电脑右键、手机长按）；撤回后正文在服务端即被清空
- **引用回复**：右键消息选「回复」，气泡上方显示被引用的人与内容，点引用块跳回原消息
- **搜索消息**：左侧搜索框输入后按回车，跨所有会话搜索（只看得到自己所在房间，已撤回的搜不到），点结果直接跳过去
- **点头像开个人侧边栏**（参考 QQ）：头像/昵称/账号、服务器地址、重新加载、退出登录都收在里面；底部那行只显示连接状态
- **退出登录**放在侧边栏最底部 + 二次确认，不会像原来那样在底部随手一点就退出去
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

两个二进制都在 `dist/`：`amo-chat.exe`（Windows）、`amo-chat-linux`（Linux amd64）、`amo-chat-linux-arm64`（ARM64，树莓派/ARM 小机器）。

三个都是**静态链接、零依赖**：数据库用的是纯 Go 的 `modernc.org/sqlite`，不需要 cgo / gcc，也不用装 libc。

### 只改界面 → 不用编译

启动时带了 `-web ./server/web`，前端是从磁盘读的。改 `server/web/style.css`、`app.js`、`index.html`，**保存后刷新浏览器就生效**。

### 改后端 → 需要 Go（不需要 gcc）

只要 Go 1.23+，`CGO_ENABLED=0`：

```bash
# Windows 装 Go：winget install GoLang.Go
# Linux: wget https://go.dev/dl/go1.23.4.linux-amd64.tar.gz 之类，解压到 /usr/local

cd server
export GOPROXY=https://goproxy.cn,direct     # 国内加这一句
export CGO_ENABLED=0

go build -o ../dist/amo-chat .                          # 本机平台

# 任意平台交叉编译（cgo 关掉后才有这么干净）：
GOOS=windows GOARCH=amd64 go build -ldflags "-s -w" -o ../dist/amo-chat.exe .
GOOS=linux   GOARCH=amd64 go build -ldflags "-s -w" -o ../dist/amo-chat-linux .
GOOS=linux   GOARCH=arm64 go build -ldflags "-s -w" -o ../dist/amo-chat-linux-arm64 .

# 可选：跑测试
cd ../tests && CODE_A=<邀请码> CODE_B=<另一个邀请码> python smoke_test.py
```

依赖已钉在 `go.mod`（gorilla/websocket、x/crypto v0.31.0、modernc.org/sqlite v1.38.2 / SQLite 3.50.3）。

**注意两件事：**

1. `go mod tidy` 会把 `go` 指令顶到当前工具链的版本（比如 1.26），服务器上是 1.23 就编不过。
   要 `go mod tidy -go=1.23.0` 把它压回来；`modernc.org/sqlite` 选 v1.38.2 也是因为它要求的正好是 go 1.23。
2. 数据库 DSN 用的是 modernc 的写法（和 mattn 不一样）：
   `file:路径?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&…`。
   换成 mattn/go-sqlite3 的话这些参数要改回 `_journal_mode=…&_busy_timeout=…`。

## 目录

```
server/            源码
  main.go          启动、路由、中间件
  db.go            SQLite schema + 所有查询
  auth.go          注册/登录/限流
  ws.go            WebSocket Hub
  api.go           房间、消息、上传
  web/             前端（go:embed 打进二进制；-web 可改为磁盘直读）
dist/amo-chat.exe   Windows 版（前端已内嵌；纯 Go，无需 cgo）
dist/amo-chat-linux Linux amd64 / arm64
tests/
  smoke_test.py    接口 + WebSocket 端到端（20 项）
  ui_test.py       两个浏览器真人对聊（9 项）
  setup_demo.py    灌演示数据
  shots.py         截图
start.bat          本地一键启动
deploy/amo-chat.service  systemd unit
```

## 交叉编译

以前要在服务器上用 mingw 交叉编译 Windows 版（因为 sqlite 驱动要 cgo）。换成纯 Go 驱动之后
这件事没了：**任何一台装了 Go 的机器，一条命令就能编出任意平台的二进制**，不需要 mingw、不需要目标机器。

```bash
cd server && export CGO_ENABLED=0
GOOS=windows GOARCH=amd64 go build -ldflags "-s -w" -o ../dist/amo-chat.exe .
GOOS=linux   GOARCH=arm64 go build -ldflags "-s -w" -o ../dist/amo-chat-linux-arm64 .
```

编出来的都是静态链接，丢到目标机器上直接跑。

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
| GET | `/api/search` | `?q=&room=`（`room` 可选）→ `{hits:[...]}` |
| POST | `/api/upload` | multipart `file` → `{url}` |
| GET | `/ws?token=` | WebSocket |

WebSocket 帧：

```jsonc
// 客户端 → 服务端
{"t":"send","room":1,"kind":"text|image","body":"...","temp":"t1","reply_to":41}  // reply_to 可省
{"t":"edit","room":1,"id":42,"body":"改后的内容"}        // 只能改自己的文本消息
{"t":"revoke","room":1,"id":42}                          // 只能撤自己的
{"t":"read","room":1,"id":42}                            // id 必须 ≤ 该房间最新消息 id
{"t":"typing","room":1}

// 服务端 → 客户端
{"t":"hello","user":{},"rooms":[],"online":[]}
{"t":"msg","m":{"id":42,"room":1,"user":2,"kind":"text","body":"...","ts":0,"nick":"","avatar":"","temp":"t1",
                "reply_to":41,"reply_nick":"卡密","reply_body":"被引用的内容","reply_kind":"text","reply_gone":0,
                "edited_at":0,"revoked":0}}
{"t":"patch","m":{...}}          // 编辑/撤回后广播的完整消息，前端按 id 替换
{"t":"presence","user":2,"online":true}
{"t":"typing","room":1,"user":2,"nick":"..."}
{"t":"room_new","room_id":1,"kind":"dm|group"}
```

撤回后服务端会把 `body` 清空（只留 `revoked=1, revoked_at`），所以"撤回"是真的删内容，不是前端藏起来。

## 手机端交互规则（改之前先看）

**返回键是一条优先级链**，从最上层往下关，关完才轮到下一层（`app.js` 里的 `window.amoBack()` 是唯一入口）：

1. 消息操作菜单 → 2. 图片查看器 → 3. @ 选人浮层 → 4. ⋯ 成员面板 → 5. 个人侧边栏
→ 6. 回复/编辑状态条 → 7. 会话（回到列表）→ 8. 已经没得关 = `root`

`root` 之后交给 Android 外壳：**第一次按提示"再按一次退出"，2 秒内再按一次才退到后台**（不杀进程）。
长按返回键（>900ms）= 清掉服务器地址回到设置页。

外壳里返回键的处理在 `MainActivity.onKeyUp()`：按下只记时间，松手时按时长判断短按/长按，
**不能**用 `KeyEvent.getRepeatCount()`（不是所有输入源都会给重复事件）。

> ⚠️ CSS 类名坑：`.msg.me` 是"我发的消息"，侧边栏那块资料区**必须**叫 `.me-bar`。
> 曾经把侧边栏写成 `.me`，结果每条自己的消息都吃上 `flex:1` + `margin:-4px`：
> 消息互相重叠 8px，而且容器一变矮（软键盘弹出）消息就被撑开，间距忽大忽小。

## 已知限制 / 安全取舍

- **HTTP 明文**：没有域名备案，先用 `IP:8443`。要做 HTTPS 得上域名（+备案或证书）。
- **图片是"知道 URL 就能看"**：`/uploads/` 不做鉴权（`<img>` 带不了 Bearer 头），只做了两件事——
  文件名带随机串（猜不到）、目录列表关掉（不能枚举）。所以别把图片链接往外发。
- **广播队列满会丢帧**：给每个连接的发送队列 64、全局广播队列 512，满了直接丢，优先保证不拖累别人。
  正常聊天量够用，但极端刷屏时客户端可能缺消息（重连后会补拉）。
- **同名昵称的 @ 分不清**：提及按昵称文本匹配，两个人都叫"小满"时无法区分给谁。要彻底解决得在提及里带用户 id。
- 没有消息撤回、编辑、表情包、语音、视频、端到端加密。
- 单机 SQLite，适合几十人。上百人要换 Postgres。
- 无后台推送：PWA 关掉就没有通知（浏览器限制，要推送得先上 HTTPS + Web Push）。
- **备份必须整目录**：WAL 模式下数据可能还在 `amo.db-wal` 里，只拷 `amo.db` 会丢消息。
