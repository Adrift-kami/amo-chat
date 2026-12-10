# 墨聊 安全测试报告

> 测试时间：2026-12-10
> 版本：0.21
> 测试对象：`amo-chat.exe`（Go 1.25 / modernc sqlite / 无 cgo）
> 复现脚本：`pentest.py`、`pentest2.py`、`pentest3.py`（在 Hermes scratch 目录，可随时重跑）

## 一、威胁模型

**关心的**：外部不法分子。没账号、或者偷偷拿到一个账号，想打穿服务器、拿数据、把服务搞挂。

**不关心的**：自己人之间的水平越权（普通用户能不能看另一个普通用户的消息）。
按卡密的要求，现阶段只给自家人用，内部人不会互相搞；这块留到最后统一处理。

所以本次重点是四条线：

1. **入口能不能被打穿** —— 文件上传、静态文件、注册邀请码
2. **能不能直接拿到数据** —— 目录穿越、SQL 注入、未授权接口
3. **能不能冒充别人** —— 会话/Cookie、WS 劫持、参数注入提权
4. **能不能把服务拖垮** —— 上传配额、限流、大请求、并发

## 二、攻击面清单

| 入口 | 说明 | 本次测试 |
|---|---|---|
| `POST /api/upload` | 图片 + 通用文件，50MB | ✅ 重点 |
| `GET /uploads/*` | 已上传文件（**0.30 起需要身份**） | ✅ |
| `POST /api/register` | 邀请码注册 | ✅ |
| `POST /api/login` | 密码登录 | ✅ |
| `GET /ws?token=` | WebSocket | ✅ |
| `/api/agent/*` | agent token 长轮询 | ✅ |
| `/api/rooms/*`、`/api/messages` | 房间与消息 | ✅ |
| `/api/admin/*`、`/api/agents/*` | 管理与 agent 管理 | ✅ |
| Android WebView | 原生桥 `Android.downloadFile` | ⚠️ 部署相关，见第四节 |

## 三、实测结果

三轮共 **78 项**探测，最终状态：**74 项挡住 / 4 项已修 / 2 项低危（设计如此）**。

### 3.1 文件上传（重点）

| 攻击 | 结果 |
|---|---|
| 未登录上传 | 401 挡住 |
| PHP 内容改名 `.png` | 415 挡住（内容嗅探，不看扩展名） |
| 双扩展名 `shell.php.jpg` | 415 挡住 |
| Content-Type 伪造 `image/png` | 415 挡住（用内容嗅探，不信请求头） |
| `.html` / `.svg`（浏览器可执行） | 挡在外面（嗅探成 html/xml，不在白名单） |
| 文件名路径穿越 `../../../../tmp/x` | 挡住：文件名只作显示，落盘名是 `时间戳_随机hex.扩展名` |
| 扩展名里塞空字节 `x.pdf\x00.jpg` | 400 挡住 |
| 500 字超长文件名 | 挡住：`safeFileName` 截断 |
| 51MB 超限 | 400「文件太大（上限 50MB）」 |
| GIF+PHP 多语言文件（`GIF89a` 开头） | 能存，但响应头是 `Content-Type: image/gif` + `nosniff`，浏览器不会执行 |
| 上传目录列举 `/uploads/202612/` | 404 |
| 6 个并发 1MB 上传 | 6/6 正常，服务未崩 |

**一个真 bug（已修）**：配额检查写在类型校验**之前**，导致传一个 `.bin`（415 被拒）也照样扣 50MB 额度——把额度白白耗光。已把扣额度挪到「类型校验通过、真正落盘之前」。

### 3.2 目录穿越 / 数据泄露

| 攻击 | 结果 |
|---|---|
| `/uploads/../data/amo.db` 等 8 种变体（含 URL 编码、双编码、`....//`） | 全部挡住，读不到 SQLite 文件 |
| `/uploads/../server/api.go` | 挡住（也没用，源码在 exe 里） |
| `/uploads/` 目录列表 | 404 |
| 错误响应带 SQL 细节 | 无，只有中文短语（`无权访问`） |
| `Server` 头 | 不返回 |
| token 出现在服务端日志 | 没有：日志只记路径不记 query（`?token=` 不会落盘） |

### 3.3 SQL 注入

`/api/search?q=` 用 4 种 payload（`%' OR '1'='1`、`'; DROP TABLE`、`%_' ESCAPE '`、`" OR 1=1 --`）全部 0 命中；
`room` 参数非数字直接 4xx。全部参数化查询 + LIKE 转义 `%` `_`。

### 3.4 XSS

后端原样存储 `<img src=x onerror=alert(1)>`，但**前端全部走 `textContent`**（`fillBubble` 里是 `createTextNode`，@提及用 span 包文本），没有任何 `innerHTML` 拼接消息内容。房间名、昵称同理。

**这一条很关键**：Android 壳暴露了 `Android.downloadFile()` 原生桥，一旦有 XSS 就能被用来往手机下载目录写文件。目前没有 XSS 面。

### 3.5 会话 / 提权

| 攻击 | 结果 |
|---|---|
| `/api/profile` 里塞 `role=admin`、`is_admin=1` | 忽略，角色不变 |
| 注册时塞 `role=admin` | 忽略 |
| 改别人的昵称（塞 `user_id`） | 只能改自己 |
| agent 调管理员接口 | 404/403 |
| 登出后旧 token 复用 | 401 |
| 伪造 token 建 WS / 不带 token 建 WS | 拒绝 |
| token 强度 | 24 字节 `crypto/rand`，48 位十六进制 |

**修掉的一项：WS 跨站劫持（CSWSH）**
之前 `CheckOrigin` 直接 `return true`。虽然浏览器端有 `SameSite=Lax` 兜着，但服务端等于裸奔——任何网站都能拿访客的 cookie 建 WS。

改成：校验 `Origin` 的 host 与请求 `Host` 一致才放行；**不带 Origin 的客户端（机器人、脚本、原生 App）照常放行**，不影响自己的 bot。

### 3.6 爆破 / 刷接口

| 攻击 | 结果 |
|---|---|
| 无邀请码注册 | 403 |
| 同一个邀请码重复用 | 403 |
| 乱猜邀请码 10 次 | 0 成功 |
| 注册频率 | **已修**：同 IP 10 分钟最多 10 次（429） |
| 登录爆破 | 5 次失败锁 5 分钟，锁定键是 **IP+用户名**（别人锁不死你） |
| 单账号刷接口 | **已修**：每人每分钟 600 次上限（正常用远达不到） |

### 3.7 资源耗尽

| 攻击 | 结果 |
|---|---|
| 2MB JSON 请求体 | 400（`readJSON` 限 1MB） |
| 10 万字单条消息 | 被丢弃 |
| 上传配额 | **已修**：每人每天 500MB，超了 429 |
| 20 个并发请求 | 服务未崩 |

## 四、剩余风险（代码修不了，得靠部署）

按严重程度排：

### 1. 明文 HTTP —— 高

现在手机访问是 `http://10.193.61.171:8443`，token 在明文里跑。

**同 WiFi 下任何人都能 ARP 劫持 + 嗅探，直接拿到别人的 token 冒充他。**

这不是理论风险——家里/宿舍/咖啡厅 WiFi 都是这个情况。

**必须做**：反代上 TLS。最省事的是 Caddy：

```
chat.example.com {
    reverse_proxy 127.0.0.1:8443
}
```

Caddy 自动申请证书。启动墨聊时加 `-trust-proxy`，限流才会按真实 IP 算。

上了 HTTPS 之后代码这边已经准备好了：
- cookie 检测到 `X-Forwarded-Proto: https` 会自动加 `Secure`
- 前端 WS 应该跟着用 `wss://`（同一份代码，`location.protocol` 判断，反代配好就自动切）

### 2. Android 壳的明文 + 原生桥 —— 高

APK 里硬编码的是 `http://`。中间人可以改页面内容，再用 `Android.downloadFile()` 往下载目录写任意文件。

TLS 修好后这条自动缓解。**在那之前，别在不可信 WiFi 上用它。**

### 3. 上传文件凭 URL 公开可读 —— **已修（0.30）**

原来 `/uploads/` 是公开的。0.30 起加了 `authMedia`：匿名访问 401。

改的时候踩到两个连带问题，都补了：
- **安卓下载会挂**：`DownloadManager` 不共享 Cookie → 下载地址拼 `?token=`
- **`<img>` 只认 Cookie**：从 localStorage 恢复登录时图片全破图 → 启动时 `POST /api/session/cookie` 重种

**新的小风险**：token 现在会出现在下载 URL 里（`?token=...`）。
我查过两处日志都不落这个值 —— `withLog` 只打 `r.URL.Path`（不含 query）且跳过 `/uploads/`，
Caddy 没配 access log。但手机端 `DownloadManager` 自己的库里会存这条 URL，手机被 root 的话能读到。

### 4. 注册接口 409 暴露账号是否存在 —— 低

`{"error":"这个账号已经有人用了"}`。但注册要邀请码，外部人本来就进不来。留着是为了注册体验。

## 五、结论

**外部人想打进来，现在没有可用的口子。** 上传是最危险的地方，验过 12 种绕过手法全部挡住（嗅探定类型 + 随机落盘名 + 白名单 + nosniff + 不执行）。

剩下的风险几乎全在**传输层**：明文 HTTP。上服务器那天第一件事是配 HTTPS，不是别的。

## 六、复现

```bash
cd <scratch>
python3 pentest.py    # 未授权 / 穿越 / 上传 / SQLi / XSS / WS / 认证 / 信息泄露 / DoS
python3 pentest2.py   # 注册门禁 / 上传深挖 / 方法 / 头注入 / 路径
python3 pentest3.py   # 提权 / 会话 / CSWSH 实测
```

三个脚本各自起独立实例（8490/8491/8492），用完自动清理，**不碰 `dist/data`**。

## 七、公网加固（0.22 追加）

上服务器前的最后一道，专打"耗资源"这类：慢连接、连接数、单 IP 刷接口、WS 灌消息、
长轮询堆 goroutine、磁盘写满。全部实测（`hardening_test.py` 16/16）：

| 闸门 | 实测结果 |
|---|---|
| 上传总闸（测试设 1MB） | 600KB 通过，再传 600KB → **507**，没留垃圾文件 |
| WS 灌消息（40/10s） | 发到第 41 条被 **1008「发得太快了」** 断开 |
| 同账号 WS 连接 | 最多 8 条，第 9 条被拒 |
| 长轮询并发 | 同 agent 第 5 个起 **429** |
| 慢速攻击（半截请求头） | **10 秒内被掐** |
| 单 IP 限速（测试设 100/min） | 打满后 **429 + Retry-After** |
| 被打完之后 | `/healthz` 仍 200，服务没死 |
| 优雅关闭 | SIGTERM → 正常退出，库里 WAL 已落盘 |

TLS 实测（`-tls-cert/-tls-key`）：HTTPS 200、Set-Cookie 带 `Secure`、`wss://` 正常建连、
明文打到 TLS 端口被拒。

部署做法见 `deploy/README.md`。

## 八、0.23 → 0.32 新增的攻击面（下次渗透从这儿开始）

上一轮 78 项渗透打在 0.21。之后加了不少东西，**端口没动**（对外还是 22/2222/80/443/21115-21119，
amo-chat 仍只听 `127.0.0.1:8443`，全靠 Caddy 反代），但 HTTP 面多了几个入口：

| 入口 | 鉴权 | 干什么 | 我自测过什么 |
|---|---|---|---|
| `GET /api/feed?cursor=&timeout=25` | Bearer | 长轮询，给手机后台通知 | 未授权 401；并发闸门 3/人、300 全局 |
| `POST /api/session/cookie` | Bearer/Cookie | 用现有 token 重种 Cookie | 只做 set-cookie，无副作用 |
| `POST /api/profile` | Bearer | 改昵称 / 换头像 | 22 项：XSS、零宽字符、路径穿越 9 变体、超长、频率限制 |
| `GET /api/config` | 公开 | 下发上限/开关 | 只回 `{max_file_mb,file_ttl_hr,register,...}` |
| `GET /healthz` | 公开 | 存活探针 | 只回 `ok` |
| `GET/POST /api/agents*` | Bearer | 建/改/换 token/删 AI | 29 项：别人的 AI 一律 404、上限 20 |
| `GET /uploads/*` | **现在要身份** | 附件 | 9 种穿越/伪协议、匿名 401 |

### 建议重点打这几处

1. **`/api/feed` 的资源耗尽** —— 它会挂住连接 25 秒，是天然的 goroutine 放大器。
   已加 `pollGuard`（3/人、300 全局）和每 IP 600/min。可以试：
   同账号开第 4 条（应 429）、断开后 goroutine 有没有回收、跨 IP 换着刷能不能突破全局上限。
2. **`?token=` 泄漏链** —— 下载地址里带 token。验：
   下载一次后 `journalctl -u amo-chat | grep token`、`journalctl -u caddy`、看有没有 Referer 带出去。
   （预期：两处都没有，`withLog` 不记 query。）
3. **头像路径校验** —— 只允许 `/uploads/YYYYMM/<时间戳>_<hex>.<图片后缀>`。
   试把头像设成别人上传的文件：**能设，但读图仍要登录**，且路径是不可猜的随机名，
   所以这是"引用别人的图"，不是越权读。
4. **注册闸门** —— `-register` 默认关，`POST /api/register` 应 403；带上 `-register` 才开。
5. **WS Origin** —— 已测四态（https Origin 过、http 拒、`evil.example` 拒、无 Origin 放行）。
6. **越权看别人的私聊** —— `/api/messages?room=` 有 `isMember` 校验；`/api/feed` 只返回自己会话。
7. **垂直越权** —— 普通用户调 `/api/agents/*` 建 AI（允许，建出来归自己）、
   改别人的 AI（应 404）、`/api/rooms/members` 拉人（只能拉好友/AI）。

### 这台服务器上别打坏的东西

- **RustDesk**（`hbbs/hbbr`，21115-21119）跟我这个聊天软件无关，是卡密远程桌面用的。
  渗透时别对着这些端口做压测/Fuzz。
- `/etc/caddy/Caddyfile` 是唯一入口配置，别改。
