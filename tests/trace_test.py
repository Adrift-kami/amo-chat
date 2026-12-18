#!/usr/bin/env python3
"""v0.65 执行过程直播：
   POST /api/agent/trace 建/改一条「执行过程」消息（meta.trace）→ WS 广播 msg/patch
   → 权限（只能改自己的、要在房间里）→ 大小/形状校验 → 不进 /api/agent/context
   → GET /bridge/agent_bridge.py 托管 bridge 脚本（Standard 接入）"""
import hashlib
import json
import os
import sys
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from smoke_test import req, check, PASS, FAIL, BASE, WS  # noqa: E402

CODE_A = os.environ.get("CODE_A", "amo-t1")
CODE_B = os.environ.get("CODE_B", "amo-t2")


def main():
    suf = str(int(time.time()))[-4:]
    st, ra = req("/api/register", {"code": CODE_A, "username": "tralice" + suf, "password": "password123", "nickname": "爱丽丝"})
    check("注册 alice", st == 200, (st, ra))
    time.sleep(1.1)
    st, rb = req("/api/register", {"code": CODE_B, "username": "trbob" + suf, "password": "password123", "nickname": "鲍勃"})
    check("注册 bob", st == 200, (st, rb))
    ta, tb = ra["token"], rb["token"]
    ida, idb = ra["user"]["id"], rb["user"]["id"]
    req("/api/friends/request", {"user_id": idb}, token=ta)
    req("/api/friends/accept", {"user_id": ida}, token=tb)

    st, ag = req("/api/agents", {"nickname": "小墨" + suf}, token=ta)
    check("alice 建 agent", st == 200 and ag.get("token"), (st, ag))
    atok, aid = ag["token"], ag["id"]
    st, agb = req("/api/agents", {"nickname": "小鲍" + suf}, token=tb)
    btok, bid = agb["token"], agb["id"]

    st, grp = req("/api/rooms/group", {"name": "过程群", "members": [idb, aid]}, token=ta)
    check("建群", st == 200 and grp.get("room_id"), (st, grp))
    room = grp["room_id"]

    wa = WS(ta)
    wa.wait_for("hello")

    # 先让 bob 说一句，当 reply_to 用（这条 msg 广播要先从 WS 消费掉，免得后面接错）
    st, mb = req("/api/agent/send", {"room": room, "body": "帮我看看目录"}, token=atok)
    check("alice 的 agent 说了一句", st == 200 and mb.get("id"), (st, mb))
    trig = mb.get("id") or 0
    wa.wait_for("msg")
    # alice 的 agent 也发一条普通消息，后面验「普通消息不能当 trace 改」
    st, ma = req("/api/agent/send", {"room": room, "body": "普通一句"}, token=atok)
    check("alice 的 agent 说了一句", st == 200 and ma.get("id"), (st, ma))
    plain = ma.get("id") or 0
    wa.wait_for("msg")

    print("[1] 建 execute-trace 消息")
    tr = {"state": "run", "secs": 3, "steps": [
        {"k": "cmd", "c": "ls -la", "o": "a.txt\nb.txt", "r": 0},
        {"k": "say", "t": "我看看"},
    ]}
    st, r = req("/api/agent/trace", {"room": room, "reply_to": trig, "trace": tr}, token=atok)
    check("建执行过程 200 + id", st == 200 and r.get("id", 0) > 0, (st, r))
    tid = r.get("id")
    wm = wa.wait_for("msg")
    m = wm.get("m") or {}
    check("WS 收到 msg 且带 meta.trace", m.get("id") == tid and '"trace"' in (m.get("meta") or ""), wm)
    check("body 是「执行过程」", m.get("body") == "执行过程", m.get("body"))
    check("reply_to 指回来了", m.get("reply_to") == trig, (m.get("reply_to"), trig))
    check("origin=agent", m.get("origin") == "agent", m.get("origin"))

    print("[2] patch 更新")
    tr2 = dict(tr, state="ok", secs=9)
    st, r2 = req("/api/agent/trace", {"id": tid, "trace": tr2}, token=atok)
    check("patch 200", st == 200 and r2.get("id") == tid, (st, r2))
    wp = wa.wait_for("patch")
    pm = wp.get("m") or {}
    check("WS 收到 patch 且 state=ok", pm.get("id") == tid and '"ok"' in (pm.get("meta") or ""), wp)

    print("[3] 权限")
    st, _ = req("/api/agent/trace", {"room": room, "trace": tr})  # 没 token
    check("无 token 401", st == 401, st)
    st, _ = req("/api/agent/trace", {"room": room, "trace": tr}, token=ta)  # 人类 token
    check("人类 token 打不进来(401/403)", st in (401, 403), st)
    st, _ = req("/api/agent/trace", {"id": tid, "trace": tr}, token=btok)  # 别人的 agent 改
    check("别的 agent 改不改得了", st == 404, (st, _))
    st, _ = req("/api/agent/trace", {"id": tid, "trace": tr}, token=btok)
    check("别人的 trace 消息 404", st == 404, (st, _))
    st, _ = req("/api/agent/trace", {"id": plain, "trace": tr}, token=atok)
    check("自己发的普通消息也不能改成 trace", st == 400, (st, _))

    print("[4] 形状/大小")
    st, _ = req("/api/agent/trace", {"room": room}, token=atok)
    check("缺 trace 400", st == 400, st)
    st, _ = req("/api/agent/trace", {"room": room, "trace": [1, 2]}, token=atok)
    check("trace 非对象 400", st == 400, st)
    st, _ = req("/api/agent/trace", {"room": room, "trace": {"x": "a" * 12100}}, token=atok)
    check("trace 太大 400", st == 400, st)
    st, _ = req("/api/agent/trace", {"room": 999999, "trace": tr}, token=atok)
    check("不在的房间 403", st == 403, st)

    print("[5] 不进 agent 上下文（别的 AI 不该看见「执行过程」）")
    st, ctx = req(f"/api/agent/context?room={room}", token=atok)
    bodies = [x.get("body") for x in (ctx.get("messages") or [])]
    check("context 里有触发消息", "帮我看看目录" in bodies, bodies[:10])
    check("context 里没有执行过程", "执行过程" not in bodies, bodies[:10])

    print("[6] 托管 bridge 脚本")
    import urllib.request
    with urllib.request.urlopen(BASE + "/bridge/agent_bridge.py", timeout=15) as resp:
        b1 = resp.read()
        check("GET /bridge/agent_bridge.py 200", resp.status == 200, resp.status)
    here = os.path.dirname(os.path.abspath(__file__))
    ex = os.path.join(here, "..", "examples", "agent_bridge.py")
    h_ex = hashlib.md5(open(ex, "rb").read()).hexdigest()
    h_sv = hashlib.md5(b1).hexdigest()
    check("服务端吐的和 examples/agent_bridge.py 一致", h_ex == h_sv, "%s != %s" % (h_ex, h_sv))

    wa.s.close()
    print("\n%d passed, %d failed" % (len(PASS), len(FAIL)))
    if FAIL:
        print("FAILED:", FAIL)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
