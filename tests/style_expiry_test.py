#!/usr/bin/env python3
"""v0.54：卡片过期（meta.expires_at + 倒计时 + 过期不收答案）+ AI 回复风格（simple/technical）。"""
import os
import sys
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from smoke_test import WS, req, check, PASS, FAIL, BASE  # noqa: E402

CODE_A = os.environ.get("CODE_A", "amo-t1")
CODE_B = os.environ.get("CODE_B", "amo-t2")


def recv_until(ws, pred, timeout=6):
    end = time.time() + timeout
    while time.time() < end:
        try:
            m = ws.recv(max(0.5, end - time.time()))
        except Exception:
            break
        if m and pred(m):
            return m
    return None


def main():
    suf = str(int(time.time()))[-4:]
    st, ra = req("/api/register", {"code": CODE_A, "username": "sxalice" + suf,
                                   "password": "password123", "nickname": "爱丽丝"})
    check("注册 alice", st == 200, (st, ra))
    time.sleep(1.1)
    st, rb = req("/api/register", {"code": CODE_B, "username": "sxbob" + suf,
                                   "password": "password123", "nickname": "鲍勃"})
    check("注册 bob", st == 200, (st, rb))
    ta, tb = ra["token"], rb["token"]
    ida, idb = ra["user"]["id"], rb["user"]["id"]

    print("[1] AI 回复风格（simple / technical）")
    st, me = req("/api/me", token=ta)
    check("/api/me 带 agent_style，默认 simple", st == 200 and me.get("agent_style") == "simple", me.get("agent_style"))
    st, r = req("/api/style", {"agent_style": "technical"}, token=ta)
    check("切成 technical", st == 200 and r.get("agent_style") == "technical", (st, r))
    st, me = req("/api/me", token=ta)
    check("/api/me 读回来是 technical", me.get("agent_style") == "technical", me.get("agent_style"))
    st, r = req("/api/style", {"agent_style": "花里胡哨"}, token=ta)
    check("非法值被拒 400", st == 400, (st, r))
    st, r = req("/api/style", {"agent_style": "technical"})
    check("未登录不能改 401", st == 401, st)

    # 建 AI + 建群（拉 bob 进群）
    st, ag = req("/api/agents", {"nickname": "小墨" + suf}, token=ta)
    check("建 AI", st == 200 and ag.get("token"), (st, ag))
    atok, aid = ag["token"], ag["id"]
    st, fr = req("/api/friends/request", {"user_id": idb}, token=ta)
    req("/api/friends/accept", {"user_id": ida}, token=tb)
    st, grp = req("/api/rooms/group", {"name": "风格群", "members": [idb, aid]}, token=ta)
    check("建群", st == 200 and grp.get("room_id"), (st, grp))
    room = grp["room_id"]
    # 第二个 AI 用来看 waiting_cards（得在发卡之前入群，否则 join_msg 边界把它挡掉）
    st, ag2 = req("/api/agents", {"nickname": "阿墨" + suf}, token=ta)
    atok2 = ag2["token"]
    req("/api/rooms/members", {"room_id": room, "users": [ag2["id"]]}, token=ta)

    st, ctx = req(f"/api/agent/context?room={room}&limit=5", token=atok)
    hint = ctx.get("prompt_hint") or ""
    check("technical 的人在群里 → hint 带回答偏好", "回答偏好" in hint and "爱丽丝" in hint, hint[-160:])
    st, r = req("/api/style", {"agent_style": "simple"}, token=ta)
    st, ctx = req(f"/api/agent/context?room={room}&limit=5", token=atok)
    hint = ctx.get("prompt_hint") or ""
    check("切回 simple → hint 里没有回答偏好", "回答偏好" not in hint, "")
    # 群选项：就算不是 technical 的人，也不该出现别人的名字
    req("/api/style", {"agent_style": "technical"}, token=tb)   # bob 是 technical
    st, ctx = req(f"/api/agent/context?room={room}&limit=5", token=atok)
    hint = ctx.get("prompt_hint") or ""
    check("只有 technical 的成员被点名", "回答偏好" in hint and "鲍勃" in hint and "爱丽丝" not in hint.split("回答偏好")[-1].split("想看")[0], "")
    req("/api/style", {"agent_style": "simple"}, token=tb)

    print("[2] 卡片过期")
    now = int(time.time())
    meta_bad = {"type": "choice", "kind": "ask", "expires_at": now - 10,
                "options": [{"id": "ok", "label": "好的"}]}
    st, r = req("/api/agent/send", {"room": room, "body": "过去的过期时间", "meta": meta_bad}, token=atok)
    check("expires_at 在过去被拒 400", st == 400 and "expires_at" in (r.get("error") or ""), (st, r))
    meta_far = {"type": "choice", "kind": "ask", "expires_at": now + 8 * 86400,
                "options": [{"id": "ok", "label": "好的"}]}
    st, r = req("/api/agent/send", {"room": room, "body": "太远的过期时间", "meta": meta_far}, token=atok)
    check("expires_at 超过 7 天被拒", st == 400, (st, r))
    meta_str = {"type": "choice", "kind": "ask", "expires_at": "明天",
                "options": [{"id": "ok", "label": "好的"}]}
    st, r = req("/api/agent/send", {"room": room, "body": "非数字的过期时间", "meta": meta_str}, token=atok)
    check("expires_at 非数字被拒", st == 400, (st, r))
    meta_flt = {"type": "choice", "kind": "ask", "expires_at": now + 3600.5,
                "options": [{"id": "ok", "label": "好的"}]}
    st, r = req("/api/agent/send", {"room": room, "body": "小数的过期时间", "meta": meta_flt}, token=atok)
    check("expires_at 带小数被拒", st == 400 and "整数" in (r.get("error") or ""), (st, r))

    meta_ok = {"type": "choice", "kind": "ask", "expires_at": now + 3600,
               "options": [{"id": "go", "label": "继续"}]}
    st, card1 = req("/api/agent/send", {"room": room, "body": "一小时后过期", "meta": meta_ok}, token=atok)
    check("带 expires_at 的卡能发", st == 200 and card1.get("id"), (st, card1))
    st, msgs = req(f"/api/messages?room={room}&limit=5", token=ta)
    c1 = next((m for m in (msgs.get("messages") or []) if m.get("id") == card1.get("id")), None)
    check("消息 meta 里留了 expires_at", bool(c1) and '"expires_at"' in (c1.get("meta") or ""), c1 and c1.get("meta"))

    wa = WS(ta)
    wa.wait_for("hello")
    wa.send({"t": "send", "room": room, "kind": "text", "body": "继续", "temp": "e1",
             "reply_to": card1["id"]})
    got = recv_until(wa, lambda m: (m.get("t") == "msg" and m["m"].get("temp") == "e1")
                                   or (m.get("t") == "send_fail" and m.get("temp") == "e1"))
    check("没过期的卡照常能答", bool(got) and got.get("t") == "msg", got)

    # 快过期的卡：2 秒后过期 → 等 3 秒再答，应被拒；且 waiting_cards 里也不再列它
    meta_exp = {"type": "choice", "kind": "ask", "expires_at": int(time.time()) + 2,
                "options": [{"id": "yes", "label": "可以"}]}
    st, card2 = req("/api/agent/send", {"room": room, "body": "马上过期", "meta": meta_exp}, token=atok)
    check("快过期的卡发出去", st == 200 and card2.get("id"), (st, card2))
    st, ctx0 = req(f"/api/agent/context?room={room}&limit=5", token=atok2)
    wc0 = [x.get("msg_id") for x in (ctx0.get("waiting_cards") or [])]
    check("没过期时 waiting_cards 里有它", card2["id"] in wc0, wc0)
    time.sleep(3.2)
    st, ctx1 = req(f"/api/agent/context?room={room}&limit=5", token=atok2)
    wc1 = [x.get("msg_id") for x in (ctx1.get("waiting_cards") or [])]
    check("过期后 waiting_cards 不再列它", card2["id"] not in wc1, wc1)
    wa.send({"t": "send", "room": room, "kind": "text", "body": "可以", "temp": "e2",
             "reply_to": card2["id"]})
    got = recv_until(wa, lambda m: (m.get("t") == "send_fail" and m.get("temp") == "e2")
                                   or (m.get("t") == "msg" and m["m"].get("temp") == "e2"))
    check("过期卡答不上：收到 send_fail「过期」", bool(got) and got.get("t") == "send_fail"
          and "过期" in (got.get("msg") or ""), got)
    st, msgs = req(f"/api/messages?room={room}&limit=10", token=ta)
    check("过期卡的答案没有落库", not any(m.get("body") == "可以" for m in (msgs.get("messages") or [])), "")

    wa.s.close()
    print(f"\n通过 {len(PASS)} / {len(PASS) + len(FAIL)}")
    if FAIL:
        print("失败项：" + ", ".join(FAIL))
        sys.exit(1)


if __name__ == "__main__":
    main()
