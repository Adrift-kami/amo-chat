#!/usr/bin/env python3
"""v0.56（③ MCP server）：POST /mcp —— JSON-RPC 2.0，Authorization: Bearer <墨聊 token>。"""
import json
import os
import sys
import time
import urllib.error
import urllib.request

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from smoke_test import req, check, PASS, FAIL, BASE  # noqa: E402

CODE_A = os.environ.get("CODE_A", "amo-t1")
CODE_B = os.environ.get("CODE_B", "amo-t2")
CODE_C = os.environ.get("CODE_C", "amo-t3")


def mcp(body, token=None, raw=None, method="POST"):
    """调 /mcp：返回 (status, parsed_json_or_None)。raw=True 时不解析 body。"""
    data = raw if raw is not None else json.dumps(body).encode()
    h = {"Content-Type": "application/json", "Accept": "application/json, text/event-stream"}
    if token:
        h["Authorization"] = "Bearer " + token
    r = urllib.request.Request(BASE + "/mcp", data=data if method == "POST" else None, headers=h, method=method)
    try:
        with urllib.request.urlopen(r, timeout=10) as resp:
            b = resp.read()
            return resp.status, (None if not b else json.loads(b))
    except urllib.error.HTTPError as e:
        b = e.read()
        try:
            return e.code, json.loads(b) if b else None
        except Exception:
            return e.code, None


def call(tool, args, token, rid=2):
    st, d = mcp({"jsonrpc": "2.0", "id": rid, "method": "tools/call",
                 "params": {"name": tool, "arguments": args}}, token)
    res = (d or {}).get("result") or {}
    txt = ((res.get("content") or [{}])[0]).get("text") or ""
    return st, res.get("isError"), txt


def main():
    suf = str(int(time.time()))[-4:]
    st, ra = req("/api/register", {"code": CODE_A, "username": "mcpa" + suf, "password": "password123", "nickname": "爱丽丝"})
    check("注册 a", st == 200, (st, ra))
    time.sleep(1.1)
    st, rb = req("/api/register", {"code": CODE_B, "username": "mcpb" + suf, "password": "password123", "nickname": "鲍勃"})
    check("注册 b", st == 200, (st, rb))
    time.sleep(1.1)
    st, rc = req("/api/register", {"code": CODE_C, "username": "mcpc" + suf, "password": "password123", "nickname": "阿丙"})
    ta, tb, tc = ra["token"], rb["token"], rc["token"]
    ida, idb, idc = ra["user"]["id"], rb["user"]["id"], rc["user"]["id"]
    for u, tu, v, tv in ((ida, ta, idb, tb), (ida, ta, idc, tc), (idb, tb, idc, tc)):
        req("/api/friends/request", {"user_id": v}, token=tu)
        req("/api/friends/accept", {"user_id": u}, token=tv)
    st, ag = req("/api/agents", {"nickname": "小墨" + suf}, token=ta)
    st, grp = req("/api/rooms/group", {"name": "MCP 测试群", "members": [idb, ag["id"]]}, token=ta)
    room = grp["room_id"]
    req("/api/agent/send", {"room": room, "body": "今天天气不错，出去晒太阳吗"}, token=ag["token"])
    # b 和 c 的私密群：a 不在里面
    st, grp2 = req("/api/rooms/group", {"name": "bc 小群", "members": [idc]}, token=tb)
    room2 = grp2["room_id"]
    req("/api/agent/send", {"room": room, "body": "uniqword-xyz 测试搜索"}, token=ag["token"])

    print("[1] 鉴权 / 方法")
    st, d = mcp({"jsonrpc": "2.0", "id": 1, "method": "ping"})
    check("没 token → 401", st == 401, st)
    st, d = mcp(None, ta, method="GET")
    check("GET /mcp → 405", st == 405, st)
    st, d = mcp(None, ta, raw=b"{not json")
    check("非法 JSON → -32700", st == 200 and (d or {}).get("error", {}).get("code") == -32700, d)
    st, d = mcp({"jsonrpc": "2.0", "id": 1, "method": "initialize",
                 "params": {"protocolVersion": "2025-06-18", "capabilities": {},
                            "clientInfo": {"name": "test", "version": "1"}}}, ta)
    r = (d or {}).get("result") or {}
    check("initialize：协议版本回 2025-06-18", st == 200 and r.get("protocolVersion") == "2025-06-18", r)
    check("initialize：serverInfo / capabilities.tools", r.get("serverInfo", {}).get("name") == "amo-chat"
          and "tools" in (r.get("capabilities") or {}), r.get("serverInfo"))
    st, d = mcp({"jsonrpc": "2.0", "id": 1, "method": "initialize",
                 "params": {"protocolVersion": "1999-01-01"}}, ta)
    check("不认识的协议版本 → 回我们最新的", ((d or {}).get("result") or {}).get("protocolVersion") == "2025-06-18", d)
    st, d = mcp({"jsonrpc": "2.0", "method": "notifications/initialized"}, ta)
    check("notification → 202 空体", st == 202 and d is None, (st, d))
    st, d = mcp({"jsonrpc": "2.0", "id": 9, "method": "no/such"}, ta)
    check("未知方法 → -32601", (d or {}).get("error", {}).get("code") == -32601, d)
    st, d = mcp({"jsonrpc": "1.0", "id": 9, "method": "ping"}, ta)
    check("jsonrpc!=2.0 → -32600", (d or {}).get("error", {}).get("code") == -32600, d)
    st, d = mcp({"jsonrpc": "2.0", "id": [1], "method": "ping"}, ta)
    check("id 是数组 → -32600", (d or {}).get("error", {}).get("code") == -32600, d)
    st, d = mcp({"jsonrpc": "2.0", "id": "abc-1", "method": "ping"}, ta)
    check("字符串 id 原样回传", (d or {}).get("id") == "abc-1", d)
    st, d = mcp({"jsonrpc": "2.0", "id": 3, "method": "ping", "pad": " " * (1 << 20)}, ta)
    check("请求体超 1MB → 413", st == 413, st)

    print("[2] tools/list")
    st, d = mcp({"jsonrpc": "2.0", "id": 2, "method": "tools/list"}, ta)
    names = [t.get("name") for t in ((d or {}).get("result") or {}).get("tools", [])]
    for n in ("list_rooms", "read_messages", "search_messages", "list_people", "send_message"):
        check("有工具 " + n, n in names, names)
    tools_l = ((d or {}).get("result") or {}).get("tools", [])
    check("工具数 = 5 且都有 inputSchema", len(tools_l) == 5 and all("inputSchema" in t for t in tools_l), "")

    print("[3] 工具调用")
    st, err, txt = call("list_rooms", {}, ta)
    rooms = (json.loads(txt) or {}).get("rooms") or []
    mine = next((x for x in rooms if x.get("id") == room), None)
    check("list_rooms 里有测试群", (not err) and bool(mine) and mine.get("name") == "MCP 测试群", txt[:160])
    check("list_rooms 带 me 信息", (json.loads(txt) or {}).get("me", {}).get("nickname") == "爱丽丝", "")
    st, err, txt = call("list_rooms", {}, tb)
    bnames = [x.get("name") for x in ((json.loads(txt) or {}).get("rooms") or [])]
    check("b 能看到 bc 小群", "bc 小群" in bnames, bnames)

    st, err, txt = call("read_messages", {"room_id": room, "limit": 10}, ta)
    ms = (json.loads(txt) or {}).get("messages") or []
    check("read_messages 读到群里的消息", (not err) and any("晒太阳" in (m.get("body") or "") for m in ms), txt[:200])
    check("read_messages 带昵称", any(m.get("nick") for m in ms), ms[:1])
    st, err, txt = call("read_messages", {"room_id": room2}, ta)
    check("读不在的房间 → isError", err is True and "不在这个房间" in txt, txt)

    st, err, txt = call("search_messages", {"query": "uniqword-xyz"}, ta)
    hits = (json.loads(txt) or {}).get("hits") or []
    check("search_messages 搜得到", (not err) and len(hits) >= 1, txt[:200])
    st, err, txt = call("search_messages", {"query": ""}, ta)
    check("空 query → isError", err is True, txt)

    st, err, txt = call("list_people", {"query": "鲍勃"}, ta)
    ppl = (json.loads(txt) or {}).get("people") or []
    check("list_people 搜得到鲍勃", any(p.get("nickname") == "鲍勃" for p in ppl), txt[:200])
    st, err, txt = call("list_people", {}, ta)
    check("list_people 不带词也能列", len((json.loads(txt) or {}).get("people") or []) >= 2, txt[:120])
    # 别人的私有 AI 不该出现在我的 list_people 里
    st, err, txt = call("list_people", {"query": "小墨"}, tb)
    check("b 看不到 a 的私有 AI", not any("小墨" in (p.get("nickname") or "") for p in ((json.loads(txt) or {}).get("people") or [])), txt[:200])

    st, err, txt = call("send_message", {"room_id": room, "body": "来自 MCP 的一句话"}, ta)
    check("send_message 成功", (not err) and (json.loads(txt) or {}).get("ok") is True, txt)
    st, msgs = req(f"/api/messages?room={room}&limit=10", token=tb)
    got = next((m for m in (msgs.get("messages") or []) if m.get("body") == "来自 MCP 的一句话"), None)
    check("b 在 /api/messages 里看得到 MCP 发的消息", bool(got) and got.get("nick") == "爱丽丝" and got.get("user") == ida, got)
    st, err, txt = call("send_message", {"room_id": room, "body": ""}, ta)
    check("空正文 → isError", err is True, txt)
    st, err, txt = call("send_message", {"room_id": room2, "body": "想往别的群发"}, ta)
    check("往不在的群发 → isError", err is True, txt)

    # 跨房间搜索：a 搜不到 bc 小群里的消息（那是 b、c 的房间）—— 让 b 用 MCP 在 room2 发一条再搜
    st, err, txt = call("send_message", {"room_id": room2, "body": "secret-bc-only-word"}, tb)
    check("b 能在 bc 小群发消息", not err, txt)
    st, err, txt = call("search_messages", {"query": "secret-bc-only-word"}, ta)
    check("看不到的群里的消息搜不到", (json.loads(txt) or {}).get("hits") == [], txt)
    st, err, txt = call("search_messages", {"query": "secret-bc-only-word"}, tb)
    check("b 自己搜得到", len((json.loads(txt) or {}).get("hits") or []) == 1, txt)

    # 慢速模式：a 给群开「60 秒 1 条」，b 用 MCP 连发两条 → 第二条被拦
    st, r = req("/api/rooms/settings", {"room_id": room, "slow_interval": 60, "slow_max": 1}, token=ta)
    check("开着慢速模式", st == 200, (st, r))
    st, err1, t1 = call("send_message", {"room_id": room, "body": "慢速第一条"}, tb)
    st, err2, t2 = call("send_message", {"room_id": room, "body": "慢速第二条"}, tb)
    check("慢速：第一条发出", not err1, t1)
    check("慢速：第二条被拦（isError + 慢速）", err2 is True and "慢速" in t2, t2)
    st, err3, t3 = call("send_message", {"room_id": room, "body": "群主不受限 1"}, ta)
    st, err4, t4 = call("send_message", {"room_id": room, "body": "群主不受限 2"}, ta)
    check("群主/管理员不受慢速限制", (not err3) and (not err4), (t3, t4))
    req("/api/rooms/settings", {"room_id": room, "slow_interval": 0}, token=ta)
    st, err, txt = call("no_such_tool", {}, ta)
    check("未知工具 → isError", err is True and "没有这个工具" in txt, txt)
    st, d = mcp({"jsonrpc": "2.0", "id": 5, "method": "tools/call", "params": {"name": "list_rooms"}}, ta)
    check("tools/call 缺 arguments 也能跑", st == 200 and "result" in (d or {}), d)

    print(f"\n通过 {len(PASS)} / {len(PASS) + len(FAIL)}")
    if FAIL:
        print("失败项：" + ", ".join(FAIL))
        sys.exit(1)


if __name__ == "__main__":
    main()
