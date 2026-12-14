#!/usr/bin/env python3
"""v0.52 群设置测试（照 tailchat 群组详情 + agentes 频道详情）：
群名称/群描述、群管理员、仅群主可改设置、慢速模式、移出成员。"""
import os
import sys
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from smoke_test import WS, req, check, PASS, FAIL, BASE  # noqa: E402

CODE_A = os.environ.get("CODE_A", "amo-t1")
CODE_B = os.environ.get("CODE_B", "amo-t2")
CODE_C = os.environ.get("CODE_C", "amo-t3")


def room_of(token, room_id):
    st, r = req("/api/rooms", token=token)
    for x in (r.get("rooms") or []):
        if x.get("id") == room_id:
            return x
    return None


def drain(ws, timeout=1.2):
    """把已到的事件读掉（不关心内容）"""
    out = []
    end = time.time() + timeout
    while time.time() < end:
        try:
            m = ws.recv(max(0.2, end - time.time()))
        except Exception:
            break
        if m:
            out.append(m)
    return out


def main():
    suf = str(int(time.time()))[-4:]
    users = {}
    for key, code, nick in (("a", CODE_A, "群主"), ("b", CODE_B, "群管"), ("c", CODE_C, "路人")):
        st, r = req("/api/register", {"code": code, "username": "gs" + key + suf,
                                      "password": "password123", "nickname": nick})
        check(f"注册 {key}", st == 200, (st, r))
        if st != 200:
            if st == 429:
                time.sleep(5)
                st, r = req("/api/register", {"code": code, "username": "gs" + key + suf,
                                              "password": "password123", "nickname": nick})
                check(f"注册 {key}（重试）", st == 200, (st, r))
        users[key] = r
        time.sleep(1.1)
    ta, tb, tc = users["a"]["token"], users["b"]["token"], users["c"]["token"]
    ia, ib, ic = users["a"]["user"]["id"], users["b"]["user"]["id"], users["c"]["user"]["id"]

    for u, v, tid, tv in ((ia, ib, ta, tb), (ia, ic, ta, tc)):
        st, _ = req("/api/friends/request", {"user_id": v}, token=tid)
        st, _ = req("/api/friends/accept", {"user_id": u}, token=tv)

    st, ag = req("/api/agents", {"nickname": "小墨" + suf}, token=ta)
    aid = ag["id"]
    st, grp = req("/api/rooms/group", {"name": "设置测试群", "members": [ib, ic, aid]}, token=ta)
    check("建群", st == 200 and grp.get("room_id"), (st, grp))
    room = grp["room_id"]

    wa = WS(ta); wa.wait_for("hello")
    wb = WS(tb); wb.wait_for("hello")
    wc = WS(tc); wc.wait_for("hello")
    drain(wa); drain(wb); drain(wc)

    print("[1] 群名称 / 群描述")
    r = room_of(ta, room)
    check("新群没描述 / 没开仅群主 / 没慢速", not r.get("description") and not r.get("owner_only")
          and not r.get("slow_interval") and not r.get("admins"), r)
    st, e = req("/api/rooms/settings", {"room_id": room, "name": "改名"}, token=tc)
    check("普通成员改设置被拒 403", st == 403, (st, e))
    st, e = req("/api/rooms/settings", {"room_id": room, "name": "改名", "description": "一个测试群"}, token=ta)
    check("群主改群名+描述", st == 200 and e.get("name") == "改名" and e.get("description") == "一个测试群", (st, e))
    r = room_of(ta, room)
    check("房间列表里已生效", r.get("name") == "改名" and r.get("description") == "一个测试群", r)
    st, e = req("/api/rooms/settings", {"room_id": room, "description": "长" * 121}, token=ta)
    check("群描述超 120 字被拒", st == 400 and "120" in (e.get("error") or ""), (st, e))
    st, e = req("/api/rooms/settings", {"room_id": room, "description": "长" * 120}, token=ta)
    check("群描述正好 120 字可以", st == 200, (st, e))
    st, e = req("/api/rooms/settings", {"room_id": room, "name": ""}, token=ta)
    check("空群名被拒", st == 400, (st, e))
    st, e = req("/api/rooms/settings", {"room_id": room, "name": "长" * 31}, token=ta)
    check("群名超 30 字被拒", st == 400, (st, e))

    print("[2] 群管理员")
    st, e = req("/api/rooms/admin", {"room_id": room, "user_id": ib, "admin": True}, token=tc)
    check("普通成员设管理员 403", st == 403, (st, e))
    st, e = req("/api/rooms/admin", {"room_id": room, "user_id": ib, "admin": True}, token=ta)
    check("群主设 b 为管理员", st == 200 and e.get("admin") is True, (st, e))
    r = room_of(tb, room)
    check("b 看到的房间带 admins", ib in (r.get("admins") or []), r.get("admins"))
    st, e = req("/api/rooms/settings", {"room_id": room, "description": "群管改的描述"}, token=tb)
    check("群管理员能改描述", st == 200 and e.get("description") == "群管改的描述", (st, e))
    st, e = req("/api/rooms/admin", {"room_id": room, "user_id": ic, "admin": True}, token=tb)
    check("群管理员不能设管理员 403", st == 403, (st, e))
    st, e = req("/api/rooms/admin", {"room_id": room, "user_id": aid, "admin": True}, token=ta)
    check("AI 不能当管理员", st == 400 and "真人" in (e.get("error") or ""), (st, e))

    print("[3] 仅群主可改设置")
    st, e = req("/api/rooms/settings", {"room_id": room, "owner_only": True}, token=tb)
    check("群管理员改不了仅群主开关", st == 403, (st, e))
    st, e = req("/api/rooms/settings", {"room_id": room, "owner_only": True}, token=ta)
    check("群主打开仅群主可改设置", st == 200 and e.get("owner_only") is True, (st, e))
    st, e = req("/api/rooms/settings", {"room_id": room, "description": "nope"}, token=tb)
    check("开了以后群管理员改设置被拒", st == 403 and "仅群主" in (e.get("error") or ""), (st, e))
    st, e = req("/api/rooms/route", {"room_id": room, "enabled": True}, token=tb)
    check("开了以后群管理员改不了自主回复", st == 403, (st, e))
    st, e = req("/api/rooms/settings", {"room_id": room, "owner_only": False}, token=ta)
    check("群主关掉仅群主可改设置", st == 200 and e.get("owner_only") is False, (st, e))
    st, e = req("/api/rooms/route", {"room_id": room, "enabled": True}, token=tb)
    check("关掉后群管理员能改自主回复", st == 200 and e.get("auto_route") is True, (st, e))
    st, e = req("/api/rooms/route", {"room_id": room, "enabled": False}, token=tb)

    print("[4] 慢速模式（照 tailchat SlowModeSettings）")
    st, e = req("/api/rooms/settings", {"room_id": room, "slow_interval": 3601}, token=ta)
    check("慢速间隔超 60 分钟被拒", st == 400, (st, e))
    st, e = req("/api/rooms/settings", {"room_id": room, "slow_interval": 60, "slow_max": 0}, token=ta)
    check("慢速条数 0 被拒", st == 400, (st, e))
    st, e = req("/api/rooms/settings", {"room_id": room, "slow_interval": 60, "slow_max": 1}, token=ta)
    check("开启慢速模式 60 秒 1 条", st == 200 and e.get("slow_interval") == 60 and e.get("slow_max") == 1, (st, e))
    r = room_of(ta, room)
    check("房间列表带 slow_interval/slow_max", r.get("slow_interval") == 60 and r.get("slow_max") == 1, r)
    drain(wc)
    wc.send({"t": "send", "room": room, "kind": "text", "body": "路人第一条", "temp": "m1"})
    wc.send({"t": "send", "room": room, "kind": "text", "body": "路人第二条", "temp": "m2"})
    ev = drain(wc, 1.6)
    got1 = any(m.get("t") == "msg" and m["m"].get("temp") == "m1" for m in ev)
    fail2 = any(m.get("t") == "send_fail" and m.get("temp") == "m2" and "慢速" in (m.get("msg") or "") for m in ev)
    check("普通成员第一条发出去", got1, [m.get("t") for m in ev])
    check("第二条被慢速模式拦下", fail2, [m for m in ev if m.get("t") == "send_fail"])
    # 群主和群管理员不受限：连发两条都能过
    drain(wa); drain(wb)
    for i in (1, 2):
        wa.send({"t": "send", "room": room, "kind": "text", "body": f"群主{i}", "temp": f"a{i}"})
        wb.send({"t": "send", "room": room, "kind": "text", "body": f"群管{i}", "temp": f"b{i}"})
    eva = drain(wa, 1.5); evb = drain(wb, 1.0)
    ok_a = sum(1 for m in eva if m.get("t") == "msg" and str(m["m"].get("temp", "")).startswith("a")) == 2
    ok_b = sum(1 for m in evb if m.get("t") == "msg" and str(m["m"].get("temp", "")).startswith("b")) == 2
    check("群主不受慢速限制（两条都过）", ok_a, [(m.get("t"), m.get("msg")) for m in eva if m.get("t") == "send_fail"])
    check("群管理员不受慢速限制（两条都过）", ok_b, [(m.get("t"), m.get("msg")) for m in evb if m.get("t") == "send_fail"])
    # 只改了 interval 没传 max：沿用旧 max
    st, e = req("/api/rooms/settings", {"room_id": room, "slow_interval": 300}, token=ta)
    check("只改间隔沿用旧条数", st == 200 and e.get("slow_interval") == 300 and e.get("slow_max") == 1, (st, e))
    st, e = req("/api/rooms/settings", {"room_id": room, "slow_interval": 0}, token=ta)
    check("关掉慢速模式（条数一起清 0）", st == 200 and e.get("slow_interval") == 0 and e.get("slow_max") == 0, (st, e))

    print("[5] 移出成员")
    st, e = req("/api/rooms/kick", {"room_id": room, "user_id": ic}, token=tc)
    check("自己踢自己被拒", st == 403, (st, e))
    st, e = req("/api/rooms/kick", {"room_id": room, "user_id": ia}, token=tb)
    check("群管理员踢不了群主", st == 403, (st, e))
    st, e = req("/api/rooms/kick", {"room_id": room, "user_id": ib}, token=tc)
    check("普通成员踢不了人", st == 403, (st, e))
    drain(wc)
    st, e = req("/api/rooms/kick", {"room_id": room, "user_id": ic}, token=tb)
    check("群管理员把普通成员移出群", st == 200 and e.get("user_id") == ic, (st, e))
    evk = drain(wc, 1.5)
    check("被移出的人收到 kicked", any(m.get("t") == "kicked" and m.get("room") == room for m in evk), evk)
    check("被移出的人房间列表里没了", room_of(tc, room) is None, "")
    st, e = req("/api/rooms/admin", {"room_id": room, "user_id": ic, "admin": True}, token=ta)
    check("对不在群里的人设管理员被拒", st == 400, (st, e))
    st, msgs = req(f"/api/messages?room={room}&limit=30", token=ta)
    has_sys = any(m.get("kind") == "system" and "移出了群聊" in (m.get("body") or "") for m in (msgs.get("messages") or []))
    check("群里留了系统消息「移出了群聊」", has_sys, "")

    wa.s.close(); wb.s.close(); wc.s.close()
    print(f"\n通过 {len(PASS)} / {len(PASS) + len(FAIL)}")
    if FAIL:
        print("失败项：" + ", ".join(FAIL))
        sys.exit(1)


if __name__ == "__main__":
    main()
