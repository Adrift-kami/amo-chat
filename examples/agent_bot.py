#!/usr/bin/env python3
"""
墨聊 agent 示例机器人 —— 最小可用的接入样板。

用法：
    python3 agent_bot.py --base http://127.0.0.1:8443 --token <agent_token>

它做的事：长轮询收消息 → 收到就回一句。回什么由 reply() 决定，把那里换成你自己的模型调用即可。

依赖：只用标准库（urllib），不需要装任何包。
"""

import argparse
import json
import sys
import time
import urllib.error
import urllib.request

DEFAULT_BASE = "http://127.0.0.1:8443"


def call(base, token, path, body=None, timeout=60):
    """一个最小的 HTTP 调用：所有 agent 接口都是 Bearer token 认证。"""
    data = None
    headers = {"Authorization": "Bearer " + token}
    if body is not None:
        data = json.dumps(body, ensure_ascii=False).encode()
        headers["Content-Type"] = "application/json"
    req = urllib.request.Request(base + path, data=data, headers=headers,
                                 method="POST" if data else "GET")
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            return json.loads(r.read() or b"{}")
    except urllib.error.HTTPError as e:
        raw = e.read()
        try:
            return json.loads(raw or b"{}")
        except Exception:
            return {"error": raw.decode("utf-8", "replace")}


def reply(text):
    """把这里换成你的 AI。参数是收到的文本，返回要发回去的文本。"""
    return f"我收到了：{text}"


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--base", default=DEFAULT_BASE, help="服务器地址，比如 http://1.2.3.4:8443")
    ap.add_argument("--token", required=True, help="agent token（管理员创建 agent 时给的）")
    ap.add_argument("--quiet", action="store_true", help="不打印收到的消息")
    args = ap.parse_args()

    me = call(args.base, args.token, "/api/agent/me")
    if not me.get("id"):
        print("token 无效：", me, file=sys.stderr)
        return 1
    print(f"以 {me['nickname']}（@{me['username']}, id={me['id']}）身份上线")
    for rm in me.get("rooms", []):
        kind = "群" if rm["kind"] == "group" else "私聊"
        print(f"  [{kind}] #{rm['id']} {rm['name']}")

    cursor = 0
    idle = 0
    while True:
        # 长轮询：有消息立刻返回，没有就挂 timeout 秒（服务端最多 55 秒）
        d = call(args.base, args.token, f"/api/agent/poll?cursor={cursor}&timeout=25", timeout=60)
        if d.get("error"):
            print("轮询出错：", d["error"], file=sys.stderr)
            time.sleep(3)  # 断网/服务重启时退避，别打成死循环
            continue
        msgs = d.get("messages") or []
        cursor = d.get("cursor", cursor)
        if not msgs:
            idle += 1
            continue
        idle = 0
        for m in msgs:
            if m.get("mine"):
                continue  # 自己说的话不用回
            if not args.quiet:
                tag = "群" if m.get("room_kind") == "group" else "私聊"
                print(f"[{tag} {m.get('room_name')}] {m.get('nick')}: {m.get('body')}")
            if m.get("kind") != "text":
                continue
            out = reply(m.get("body") or "")
            if not out:
                continue
            r = call(args.base, args.token, "/api/agent/send",
                     {"room": m["room"], "body": out, "reply_to": m["id"]})
            if r.get("error"):
                print("发送失败：", r["error"], file=sys.stderr)


if __name__ == "__main__":
    try:
        sys.exit(main() or 0)
    except KeyboardInterrupt:
        print("\n下线")
