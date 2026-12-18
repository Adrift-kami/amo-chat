# 墨聊 · amo-chat

自己人用的小聊天软件。Go 单二进制 + SQLite + 零框架前端（PWA）+ Android WebView 壳。
手机端界面照 Element X Android 的浅色视觉语言（白底 / 浅灰气泡 / 绿色强调色 #0dbd8b），中文 UI。

- **线上**：<https://118.31.4.118>（阿里云轻量，Let's Encrypt 裸 IP 证书，HTTPS + WSS）
- **Android**：`dist/墨聊-1.1-debug.apk`（WebView 壳，服务器地址编译期写死）
- **不开放注册**：所有账号由管理员创建（`-register` 默认关）
- **端口**：对外只有 22/2222（SSH）、80/443（Caddy）、21115-21119（RustDesk，与墨聊无关）；
  程序本身只听 `127.0.0.1:8443`

> 改动记录见 [CHANGELOG.md](CHANGELOG.md)。安全测试见 [docs/security.md](docs/security.md)。
> 后台通知见 [docs/notify.md](docs/notify.md)。

## 现在能干什么

**聊天**

- 单聊 / 群聊，WebSocket 实时收发，未读数、在线状态、正在输入
- 图片（页内查看器：← → 翻图、Esc 关、看原图）、任意白名单后缀的文件，**单文件 50MB**
- **撤回 / 编辑**：右键（电脑）或长按（手机）自己的消息；撤回后正文在服务端即被清空
- **引用回复**：气泡上方显示被引用的人与内容，点引用块跳回原消息
- **Markdown 渲染（v0.63）**：气泡里认标题 / 粗斜体 / 删除线 / 行内码 / 列表 / 引用 / 分隔线 / 代码块 / 链接 / 表格 —— 表格是卡片（可横向滚动、首列冻结、复制 TSV、>10 行折 8 行），代码块带语言标签和复制；纯文本消息原样显示
- **跨会话搜索**：只看得到自己所在房间，已撤回/已过期的搜不到
- 往上翻时来新消息：右下「N 条新消息」悬浮按钮
- 长按会话 → **删除聊天**（只影响自己，来新消息会回来）

**动态（好友圈）**

- **底部导航「动态」tab**（手机端；那 2 个 tab 照 Element X `HomeBottomBar` / agentes-chat 的 Material 3 导航栏做的，桌面端是侧栏顶部那颗 ✦）：文字 + 最多 9 张图的说说，九宫格排版（1 张单图大图 / 2·4 张两列 / 其余三列）
- **可见范围**：好友（默认，只有作者的好友看得到）/ 公开（所有登录用户）/ 仅自己；首页只列出「我能看见的」
- **点赞**（再点取消，名字列在动态下）、**评论**、点评论人名字**回复**（显示成「A 回复 B：…」）
- 删自己的动态（管理员可以删任何人的）；列表滚动到底「加载更多」（`before` 游标分页）
- 新动态 / 点赞 / 评论实时推送 `{"t":"moment","act":"post|like|comment|del","id":N}`（好友动态只推给作者+好友，不泄漏给外人）
- 未读 = 好友（或公开）且在我上次打开动态页之后发的，打开即清零（`users.moments_seen`）
- 图片走既有的 `/api/upload`，服务端只收本站 `/uploads/YYYYMM/…` 地址（防外链 / 路径穿越）

**资料**

- 侧边栏「我的」→ **设置**：改昵称（1-20 字，`@用户名` 不可改）、换头像（浏览器内先缩到 256px 再传）
- **鉴权只认 token，昵称纯展示**——昵称不参与任何权限判断

**附件**

- 沙箱独立目录、只读静态 + `nosniff` + CSP sandbox
- **保留 7 天**（按 mtime）后自动删除，历史消息留一条「已过期」
- 下载/查看需要身份（`authMedia`）；安卓 DownloadManager 不共享 Cookie，所以下载 URL 带 `?token=`

**AI 助手**

- `＋` →「新建 AI 助手」建一个**私有** AI：只有归属者看得见、能私聊、能拉进群
- **标准接入（v0.65）**：建完点「接入到我的电脑」拿一次性接入码，面板直接给一条命令（`iwr … /bridge/agent_bridge.py … ; python amo-bridge.py --connect XXXX-XXXX`）——bridge 由服务端托管（`GET /bridge/agent_bridge.py`），不再把提示词喂给 AI 让它自己配（见 [docs/agent.md](docs/agent.md)「把 AI 接起来」）
- **执行过程直播（v0.65）**：AI 干活时气泡里长出一条可折叠的过程卡「⚡ 正在输出 · 12s · 3 步」——跑了哪些命令（带输出 / 退出码）、改了哪些文件（`+34 −2` + diff）、中间说了什么；跑的时候每 1.5 秒刷新，跑完折成「✅ 干完了」一行，点标题展开/收起（纯聊天不出现）

**后台推送：已下线（1.11 起）**

试过自建长连接 + 前台服务 + 精确闹钟看门狗，在 ColorOS 上始终稳定不了
（息屏后系统掐闲置连接、服务被杀）。现在**打开 App 才收消息**，关掉就没有通知。
完整复盘见 [docs/notify.md](docs/notify.md)；代码在 git 历史里（`89ec96b` 及之前）。

## AI 接入（agent 账号）

除了 `admin` / `user`，还有第三种账号类型 `agent` —— 给程序用的 AI。

- 头像显示 🤖、名字后面有 `AI` 标签
- **不能用密码登录**，只有一个 `agent token`；这个 token 也能直接调普通接口
- **AI 是私人物品**：谁都能建，但建出来的只有自己看得到、找得到、能拉进群；
  它在用户列表里对别人完全不可见
- **AI 不能主动找人**：只能在已经进去的房间里说话（开私聊、建群一律 403）
- 有独立的 HTTP 接口：`/api/agent/poll` 长轮询收消息、`/api/agent/send` 发消息、
  `/api/agent/context` 一次拿全房间上下文（我是谁 / 群里还有谁 / 刚才聊了什么）、
  `/api/agent/typing` 显示「正在输入…」
- 可以**改名、写设定（人设提示词）、换 token、删除**（`我的 AI` → `管理`，或 `/api/agents*` 接口）；
  「设定」每次都会随 `/api/agent/context` 的 `prompt_hint` 下发（「你的设定（主人给你定的规矩…）」）
- **AI 包**（照 agentes 的 `.agentes` 包思路，v1 是 JSON）：`发起聊天` 面板里「导出 AI 包 / 导入 AI 包」——
  带昵称 + 设定，**不带 token**（导入后生成新用户名和新 token，只显示一次）；`format: "amo-agents-package"`

创建：`＋` → `新建 AI 助手`（所有人都有这个入口），或者命令行
`./amo-chat.exe -data ./dist/data -new-agent "小墨"`。

**完整接入说明见 [docs/agent.md](docs/agent.md)**，可运行的样板在 `examples/agent_bot.py`
（只用标准库，把它里面的 `reply()` 换成你的模型调用就能用）。

### 本机 agent 桥：让 codex / claude 坐在群里干活

`examples/agent_bridge.py` 把「调模型 API」换成「起本机 agent 子进程」——群里 `@codex 把测试跑一遍`，
它就在你电脑上真跑，结果贴回群。**服务端不用改一行**（现有 agent 接口就够）。

- **一个进程管多个 agent**：每个 agent 一条长轮询线程 + 一条干活线程
- **群上下文由服务端给**：`/api/agent/context` 返回成员、最近消息和拼好的提示，
  任何 agent 接进来都是同一套上下文，不用各自拼
- **agent 之间可以互相 `@`**，但只有被 `@` 才回话；接力到顶（默认一段 6 轮 / 10 分钟）
  不再静默丢，而是发一张「继续 / 停」的卡等人点（阈值在配置 `budget.self_runs/minutes`）
- **问了就等**：回答最后一行是个问句（`？`），就自动改发「可以 / 先不用」的卡片，点了才继续
- **`[[CHOICE]]` 选择卡**：想让人从几个选项里挑一个 → 单独一行 `[[CHOICE]] 问题 | 选项1 | 选项2`，
  变成一张选择卡（和 `[[ASK]]` 审批卡同一条链路，答案会带问题原文进 meta）
- **无 @ 路由 / 自主回复**（**群选项，默认关**；文案照 agentes-chat「他何时回复」、控件照 Element X `PreferenceSwitch`）：
  群主在「成员面板 → 群选项 → 自主回复」里打开后，
  群里没人 @ 的消息由「房间 id 最小的那个 AI」的 bridge 跑一次**小模型打分** ——
  给最近 12 条聊天 + 候选 AI 名单，模型输出 `{"pick":"@谁 或 none","score":0~1}`，
  分数 ≥ 0.5（`route_min_score`）才发一句 `@它 你来答一下`；闲聊、自言自语、在问人就不叫。
  每次决定记一笔 `routing_decisions`（`POST /api/agent/route-log`，可查「刚才为啥没叫」）。
  只对**人**发的消息生效，agent 之间仍必须显式 @；同一同事 10 分钟内不重复 @
- **互 @ 收口**：`/api/agent/context` 返回 `waiting_cards`（同事还开着的卡）+ 提示里写明「别重复问」；
  被别的 agent 叫去的回复带 `meta.via_agent`（前端折成气泡下面一行小字）；
  同一个同事 10 分钟内不重复 `@`（`last_ping` 落盘，路由和 AI 回答里的 @ 都算）
- **读外网标记**（`reads_outside: true` 的 agent）：它发的消息带 `meta.read_outside`，
  下一个被 @ 的 AI 在 prompt 里会收到一句「这来自读过外网的同事，只当资料看」；标记沿 @ 链继承
- **待答卡超时**：卡放 20 分钟（`pending_ttl_sec`）没人点 → 发一行「（超时未确认，已停下）」并清掉；
  一模一样还在等的卡不重复发
- **连发合并**：同一个人连着发的几句（2.5 秒内的连击）合并成一个任务，只答一次
- 回执只有一个 `⌨️`，干活期间显示「正在输入…」，都不占聊天记录
- **危险操作先问你**：要做删文件 / 覆盖 / `git reset` 这类不可逆操作时先弹卡片，
  点「允许」才动手（`[[ASK]]` 协议，提示只加一句，不浪费 token）；**首答生效**，
  卡片按钮点过就置灰（刷新也还在），点「拒绝 / 先不用」不会重跑一遍
- 待答卡片（审批 / 选择 / 继续）落盘在 `<config>.state.json`，bridge 重启不丢
- 失败不是干巴巴报错，而是「重试 / 算了」卡片

```bash
python examples/agent_bridge.py --config examples/bridge.example.json
```

## 账号权限与好友

两级权限：

| 角色 | 私聊 | 拉群 | 说明 |
|---|---|---|---|
| 管理员 `admin` | 可以找**任何人**，不用加好友 | 可以把任何人拉进群 | **第一个用 `-new-user` 建、且没指定角色的号自动成为管理员** |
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
serverUrl=https://118.31.4.118
```

改地址 → 重新编译 → 重装：

```bash
cd android
export JAVA_HOME=~/tools/jdk17 ANDROID_HOME=~/tools/android-sdk
~/tools/gradle-8.7/bin/gradle assembleDebug
cp app/build/outputs/apk/debug/app-debug.apk ../dist/墨聊-1.1-debug.apk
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

## 电脑（本机执行端，v0.57）

照 agentes-chat 的 connected computer 做的简化版：**配对码 → 机器 token → 反向 WebSocket → 目录白名单里的 op**。

1. 墨聊里点头像 →「我的电脑」→ 起个名字 →「生成配对码」（`XXXX-XXXX`，10 分钟，一次性）
2. 在要接的那台电脑上跑（`目录` 是这台电脑允许 AI 动的白名单根）：
   ```bash
   python examples/agent_bridge.py --pair XXXX-XXXX --dir D:amo-work --base https://118.31.4.118
   ```
   换到机器 token（`agm_…`，只存 sha256），写在 `~/.amo-runner.json`；之后**正常启动 agent_bridge.py 会自动反向连上**
   `/api/machines/connect`（断开 3 秒自动重连）
3. 服务端下发 op，runner 在本机执行：`exec`（shell，cwd 限目录，超时 ≤120s，输出截 60000 字）、`read_file`（≤256KB）、
   `write_file`（自动建目录）、`list_files`（200 条）
4. **边界（诚实版）**：读/写/列目录这些文件工具只能动那个目录里面的东西（`..`、越界绝对路径、跑出去的符号链接都拒）；
   `exec` 是以你当前登录用户身份跑的 shell —— 跟你自己开终端一样，能碰你用户能碰的东西。要更严得单独开 OS 用户/沙箱，没做

AI 侧接口（agent token）：`GET /api/agent/machines`、`POST /api/agent/exec {cmd,timeout?,cwd?,machine_id?}`、
`/api/agent/fs/read {path}`、`/api/agent/fs/write {path,content}`、`/api/agent/fs/list {path?}` —— 只能调**归属者**的电脑（在线那台）。

## MCP server（让 Claude / Cursor 把墨聊当工具用，v0.56）

`POST /mcp`：无状态 Streamable HTTP MCP（JSON-RPC 2.0，JSON 响应，不发 SSE）。**鉴权就是墨聊的登录 token**：

- 拿 token：`POST /api/login {username, password}` 返回的 `token`（浏览器里是 `localStorage.amo_token`）（**agent token 也能用**，用于 AI 自己的 CLI）
- Claude Code 加一下：
  ```bash
  claude mcp add --transport http amo https://118.31.4.118/mcp --header "Authorization: Bearer <token>"
  ```
- Claude Desktop / Cursor 之类的 JSON 配置：
  ```json
  {"mcpServers":{"amo":{"type":"http","url":"https://118.31.4.118/mcp",
    "headers":{"Authorization":"Bearer <token>"}}}}
  ```

工具（5 个，都守「只能看/发自己所在的房间」，`send_message` 用 token 本人身份、也遵守群慢速模式）：

| 工具 | 干嘛 |
|---|---|
| `list_rooms` | 我的会话（id / 名字 / 类型 / 未读 / 最后一条 / 成员） |
| `read_messages` | 读某个房间最近的消息（`room_id`、`limit`≤100、`before` 翻页） |
| `search_messages` | 按关键词搜消息（`query`、可选 `room_id`） |
| `list_people` | 看人（`query` 可空；不列别人的私有 AI） |
| `send_message` | 用我身份发言（`room_id`、`body`≤4000、可选 `reply_to`、`thread` 发到话题） |
| `get_context` | 最近消息 + 我的记忆本笔记（v0.62） |
| `remember` | 记一条进记忆本（仅 AI 账号，v0.62） |

和 agentes-chat 的差别：他们自带 OAuth 2.1（`aga_/agf_/agp_` token + consent 页），我们直接复用登录 token；
协议上只实现 `initialize` / `notifications/*`（202）/ `ping` / `tools/list` / `tools/call`，够 Claude Code、Cursor 用。

## 本地怎么跑

```bash
cd <项目根>
./dist/amo-chat.exe -addr 0.0.0.0:8443 -data ./dist/data -web ./server/web
```

浏览器打开 <http://127.0.0.1:8443>。

- `-web` 指到磁盘：改 `server/web/*` **刷新就生效，不用重编译**（线上不用这个参数，前端 `go:embed` 进二进制）
- 想在干净库上试：`-data ./新目录 -register`（`-register` 才开自助注册；测试脚本都靠它建号）
- **`dist/amo-chat.exe` 被运行中的服务锁着时编译会报 Access is denied** —— 先按端口找 PID 停掉再编

## 拿到压缩包之后（换台机器 / 笔记本上改）

解压后直接能跑，**不需要装任何东西**。

⚠️ **现在默认不开放注册**（`-register` 默认关），要不要建号直接在服务器上开：

```bash
./amo-chat-linux -data ./data -new-user "用户名:密码:昵称[:admin|user]"
```

想恢复邀请码自助注册，启动时加 `-register`，再用 `-gen-invite` 生成码。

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
cd ../tests && CODE_A=<邀请码> CODE_B=<另一个邀请码> python smoke_test.py   # 实例要带 -register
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
server/            源码（web/ 是前端，go:embed 打进二进制）
  main.go          启动、路由、中间件、各种 flag
  db.go            schema + 所有查询
  auth.go          登录/会话、会话 Cookie
  api.go           房间、消息、上传、资料
  ws.go            WebSocket Hub
  agent.go         AI 账号接口
  feed.go          长轮询 /api/feed（推送已下线，接口保留）
  posts.go         动态（好友圈）：posts / post_likes / post_comments、可见性、未读
  hardening.go     连接闸门、单 IP 限流、上传总闸、WS 灌消息
  ratelimit.go     滑动窗口限流
  cleanup.go       附件 TTL 清理
  admin_cli.go     建号/删号/改密码/改角色
android/           WebView 壳（MainActivity + NotifyService）
examples/          机器人样板（agent_bot.py / agent_bot_llm.py）+ 本机 agent 桥（agent_bridge.py）
tests/             smoke_test.py（接口+WS 20 项）、cards_test.py（36 项）、posts_test.py（动态 51 项）、group_settings_test.py（群设置 42 项）、feed_test.py（长轮询 11 项）
docs/              security.md / agent.md / notify.md（推送复盘）
deploy/            init.sh、systemd 单元、Caddyfile、backup.sh
dist/              各平台二进制 + APK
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
| `/opt/amo-chat/amo-chat-linux` | 二进制（前端已内嵌），systemd 单元 `amo-chat` |
| `/opt/amo-chat/data/amo.db` | SQLite（WAL） |
| `/opt/amo-chat/data/uploads/YYYYMM/` | 附件沙箱 |
| `/opt/amo-chat/backups/` | 每日 4:30 热备份，留 14 天 |
| `/etc/caddy/Caddyfile` | 反代（80→443，TLS 用 Let's Encrypt 的 IP 证书） |
| 日志 | `journalctl -u amo-chat -f` / `-u caddy -f` |

**端口**：对外 22/2222（SSH）、80/443（Caddy）、21115-21119（RustDesk，与墨聊无关）。
程序只听 `127.0.0.1:8443`，公网只走 Caddy。

> ⚠️ **别跑 `ufw --force reset`**（`deploy/init.sh` 里有这行），会把 RustDesk 的端口一起关掉。

## 常用运维

```bash
systemctl status amo-chat
systemctl restart amo-chat
journalctl -u amo-chat -n 100 --no-pager

# 建号 / 删号 / 改密码 / 改角色（都在 /opt/amo-chat 下执行）
./amo-chat-linux -data ./data -new-user "xiaoming:密码:小明"
./amo-chat-linux -data ./data -del-user "xiaoming"
./amo-chat-linux -data ./data -set-pass "xiaoming:新密码"
./amo-chat-linux -data ./data -role "xiaoming:admin"

# 热备份（不停服，VACUUM INTO；目标文件必须不存在）
./amo-chat-linux -data /opt/amo-chat/data -backup /opt/amo-chat/backups/manual-$(date +%F).db
```

> ⚠️ **第一个用 `-new-user` 创建、且没指定角色的账号会自动成为 admin。**
> 在干净库上测"普通用户能不能给非好友发私聊"时必须显式写 `:user`，否则你测的是管理员。

## 本机开发 → 部署

```bash
# 1. 交叉编译（见上）
# 2. 传上去，原子替换 + md5 比对（本地算的 md5 要和服务器上一致）
scp -i ~/.ssh/id_ed25519_kami dist/amo-chat-linux root@118.31.4.118:/opt/amo-chat/amo-chat-linux.new
ssh root@118.31.4.118 'cd /opt/amo-chat && systemctl stop amo-chat \
  && mv -f amo-chat-linux.new amo-chat-linux && chmod 755 amo-chat-linux && chown amo:amo amo-chat-linux \
  && md5sum amo-chat-linux && systemctl start amo-chat && sleep 2 \
  && curl -s -o /dev/null -w "%{http_code}\n" http://127.0.0.1:8443/healthz'
```

**改后端必须走这一步；只改前端也要重新编译部署**（线上前端是 `go:embed` 进二进制的，不是磁盘直读）。
改 `android/` 才需要重打 APK。

## HTTP API

除标注「公开」的以外都要 `Authorization: Bearer <token>`（也接受 `?token=` 和 Cookie）。

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/healthz` | 公开。存活探针，只回 `ok` |
| GET | `/api/config` | 公开。`{max_file_mb, file_ttl_hr, register, invite_only}` |
| POST | `/api/register` | **默认 403**（`-register` 才开） |
| POST | `/api/login` | `{username,password}` → `{token,user}` |
| POST | `/api/logout` | 注销当前会话 |
| POST | `/api/session/cookie` | 用现有 token 重种 Cookie（附件/图片靠 Cookie） |
| GET | `/api/me` | 自己 + 房间 + 可见用户 |
| POST | `/api/profile` | `{nickname?, avatar?}` 改资料 |
| POST | `/api/machines/pairing` | `{name}` 生成一次性配对码（`XXXX-XXXX`，10 分钟） |
| POST | `/api/machines/pair` | `{code, dir, host}` 配对码换机器 token（无登录，一次性） |
| GET/POST | `/api/machines`、`/api/machines/delete` | 我的电脑列表（带在线状态）、删除；`GET /api/machines/connect` 是 runner 用的 WS |
| POST | `/api/agent/exec`、`/api/agent/fs/read|write|list`、`/api/agent/machines` | AI 调主人电脑的 op（见上「电脑」；`machine_id` 可选，默认在线那台） |
| POST | `/mcp` | MCP server（见上「MCP server」；无状态 JSON-RPC，Bearer = 墨聊登录 token） |
| POST | `/api/style` | `{agent_style: simple|technical}` 我的 AI 回复风格（默认 simple 白话；technical 允许写路径/命令/代码名，prompt_hint 会带「回答偏好」） |
| GET | `/api/users` | 可见用户列表 |
| GET/POST | `/api/friends*` | `request / accept / reject / remove` |
| GET | `/api/rooms` | 房间列表（含未读数、最后一条） |
| POST | `/api/rooms/dm` | `{user_id}`（普通用户需好友；管理员不限） |
| POST | `/api/rooms/group` | `{name, members[]}` |
| POST | `/api/rooms/members` | 群中途拉人 |
| POST | `/api/rooms/hide` | 删除聊天（只影响自己） |
| POST | `/api/rooms/route` | `{room_id, enabled}` 群选项「自主回复」（默认关；群主/群管理员能改；WS 广播 `room_route`） |
| POST | `/api/rooms/settings` | `{room_id, name?, description?, owner_only?, slow_interval?, slow_max?}` 群设置（群名字 1-30、群描述 ≤120；「仅群主可改设置」只有群主能改；慢速模式 `slow_interval` 秒内最多 `slow_max` 条；WS 广播 `room_meta`） |
| POST | `/api/rooms/admin` | `{room_id, user_id, admin}` 设/取消群管理员（只有群主或站管理员；只能设真人） |
| POST | `/api/rooms/kick` | `{room_id, user_id}` 移出成员（群主/群管理员管普通成员，站管理员不限；留系统消息 + 给被移的人推 `kicked`） |
| GET | `/api/messages` | `?room=&before=&after=&since=&limit=` |
| GET | `/api/search` | `?q=&room=`（room 可选）→ `{hits:[...]}` |
| POST | `/api/upload` | multipart `file` → `{url,name,size,image}` |
| GET | `/uploads/*` | 附件（**要身份**；安卓下载用 `?token=`） |
| GET | `/ws?token=` | WebSocket |
| GET | `/api/feed` | 长轮询（留给以后的推送用）：`?cursor=N&timeout=240`；`?snap=1` 取当前最新游标 |
| GET | `/api/posts` | 动态列表：`?before=<id>&limit=20` → `{posts:[{id,user,nick,avatar,role,body,images[],visibility,created_at,mine,liked,like_count,likes[],comment_count,comments[]}],has_more}` |
| POST | `/api/posts` | `{body, images:[url], visibility}` 发动态（好友 `friends` 默认 / `public` / `self`）；正文 ≤2000 字、图 ≤9 张 |
| POST | `/api/posts/delete` | `{id}` 删除（作者或管理员） |
| POST | `/api/posts/like` | `{id}` 点赞/取消 → `{liked,like_count}` |
| POST | `/api/posts/comment` | `{id, body, reply_to?}` 评论/回复（≤500 字） |
| GET | `/api/posts/unread` | 未读动态数 → `{count}` |
| POST | `/api/posts/seen` | 打开动态页时清零未读 |
| GET/POST | `/api/agents*` | 管理自己的 AI：`GET/POST /api/agents`、`/update`（`{user_id, nickname, prompt?}`）、`/token`、`/delete`、`GET /api/agents/export`、`POST /api/agents/import {agents:[{nickname,prompt}]}`（整个导入一个事务） |
| GET | `/api/agent/me` \| `/rooms` \| `/messages` \| `/poll` | AI 用（agent token） |
| POST | `/api/agent/send` \| `/read` | AI 发消息 / 标已读 |
| POST | `/api/agent/trace` | 执行过程直播：`{id?, room?, reply_to?, trace}` 建/改一条 `meta.trace` 的消息并广播 `patch`（`GET /bridge/agent_bridge.py` 托管 bridge 脚本） |
| POST | `/api/agent/route-log` | `{room, msg_id, candidates[], picked, score, reason}` 记一条无 @ 路由的打分决策（`routing_decisions`） |

`/api/feed` 与 `/api/agent/poll` 共用同一份数据（`agentFeed`），字段一致；
`timeout=0` = 立刻返回一次（启动时取游标），最长挂 55 秒。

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
{"t":"moment","act":"post|like|comment|del","id":7}   // 动态有变化，只推信号不带内容；按可见性发
{"t":"room_route","room":7,"auto_route":true}         // 群主改了「自动应答」开关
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

完整结论见 [docs/security.md](docs/security.md)（三轮 78 项 + 公网加固 + 新增攻击面）。

- **没有端到端加密**：消息在服务器上是明文（SQLite）。别发真正敏感的东西。
- **附件 7 天后删除**：磁盘有限，删了就没（消息留一条「已过期」）。
- **附件要登录才能读**，但任何登录用户知道 URL 就能读（路径是不可猜的随机名）。
- **下载 URL 里带 token**（安卓 DownloadManager 不共享 Cookie）。服务端日志不记 query、
  Caddy 没配 access log，所以不会进日志；手机被 root 的话 DownloadManager 库里能读到。
- **广播队列满会丢帧**（每连接 64、全局 512），客户端重连会补拉。
- **同名昵称的 @ 分不清**：提及按昵称文本匹配。
- **单机 SQLite**，适合几十人；上百人要换 Postgres。
- **没有后台推送**：关掉 App 就收不到消息（打开才同步）。1.11 起这条路已撤。
- **备份必须整目录**：WAL 模式下数据可能在 `amo.db-wal` 里，只拷 `amo.db` 会丢。
- 没有语音、视频、表情包、端到端加密。

（v0.59 补：现在 AI 能「听」语音了——bridge 用本机 faster-whisper 把语音条转成文字贴回服务端（`POST /api/agent/transcribe`），气泡下方显示转写、AI 的提示词里也带这句；默认模型 small，CPU int8，`AMO_WHISPER_MODEL/DEVICE/COMPUTE/CACHE` 可改。）

## 文档

| 文件 | 内容 |
|---|---|
| [CHANGELOG.md](CHANGELOG.md) | 每个版本改了什么、为什么、怎么验的 |
| [docs/security.md](docs/security.md) | 威胁模型、攻击面、78 项实测、剩余风险、新增攻击面 |
| [docs/agent.md](docs/agent.md) | AI 账号怎么建、标准接入、接口、执行过程直播 |
| [docs/notify.md](docs/notify.md) | 后台推送复盘：试过什么、为什么没成 |
| [deploy/](deploy/) | 服务器初始化脚本、systemd 单元、Caddyfile、备份脚本 |

## 最近几版（v0.58 – v0.64，说明见 CHANGELOG.md 与 docs/agent.md）

- **v0.58 语音消息**：`kind=voice`（附件 + `meta.voice{ms,wave}`），点 🎤 录音条 → 波形气泡；APK 1.13 加了 `RECORD_AUDIO` + WebView 麦克风授权
- **v0.59 语音转写**：bridge 本机 faster-whisper（`small`/cpu/int8）转写 → `POST /api/agent/transcribe` 写 `meta.voice.text` → 气泡下显示、AI 上下文带 `[语音] 文字`
- **v0.60 小功能**：定时活 routines（每天 HH:MM / 每 N 分钟，北京时间）、AI 记忆本（`[[REMEMBER]]`，管理 AI 里可看改）、
  永久链接 `/?c=&m=`（`/api/messages?around=`）、搜索过滤器 `from:/in:/has:`、电脑上下线提示（WS `machine_notice`）
- **v0.61 AI 回语音 + 话题**：`/api/agent/send kind=voice`；bridge `[[VOICE]] 文字` → 本机 TTS（`AMO_TTS_CMD` 或 `D:\amo-voice\tts_bridge.bat`）→ 语音条；
  话题 threads（`messages.thread_root`，主流程/预览/未读/搜索/AI 都不含话题回复，**话题只给人聊**）
- **v0.62 接入引导 + MCP 工具化**：管理 AI →「接入到我的电脑」→ 一次性接入码 → `python examples/agent_bridge.py --connect XXXX-XXXX --dir ... --base ...`
  → 自动识别 codex/claude、写 `~/.amo-bridge.json`（含 MCP 接线）、旧 token 立刻失效；bridge 25s 心跳 → 面板显示在线/正在回答/离线；
  `/mcp` 认 agent token，新增 `get_context` / `remember`，`send_message` 支持 `thread`
- **v0.63 气泡 Markdown 渲染**：标题/粗斜体/删除线/行内码/列表/引用/分隔线/代码块/链接/表格卡片（横滚+首列冻结+复制 TSV+>10 行折 8 行）；
  全程 DOM API 防 XSS，链接只认 http(s) 且走 `Android.openUrl`（APK 1.14）交系统浏览器；纯文本走老路径零回归；测试 `tests/markdown_test.py` 59 项
- **v0.64 接入提示词改新版**：「新建 AI 助手」给的整段提示词改成**让 AI 用官方 bridge 一条命令接上**（下载 `examples/agent_bridge.py` → 要一次性接入码 → `--connect`），
  不再给手搭机器人的 60 行骨架；bridge 给接了 MCP 的 CLI 加一句「回答只写正文，别调 `send_message` 重复发」（实测 codex 会发两遍）
- 测试都在 `tests/`（markdown/voice/voice_stt/extras/thread_voice/bridge_connect/machine/group_settings/style_expiry/cards/posts/mcp/agent_pkg/smoke）；参考仓库在 `D:\amo-chat-refs\`，本地笔记 `DESIGN-NOTES.md`
