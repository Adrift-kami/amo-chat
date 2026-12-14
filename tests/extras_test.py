#!/usr/bin/env python3
"""v0.60 杂项：定时活 routines / AI 记忆本 agent_notes / around 定位 / 搜索过滤器 / 电脑上下线提示 / bridge [[REMEMBER]]"""
import json
import os
import sqlite3
import sys
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from smoke_test import WS, req, check, PASS, FAIL, BASE  # noqa: E402

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "examples"))
CODE_A = os.environ.get("CODE_A", "amo-t1")
CODE_B = os.environ.get("CODE_B", "amo-t2")
DB_PATH = os.environ.get("AMO_DB", "")


def recv_until(ws, pred, timeout=8):
    end = time.time() + timeout
    while time.time() < end:
        try:
            m = ws.recv(max(0.4, end - time.time()))
        except Exception:
            break
        if m and pred(m):
            return m
    return None


def main():
    suf = str(int(time.time()))[-4:]
    st, ra = req("/api/register", {"code": CODE_A, "username": "exalice" + suf, "password": "password123", "nickname": "爱丽丝"})
    check("注册 alice", st == 200, (st, ra))
    time.sleep(1.1)
    st, rb = req("/api/register", {"code": CODE_B, "username": "exbob" + suf, "password": "password123", "nickname": "鲍勃"})
    check("注册 bob", st == 200, (st, rb))
    ta, tb = ra["token"], rb["token"]
    ida, idb = ra["user"]["id"], rb["user"]["id"]
    req("/api/friends/request", {"user_id": idb}, token=ta)
    req("/api/friends/accept", {"user_id": ida}, token=tb)
    st, ag = req("/api/agents", {"nickname": "小墨" + suf}, token=ta)
    atok, aid = ag["token"], ag["id"]
    st, grp = req("/api/rooms/group", {"name": "杂项群" + suf, "members": [idb, aid]}, token=ta)
    room = grp["room_id"]
    st, grp2 = req("/api/rooms/group", {"name": "别的群" + suf, "members": [idb]}, token=tb)
    room2 = grp2["room_id"]

    # 消息：一条文本、一条语音、一条图片（用假 png 头，服务端按内容嗅探）
    wsa = WS(ta)
    wsa.send({"t": "ready"})
    time.sleep(0.3)
    wsa.send({"t": "send", "room": room, "kind": "text", "body": "今天日程 alpha 开会", "temp": "t-alpha"})
    m1 = recv_until(wsa, lambda x: x.get("t") == "msg" and x["m"].get("temp") == "t-alpha")
    wsa.send({"t": "send", "room": room, "kind": "voice", "body": "/uploads/202612/x.webm", "temp": "t-voice", "duration": 1000, "wave": "[1,2,3]"})
    m2 = recv_until(wsa, lambda x: x.get("t") == "msg" and x["m"].get("temp") == "t-voice")
    check("发文本/语音", bool(m1 and m2), (bool(m1), bool(m2)))
    mid1 = m1["m"]["id"] if m1 else 0
    mid2 = m2["m"]["id"] if m2 else 0

    print("[1] 搜索过滤器 from:/in:/has:")
    st, r = req("/api/search?q=" + urllib_quote("from:爱丽丝 alpha"), token=ta)
    hits = r.get("hits") or []
    check("from:爱丽丝 alpha → 命中文本", st == 200 and any(h["id"] == mid1 for h in hits) and all("爱丽丝" in h["nick"] for h in hits), (st, len(hits)))
    st, r = req("/api/search?q=" + urllib_quote("has:voice"), token=ta)
    check("has:voice → 命中语音", any(h["id"] == mid2 for h in r.get("hits") or []), r)
    st, r = req("/api/search?q=" + urllib_quote("has:voice"), token=tb)
    check("bob 也能搜到（同群）", any(h["id"] == mid2 for h in r.get("hits") or []), len(r.get("hits") or []))
    st, r = req("/api/search?q=" + urllib_quote("in:别"), token=ta)
    check("in: 别的群 → alice 不在那群所以搜不到", not any(h["id"] for h in r.get("hits") or [] if h["room"] == room2), r.get("hits"))
    st, r = req("/api/search?q=" + urllib_quote("in:别的群"), token=tb)
    check("bob in:别的群 能搜", st == 200, st)
    st, r = req("/api/search?q=" + urllib_quote("has:exe"), token=ta)
    check("has: 不支持的值 400", st == 400, (st, r))
    st, r = req("/api/search?q=" + urllib_quote("from:爱丽丝"), token=ta)
    check("只有 from: 没关键词也能搜", st == 200 and any(h["id"] == mid1 for h in r.get("hits") or []), (st, len(r.get("hits") or [])))
    st, r = req("/api/search?q=" + urllib_quote("from:鲍勃 alpha"), token=ta)
    check("from:鲍勃 alpha → 不命中 alice 的", not any(h["id"] == mid1 for h in r.get("hits") or []), r.get("hits"))

    print("[2] around 定位")
    st, r = req("/api/messages?room=%d&around=%d" % (room, mid1), token=tb)
    ids = [x["id"] for x in (r.get("messages") or [])]
    check("around 含目标本身且按 id 升序", st == 200 and mid1 in ids and ids == sorted(ids), (st, ids))
    st, r = req("/api/messages?room=%d&around=%d" % (room2, mid1), token=ta)
    check("around 别的房间的消息 404（alice 不在 room2）", st == 403 or st == 404, (st, r))

    print("[3] 定时活 routines")
    st, r = req("/api/routines", {"room_id": room, "prompt": "@小墨 早上给我发今天的重点", "sched_kind": "daily", "sched_time": "08:00"}, token=ta)
    check("建每天 08:00", st == 200 and r.get("id"), (st, r))
    rid = r.get("id")
    st, r = req("/api/routines", {"room_id": room, "prompt": "@小墨 隔一会儿看看", "sched_kind": "every", "sched_min": 30}, token=ta)
    check("建每 30 分钟", st == 200 and r.get("id"), (st, r))
    rid2 = r.get("id")
    st, r = req("/api/routines", {"room_id": room, "prompt": "x", "sched_kind": "daily", "sched_time": "8:00"}, token=ta)
    check("时间格式错 400", st == 400, (st, r))
    st, r = req("/api/routines", {"room_id": room, "prompt": "", "sched_kind": "daily", "sched_time": "08:00"}, token=ta)
    check("空 prompt 400", st == 400, (st, r))
    st, r = req("/api/routines", {"room_id": room2, "prompt": "x", "sched_kind": "every", "sched_min": 10}, token=ta)
    check("不在的房间 403", st == 403, (st, r))
    st, r = req("/api/routines", {"room_id": room, "prompt": "x", "sched_kind": "every", "sched_min": 0}, token=ta)
    check("间隔 0 400", st == 400, (st, r))
    st, r = req("/api/routines", token=ta)
    lst = r.get("routines") or []
    one = [x for x in lst if x["id"] == rid]
    check("列表带 next_at>now、room_name、enabled", bool(one) and one[0]["next_at"] > time.time() and one[0]["room_name"].startswith("杂项群") and one[0]["enabled"] is True, one)
    st, r = req("/api/routines", {"id": rid, "room_id": room, "prompt": "@小墨 早上给我发今天的重点", "sched_kind": "daily", "sched_time": "08:00", "enabled": False}, token=ta)
    st, r = req("/api/routines", token=ta)
    one = [x for x in r.get("routines") or [] if x["id"] == rid][0]
    check("暂停后 enabled=false、next_at=0", one["enabled"] is False and one["next_at"] == 0, one)
    st, r = req("/api/routines", {"id": rid, "room_id": room, "prompt": "@小墨 早上给我发今天的重点", "sched_kind": "daily", "sched_time": "09:00"}, token=ta)
    st, r = req("/api/routines", token=ta)
    one = [x for x in r.get("routines") or [] if x["id"] == rid][0]
    check("改时间但没传 enabled → 仍然暂停（不偷偷开回来）", one["enabled"] is False and one["next_at"] == 0, one)
    st, r = req("/api/routines/delete", {"id": rid}, token=tb)
    check("别人删不了 404", st == 404, (st, r))
    st, r = req("/api/routines/delete", {"id": rid}, token=ta)
    check("自己删掉", st == 200 and r.get("ok"), (st, r))
    st, r = req("/api/routines", token=tb)
    check("bob 看不到 alice 的", all(x["id"] != rid2 for x in r.get("routines") or []), r.get("routines"))

    if DB_PATH and os.path.exists(DB_PATH):
        print("[4] 到点真的发（直接改 DB 把 next_at 拨到过去，等轮询）")
        con = sqlite3.connect(DB_PATH, timeout=5)
        con.execute("UPDATE routines SET next_at=? WHERE id=?", (int(time.time()) - 5, rid2))
        con.commit()
        con.close()
        got = recv_until(wsa, lambda x: x.get("t") == "msg" and x["m"].get("body") == "@小墨 隔一会儿看看", timeout=25)
        check("到点发出消息（origin=routine、发送者是 alice）", bool(got) and got["m"].get("origin") == "routine" and got["m"].get("user") == ida, got["m"] if got else None)
        st, r = req("/api/routines", token=ta)
        one = [x for x in r.get("routines") or [] if x["id"] == rid2][0]
        check("last_run 记上了、next_at 推后了", one["last_run"] > 0 and one["next_at"] > time.time(), one)
        req("/api/routines/delete", {"id": rid2}, token=ta)
    else:
        print("  (AMO_DB 没给，跳到点发送测试跳过)")

    print("[5] AI 记忆本")
    st, r = req("/api/agent/notes", token=atok)
    check("初始笔记为空", st == 200 and r.get("notes") == "", r)
    st, r = req("/api/agent/notes", {"text": "主人喜欢直接一点，别绕弯", "mode": "append"}, token=atok)
    check("append 第 1 条", st == 200 and r["notes"].startswith("- 主人喜欢直接一点"), r)
    st, r = req("/api/agent/notes", {"text": "不要在群里刷屏", "mode": "append"}, token=atok)
    check("append 第 2 条 → 两行", r["notes"].count("\n") == 1 and "刷屏" in r["notes"], r)
    st, r = req("/api/agent/notes", {"text": "   ", "mode": "append"}, token=atok)
    check("空文本 400", st == 400, (st, r))
    st, ctx = req("/api/agent/context?room=%d&limit=5" % room, token=atok)
    hint = ctx.get("prompt_hint") or ""
    check("prompt_hint 带上笔记 + [[REMEMBER]] 提示", "你自己记下的笔记" in hint and "不要在群里刷屏" in hint and "[[REMEMBER]]" in hint, hint[-260:])
    st, r = req("/api/agent/notes", token=tb)
    check("真人 token 不能调 401", st == 401, st)
    st, ags = req("/api/agents", token=ta)
    mine = [x for x in ags.get("agents") or [] if x["id"] == aid]
    check("/api/agents 列表带 notes", bool(mine) and "不要在群里刷屏" in (mine[0].get("notes") or ""), mine[0].get("notes") if mine else None)
    st, r = req("/api/agents/notes", {"user_id": aid, "notes": "主人手改的笔记"}, token=ta)
    check("主人改笔记", st == 200 and r.get("notes") == "主人手改的笔记", (st, r))
    st, r = req("/api/agents/notes", {"user_id": aid, "notes": "想改"}, token=tb)
    check("别人改不了这个 AI 的笔记 404", st == 404, (st, r))
    st, r = req("/api/agent/notes", {"text": "x" * 600, "mode": "append"}, token=atok)
    check("单条 >500 字 400", st == 400, (st, r))
    # 塞很多条：总数不超过 4000 字，最老的被丢
    req("/api/agents/notes", {"user_id": aid, "notes": ""}, token=ta)
    for i in range(30):
        req("/api/agent/notes", {"text": ("第%d条笔记 " % i) + "内容" * 80, "mode": "append"}, token=atok)
    st, r = req("/api/agent/notes", token=atok)
    notes = r.get("notes") or ""
    check("笔记总数 ≤ 4000 字 且 留最新丢最老", len(notes) <= 4000 and "第29条" in notes and "第0条" not in notes, (len(notes), notes[:40]))
    req("/api/agents/notes", {"user_id": aid, "notes": ""}, token=ta)
    st, r = req("/api/agent/notes", token=atok)
    check("清空笔记", r.get("notes") == "", r)

    print("[6] bridge [[REMEMBER]] 解析")
    try:
        import agent_bridge as ab
        fake = ab.Agent.__new__(ab.Agent)
        fake.name, fake.base, fake.token, fake.log = "小墨", BASE, atok, (lambda *a: None)
        ans = "好的，记住了。\n[[REMEMBER]] 主人周四晚上有考试\n明天见"
        out = fake._take_remember(ans)
        check("[[REMEMBER]] 行从回答里抠掉", "[[REMEMBER]]" not in out and "好的，记住了。" in out and "明天见" in out, out)
        st, r = req("/api/agent/notes", token=atok)
        check("笔记里出现了那一刻记下的", "周四晚上有考试" in (r.get("notes") or ""), r.get("notes"))
        out2 = fake._take_remember("[[REMEMBER]] 只有这一行")
        check("只有 REMEMBER 行 → 回一句「（记下了）」", out2 == "（记下了）", out2)
        st, r0 = req("/api/agent/notes", token=atok)
        out3 = fake._take_remember("前一句\n[[REMEMBER]]\n下一行不是笔记")
        st, r1 = req("/api/agent/notes", token=atok)
        check("裸标记不吞下一行、不改笔记", "下一行不是笔记" in out3 and (r1.get("notes") or "") == (r0.get("notes") or ""), out3)
    except Exception as e:
        check("bridge _take_remember 测试异常：%s" % e, False, None)

    print("[7] 电脑上线/下线提示（server 去过抖；这里只验离线 15 秒后的提示）")
    if DB_PATH and os.path.exists(DB_PATH):
        st, p = req("/api/machines/pairing", {"name": "测试机"}, token=ta)
        st, pr = req("/api/machines/pair", {"code": p["code"], "dir": "D:/tmp", "host": "h"})
        mtoken, mid_ = pr.get("token"), pr.get("machine_id")
        check("配对一台机器", bool(mtoken), pr)
        import base64, socket, struct
        s_ = socket.create_connection(("127.0.0.1", 9556), timeout=10)
        key = base64.b64encode(os.urandom(16)).decode()
        s_.sendall(("GET /api/machines/connect HTTP/1.1\r\nHost: 127.0.0.1:9556\r\nUpgrade: websocket\r\n"
                    "Connection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n" % key).encode())
        buf = b""
        while b"\r\n\r\n" not in buf:
            buf += s_.recv(4096)
        payload = json.dumps({"t": "hello", "token": mtoken}).encode()
        mask = os.urandom(4)
        s_.sendall(bytes([0x81, 0x80 | len(payload)]) + mask + bytes(b ^ mask[i % 4] for i, b in enumerate(payload)))
        # 先断开（等服务端处理完断开时写 last_seen），再把 last_seen 拨到 5 分钟前
        # （模拟「真的断了很久才回来」），再连上应收到上线提示
        s_.close()
        time.sleep(1.2)
        con = sqlite3.connect(DB_PATH, timeout=5)
        con.execute("UPDATE machines SET last_seen=? WHERE id=?", (int(time.time()) - 300, mid_))
        con.commit(); con.close()
        s_ = socket.create_connection(("127.0.0.1", 9556), timeout=10)
        key = base64.b64encode(os.urandom(16)).decode()
        s_.sendall(("GET /api/machines/connect HTTP/1.1\r\nHost: 127.0.0.1:9556\r\nUpgrade: websocket\r\n"
                    "Connection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n" % key).encode())
        buf = b""
        while b"\r\n\r\n" not in buf:
            buf += s_.recv(4096)
        payload = json.dumps({"t": "hello", "token": mtoken}).encode()
        mask = os.urandom(4)
        s_.sendall(bytes([0x81, 0x80 | len(payload)]) + mask + bytes(b ^ mask[i % 4] for i, b in enumerate(payload)))
        got_on = recv_until(wsa, lambda x: x.get("t") == "machine_notice" and x.get("online") is True, timeout=8)
        check("离线超过 2 分钟后重连 → 收到「电脑上线了」提示", bool(got_on) and got_on.get("name") == "测试机", got_on)
        time.sleep(0.8)
        s_.close()
        got = recv_until(wsa, lambda x: x.get("t") == "machine_notice" and x.get("online") is False, timeout=25)
        check("离线 15 秒后收到「电脑离线了」提示", bool(got) and got.get("name") == "测试机", got)
        req("/api/machines/delete", {"id": mid_}, token=ta)
    else:
        print("  (AMO_DB 没给，机器提示测试跳过)")

    wsa.s.close()
    print("\n结果：通过 %d / %d" % (len(PASS), len(PASS) + len(FAIL)))
    sys.exit(0 if not FAIL else 1)


def urllib_quote(s):
    import urllib.parse
    return urllib.parse.quote(s)


if __name__ == "__main__":
    main()
