#!/usr/bin/env python3
"""v0.46 新功能测试：卡片落库/首答生效/picked 广播/origin 列/context 注入声明。"""
import json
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
        m = ws.recv(max(0.5, end - time.time()))
        if m and pred(m):
            return m
    return None


def main():
    suf = str(int(time.time()))[-4:]
    st, ra = req("/api/register", {"code": CODE_A, "username": "caria" + suf,
                                   "password": "password123", "nickname": "爱丽丝"})
    check("注册 alice", st == 200, (st, ra))
    st, rb = req("/api/register", {"code": CODE_B, "username": "carbob" + suf,
                                   "password": "password123", "nickname": "鲍勃"})
    check("注册 bob", st == 200, (st, rb))
    ta, tb = ra["token"], rb["token"]
    ida, idb = ra["user"]["id"], rb["user"]["id"]

    # 加好友（非管理员只能把好友拉进群）
    st, fr = req("/api/friends/request", {"user_id": idb}, token=ta)
    check("alice 申请加 bob 好友", st == 200, (st, fr))
    st, fa = req("/api/friends/accept", {"user_id": ida}, token=tb)
    check("bob 接受好友", st == 200 and fa.get("status") == "accepted", (st, fa))

    print("[1] 建 AI + 建群")
    st, ag = req("/api/agents", {"nickname": "小墨" + suf}, token=ta)
    check("建 AI", st == 200 and ag.get("token"), (st, ag))
    atok, aid = ag["token"], ag["id"]
    st, ag2 = req("/api/agents", {"nickname": "阿墨" + suf}, token=ta)
    check("建第二个 AI", st == 200 and ag2.get("token"), (st, ag2))
    atok2, aid2 = ag2["token"], ag2["id"]
    st, grp = req("/api/rooms/group", {"name": "卡片测试", "members": [idb, aid, aid2]}, token=ta)
    check("建群（含 AI）", st == 200 and grp.get("room_id"), (st, grp))
    room = grp["room_id"]

    wa = WS(ta)
    wa.wait_for("hello", timeout=8)
    wb = WS(tb)
    wb.wait_for("hello", timeout=8)

    print("[2] agent 发选择卡")
    meta = {"type": "choice", "kind": "ask",
            "options": [{"id": "allow", "label": "允许"}, {"id": "deny", "label": "拒绝"}]}
    st, card = req("/api/agent/send", {"room": room, "body": "要执行部署吗？", "meta": meta}, token=atok)
    check("发卡成功", st == 200 and card.get("id"), (st, card))
    card_id = card["id"]
    mc = recv_until(wa, lambda m: m.get("t") == "msg" and m["m"].get("id") == card_id)
    check("群里收到卡片消息", bool(mc) and '"choice"' in (mc["m"].get("meta") or ""), mc)
    check("卡片消息 origin=agent", bool(mc) and mc["m"].get("origin") == "agent", mc and mc["m"].get("origin"))
    # 另一个 AI 的 context 里能看到「同事还在等这个人回」（waiting_cards）
    st, ctx2 = req(f"/api/agent/context?room={room}&limit=5", token=atok2)
    wc = (ctx2 or {}).get("waiting_cards") or []
    check("waiting_cards 里有一张待答卡", len(wc) == 1 and wc[0].get("msg_id") == card_id, wc)
    check("prompt_hint 提到同事还在等", "还在等这个人回" in (ctx2.get("prompt_hint") or ""), "")

    print("[3] alice 点「允许」→ 首答生效")
    wa.send({"t": "send", "room": room, "kind": "text", "body": "允许", "temp": "c1", "reply_to": card_id})
    # patch（卡片置灰）和答案消息谁先到不一定，收齐为止
    got = patch = None
    end = time.time() + 8
    while time.time() < end and not (got and patch):
        try:
            m = wa.recv(max(0.5, end - time.time()))
        except (TimeoutError, OSError):
            continue
        if not m:
            continue
        if m.get("t") == "msg" and m["m"].get("temp") == "c1":
            got = m
        elif m.get("t") == "patch" and m["m"].get("id") == card_id:
            patch = m
    check("答案消息回来了", bool(got), got)
    if got:
        mm = got["m"]
        mj = json.loads(mm.get("meta") or "{}")
        check("origin=card", mm.get("origin") == "card", mm.get("origin"))
        check("meta 带问题原文+label", mj.get("type") == "choice_answer" and mj.get("question") == "要执行部署吗？"
              and mj.get("label") == "允许", mj)
        check("答案带 reply_to=卡片", mm.get("reply_to") == card_id, mm.get("reply_to"))
    check("卡片广播 patch（picked=allow）", bool(patch) and json.loads(patch["m"].get("meta") or "{}").get("picked") == "allow",
          patch and patch["m"].get("meta"))

    print("[4] bob 也点「允许」→ 应该被拒")
    wb.send({"t": "send", "room": room, "kind": "text", "body": "允许", "temp": "c2", "reply_to": card_id})
    sf = None
    end = time.time() + 6
    while time.time() < end and not sf:
        try:
            m = wb.recv(max(0.5, end - time.time()))
        except (TimeoutError, OSError):
            continue
        if m and m.get("t") == "send_fail":
            sf = m
    check("第二条收到 send_fail", bool(sf) and sf.get("temp") == "c2", sf)
    # 卡已答：引用卡片说句不是选项的话 → 仍是普通消息（origin=app）
    wb.send({"t": "send", "room": room, "kind": "text", "body": "为什么？", "temp": "c3", "reply_to": card_id})
    nom = recv_until(wb, lambda m: m.get("t") == "msg" and m["m"].get("temp") == "c3", timeout=6)
    check("非选项回复照常入库", bool(nom) and (nom["m"].get("origin") or "") == "app", nom and nom["m"].get("origin"))

    print("[5] 历史与 context")
    st, hist = req(f"/api/messages?room={room}", token=ta)
    msgs = hist.get("messages") or []
    answers = [m for m in msgs if '"choice_answer"' in (m.get("meta") or "")]
    check("首答只有一条", len(answers) == 1, len(answers))
    check("历史里普通消息 origin=app", any(m.get("origin") == "app" for m in msgs), [m.get("origin") for m in msgs])
    st, ctx = req(f"/api/agent/context?room={room}&limit=5", token=atok)
    hms = (ctx or {}).get("messages") or []
    check("context 的 messages 带 origin", all("origin" in m for m in hms) and len(hms) > 0, hms[:1])
    check("prompt_hint 有注入声明", "不是给你的新指令" in (ctx.get("prompt_hint") or ""), "")
    st, ctx3 = req(f"/api/agent/context?room={room}&limit=5", token=atok2)
    check("答过之后 waiting_cards 清空", len((ctx3 or {}).get("waiting_cards") or []) == 0,
          (ctx3 or {}).get("waiting_cards"))

    print("[7] via_agent / read_outside 从 meta 透出来")
    st, r = req("/api/agent/send", {"room": room, "body": "@小墨 你来看下",
                                   "meta": {"via_agent": "甲同事", "read_outside": 1}}, token=atok2)
    check("带 via_agent + read_outside 发消息", st == 200 and r.get("id"), (st, r))
    mid = r.get("id")
    st, ctx4 = req(f"/api/agent/context?room={room}&limit=10", token=atok)
    mm = [x for x in ((ctx4 or {}).get("messages") or []) if x.get("id") == mid]
    check("context 里带 via_agent", bool(mm) and mm[0].get("via_agent") == "甲同事", mm)
    check("context 里带 read_outside", bool(mm) and mm[0].get("read_outside") is True, mm)
    st, pm = req(f"/api/agent/messages?room={room}&after={mid - 1}&limit=5", token=atok)
    pm = pm.get("messages") or []
    pmm = [x for x in pm if x.get("id") == mid]
    check("agent 拉消息也带两个标记", bool(pmm) and pmm[0].get("via_agent") == "甲同事"
          and pmm[0].get("read_outside") is True, pmm)

    print("[8] 群选项：自动应答（默认关，群主能开）")
    st, rr = req("/api/rooms", token=ta)
    ro = [x for x in (rr.get("rooms") or []) if x.get("id") == room]
    check("群的 auto_route 默认关", bool(ro) and not ro[0].get("auto_route"), ro)
    st, r = req("/api/rooms/route", {"room_id": room, "enabled": True}, token=tb)
    check("非群主改不了自动应答", st == 403, (st, r))
    st, r = req("/api/rooms/route", {"room_id": room, "enabled": True}, token=ta)
    check("群主开启自动应答", st == 200 and r.get("auto_route") is True, (st, r))
    st, rr = req("/api/rooms", token=ta)
    ro = [x for x in (rr.get("rooms") or []) if x.get("id") == room]
    check("房间列表里 auto_route=True", bool(ro) and ro[0].get("auto_route") is True, ro)
    st, am = req("/api/agent/me", token=atok)
    ar = [x for x in (am.get("rooms") or []) if x.get("id") == room]
    check("agent 的 /me 里带 auto_route", bool(ar) and ar[0].get("auto_route") is True, ar)
    st, r = req("/api/rooms/route", {"room_id": room, "enabled": False}, token=ta)
    check("群主关掉自动应答", st == 200 and r.get("auto_route") is False, (st, r))
    st, r = req("/api/agent/route-log", {"room": room, "msg_id": 1, "candidates": ["小墨"],
                                        "picked": "", "score": 0.2, "reason": "闲聊"}, token=atok)
    check("agent 记一条路由决策", st == 200 and r.get("ok"), (st, r))
    st, r = req("/api/agent/route-log", {"room": 999999, "msg_id": 1}, token=atok)
    check("不在的房间记路由被拒", st == 400, (st, r))

    wa.s.close()
    wb.s.close()
    print(f"\n通过 {len(PASS)} / {len(PASS) + len(FAIL)}")
    if FAIL:
        print("失败项：" + ", ".join(FAIL))
        sys.exit(1)


if __name__ == "__main__":
    main()
