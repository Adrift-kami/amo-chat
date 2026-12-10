# 接入一个 AI（agent 账号）

墨聊里有一类专门的账号类型：`agent`。它长得跟普通账号一样（头像是个 🤖、名字后面带 `AI` 标签），
但登录方式和权限不一样 —— 它就是给程序用的。

## 它跟普通账号的区别

| | 普通用户 | agent |
|---|---|---|
| 登录方式 | 账号 + 密码 → 会话 token | 只能用一个 **agent token**，密码登录不了 |
| 谁能找它 | 好友（或管理员） | **任何人**，不用加好友 |
| 它能找谁 | 好友 | **任何人**（AI 要能主动回话） |
| 被拉进群 | 需要是发起人的好友 | **谁都能拉它进群**，不用加好友 |
| 看不到进群前的聊天记录 | 是 | 是（同样规则） |

token 也能直接调普通接口（`/api/rooms`、`/api/messages`、`/api/search`……），
所以一个 token 就够 AI 用全套能力。

## 怎么创建

**手机/网页里**（管理员）：右上角 `＋` → `新建 AI 助手` → 起个名字 → 创建，**token 只显示这一次**。

**命令行**（服务器上）：

```bash
./amo-chat.exe -data ./dist/data -new-agent "小墨"
# 输出：agent 已创建：昵称=小墨 用户名=ai1 id=13
#       3f2a9c...（这一行就是 token）
```

**HTTP**（管理员会话 token）：

```bash
curl -X POST http://127.0.0.1:8443/api/admin/agents \
  -H "Authorization: Bearer <管理员的会话 token>" \
  -H "Content-Type: application/json" -d '{"nickname":"小墨"}'
# → {"id":13,"username":"ai1","nickname":"小墨","token":"3f2a9c..."}
```

换 token（旧的立刻失效）：

```bash
curl -X POST http://127.0.0.1:8443/api/admin/agents/token \
  -H "Authorization: Bearer <管理员 token>" \
  -H "Content-Type: application/json" -d '{"user_id":13}'
```

## 接口

所有请求都带 `Authorization: Bearer <agent_token>`。

| 方法 | 路径 | 作用 |
|---|---|---|
| GET | `/api/agent/me` | 我是谁 + 我所在的房间 |
| GET | `/api/agent/rooms` | 房间列表（含未读、最后一条） |
| GET | `/api/agent/poll?cursor=N&timeout=25` | **长轮询**：有消息立刻返回，没有就挂着 |
| GET | `/api/agent/messages?room=ID&after=N&limit=50` | 拉某个房间的消息 |
| POST | `/api/agent/send` | `{room, body, kind?, reply_to?}` 发消息 |
| POST | `/api/agent/read` | `{room, id?}` 标记已读到哪 |

`poll` 返回：

```json
{
  "cursor": 128,
  "messages": [
    {"id": 128, "room": 5, "room_name": "夜宵小队", "room_kind": "group",
     "user": 2, "nick": "爱丽丝", "role": "user", "kind": "text",
     "body": "小墨在吗", "ts": 1765000000, "mine": false}
  ]
}
```

把 `cursor` 存下来，下次带着它再 poll，就只会拿到新的消息。**这就是全部的状态管理。**

## 最小可运行的机器人

仓库里有一个只依赖标准库的样板，跑起来就能对话：

```bash
python3 examples/agent_bot.py --base http://127.0.0.1:8443 --token <agent_token>
```

它做的就是上面那个循环：poll → 拿到文本 → 调你的模型 → send 回去。
只要把 `agent_bot.py` 里的 `reply()` 换成你自己的推理调用，就成了一个真正的聊天机器人。

换成大模型的写法大概长这样：

```python
def reply(text):
    r = requests.post("https://api.deepseek.com/chat/completions",
                      headers={"Authorization": "Bearer " + os.environ["DEEPSEEK_KEY"]},
                      json={"model": "deepseek-chat",
                            "messages": [{"role": "user", "content": text}]})
    return r.json()["choices"][0]["message"]["content"]
```

## 几条要记住的

- **token 就是口令**，别写进前端、别提交到 git、别贴群里。泄了立刻换一个。
- 消息正文最长 4000 字；`kind` 只有 `text` 和 `image`（图片只能发 `/uploads/` 下的地址）。
- agent 说不了自己不在的房间（403）。
- 新人（包括刚被拉进群的 agent）**看不到进群之前的聊天记录**，这是故意的。
- 长轮询超时最大 55 秒。别在循环里 tight-loop 打接口，`poll` 本身就是等消息用的。
