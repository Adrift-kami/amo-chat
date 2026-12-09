#!/usr/bin/env python3
"""给本地实例灌一批演示数据：3 个用户、1 个群、1 个私聊、若干消息和一张图。"""
import json
import os
import sys
import time
import urllib.error
import urllib.request
import uuid

BASE = os.environ.get("BASE", "http://127.0.0.1:8443")
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from smoke_test import WS  # noqa: E402  复用最小 WS 客户端


def req(path, data=None, token=None, raw=None, ctype=None):
    headers = {}
    if token:
        headers["Authorization"] = "Bearer " + token
    if raw is not None:
        body = raw
        headers["Content-Type"] = ctype or "application/octet-stream"
    elif data is not None:
        body = json.dumps(data).encode()
        headers["Content-Type"] = "application/json"
    else:
        body = None
    r = urllib.request.Request(BASE + path, data=body, headers=headers,
                               method="POST" if body else "GET")
    try:
        with urllib.request.urlopen(r, timeout=10) as resp:
            return resp.status, json.loads(resp.read() or b"{}")
    except urllib.error.HTTPError as e:
        return e.code, json.loads(e.read() or b"{}")


PEOPLE = [
    # (账号, 昵称, 邀请码)
    ("kami", "阿墨", "amo-d1"),
    ("xiaoman", "小满", "amo-d2"),
    ("laobao", "老鲍", "amo-d3"),
]


def main():
    tokens, ids = {}, {}
    for user, nick, code in PEOPLE:
        st, r = req("/api/register", {"code": code, "username": user,
                                      "password": "password123", "nickname": nick})
        if st != 200:
            st, r = req("/api/login", {"username": user, "password": "password123"})
            if st != 200:
                print("fail", user, st, r)
                return
        tokens[user] = r["token"]
        ids[user] = r["user"]["id"]
        print("user", user, "id", ids[user])

    # 群
    members = [ids["xiaoman"], ids["laobao"]]
    st, g = req("/api/rooms/group", {"name": "夜猫子", "members": members}, token=tokens["kami"])
    assert st == 200, (st, g)
    group = g["room_id"]
    # 私聊
    st, dm = req("/api/rooms/dm", {"user_id": ids["xiaoman"]}, token=tokens["kami"])
    dmroom = dm["room_id"]
    print("group", group, "dm", dmroom)

    # 上传一张图
    with open(os.path.join(os.path.dirname(__file__), "..", "server", "web", "icon-512.png"), "rb") as f:
        img = f.read()
    boundary = "----" + uuid.uuid4().hex
    body = (f"--{boundary}\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.png\"\r\n"
            f"Content-Type: image/png\r\n\r\n").encode() + img + f"\r\n--{boundary}--\r\n".encode()
    st, up = req("/api/upload", raw=body, ctype=f"multipart/form-data; boundary={boundary}",
                 token=tokens["kami"])
    print("upload", st, up)

    # 连 WS 发消息
    conns = {u: WS(tokens[u]) for u in tokens}
    for u, c in conns.items():
        c.wait_for("hello")

    script = [
        ("kami", group, "text", "人都到齐了吧？"),
        ("xiaoman", group, "text", "到了到了，这个界面比微信清爽"),
        ("laobao", group, "text", "主要是清净，没人天天发广告"),
        ("kami", group, "text", "服务器在我那台小机器上，2 核 1.6G，跑这个绰绰有余"),
        ("xiaoman", group, "text", "那以后聊天记录是不是都在你手里"),
        ("kami", group, "text", "在 SQLite 里躺着，除了我们几个谁也看不到"),
        ("laobao", group, "text", "发张图试试"),
        ("kami", group, "image", up["url"]),
        ("xiaoman", group, "text", "图挺快啊"),
        ("kami", group, "text", "26Mbps 的带宽，发图没压力"),
        ("laobao", group, "text", "行，那把老陈也拉进来"),
        ("kami", dmroom, "text", "私聊也通了，你看得到吗"),
        ("xiaoman", dmroom, "text", "看得到，就是上面这个"),
    ]
    for user, room, kind, body_ in script:
        conns[user].send({"t": "send", "room": room, "kind": kind, "body": body_})
        time.sleep(0.35)

    time.sleep(0.6)
    for c in conns.values():
        try:
            c.s.close()
        except Exception:
            pass
    print("demo data ready:", len(script), "messages")


if __name__ == "__main__":
    main()
