#!/usr/bin/env python3
"""v0.55（④ agent 包）：AI 的「设定」字段 + 导出/导入 AI 包（照 agentes 的 .agentes 包思路）。"""
import os
import sys
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from smoke_test import req, check, PASS, FAIL, BASE  # noqa: E402

CODE_A = os.environ.get("CODE_A", "amo-t1")
CODE_B = os.environ.get("CODE_B", "amo-t2")


def main():
    suf = str(int(time.time()))[-4:]
    st, ra = req("/api/register", {"code": CODE_A, "username": "pkgalice" + suf,
                                   "password": "password123", "nickname": "爱丽丝"})
    check("注册 alice", st == 200, (st, ra))
    time.sleep(1.1)
    st, rb = req("/api/register", {"code": CODE_B, "username": "pkgbob" + suf,
                                   "password": "password123", "nickname": "鲍勃"})
    check("注册 bob", st == 200, (st, rb))
    ta, tb = ra["token"], rb["token"]

    print("[1] 设定字段")
    st, ag = req("/api/agents", {"nickname": "小墨" + suf}, token=ta)
    check("建 AI", st == 200 and ag.get("token"), (st, ag))
    aid, atok = ag["id"], ag["token"]
    st, r = req("/api/agents/update", {"user_id": aid, "nickname": "小墨" + suf,
                                       "prompt": "你是群里的猫娘助手，说话带「喵」。"}, token=ta)
    check("写设定", st == 200 and "猫娘" in (r.get("prompt") or ""), (st, r))
    st, r = req("/api/agents/update", {"user_id": aid, "nickname": "小墨" + suf,
                                       "prompt": "长" * 2001}, token=ta)
    check("设定超 2000 字被拒", st == 400, (st, r))
    st, r = req("/api/agents/update", {"user_id": aid, "nickname": "小墨" + suf,
                                       "prompt": "别处的人改不动"}, token=tb)
    check("别人改不了我的 AI 设定 404", st == 404, (st, r))
    st, lst = req("/api/agents", token=ta)
    mine = next((x for x in (lst.get("agents") or []) if x.get("id") == aid), {})
    check("列表里带 prompt", "猫娘" in (mine.get("prompt") or ""), mine.get("prompt"))

    print("[2] 设定跟着 context 下发")
    st, grp = req("/api/rooms/group", {"name": "设定群", "members": [aid]}, token=ta)
    room = grp["room_id"]
    st, ctx = req(f"/api/agent/context?room={room}&limit=5", token=atok)
    hint = ctx.get("prompt_hint") or ""
    check("prompt_hint 里有「你的设定」", "你的设定（主人给你定的规矩" in hint and "猫娘" in hint, hint[-200:])
    # 没设定的 AI 不应该有这行
    st, ag2 = req("/api/agents", {"nickname": "阿呆" + suf}, token=ta)
    req("/api/rooms/members", {"room_id": room, "users": [ag2["id"]]}, token=ta)
    st, ctx2 = req(f"/api/agent/context?room={room}&limit=5", token=ag2["token"])
    check("没设定就没有「你的设定」", "你的设定（主人给你定的规矩" not in ((ctx2 or {}).get("prompt_hint") or ""), "")

    print("[3] 导出")
    st, e = req("/api/agents/export", token=ta)
    check("导出 200 + 格式名", st == 200 and e.get("format") == "amo-agents-package" and e.get("version") == 1, (st, e))
    ags = e.get("agents") or []
    check("导出里有 2 个 AI（含设定）", len(ags) == 2 and any("猫娘" in (x.get("prompt") or "") for x in ags), ags)
    check("导出不带 token", "token" not in (ags[0] or {}), ags[0])
    st, r = req("/api/agents/export")
    check("未登录不能导出 401", st == 401, st)

    print("[4] 导入")
    st, r = req("/api/agents/import", {"agents": []}, token=tb)
    check("空包 400", st == 400, (st, r))
    st, r = req("/api/agents/import", {"agents": [{"nickname": "", "prompt": "x"}]}, token=tb)
    check("空昵称 400", st == 400, (st, r))
    st, r = req("/api/agents/import", {"agents": [{"nickname": "x", "prompt": "长" * 2001}]}, token=tb)
    check("设定超长 400", st == 400, (st, r))
    st, r = req("/api/agents/import", {"agents": [{"nickname": "a", "prompt": ""}] * 21}, token=tb)
    check("一次超 20 个 400", st == 400, (st, r))
    st, r = req("/api/agents/import", {"agents": e["agents"]}, token=tb)
    check("bob 导入 2 个 AI", st == 200 and r.get("count") == 2 and len(r.get("created") or []) == 2, (st, r))
    c0 = (r.get("created") or [{}])[0]
    check("导入的 AI 有新 token 和新用户名", bool(c0.get("token")) and c0.get("username") != ag.get("username"), c0)
    st, lb = req("/api/agents", token=tb)
    got = next((x for x in (lb.get("agents") or []) if x.get("nickname") == "小墨" + suf), {})
    check("bob 列表里导入的 AI 带设定", "猫娘" in (got.get("prompt") or ""), got)
    # 导入的 AI 能用新 token 正常调接口，context 里也带设定
    st, grp2 = req("/api/rooms/group", {"name": "bob 的群", "members": [got.get("id")]}, token=tb)
    st, ctx3 = req(f"/api/agent/context?room={grp2.get('room_id')}&limit=3", token=c0.get("token"))
    check("导入的 AI 立刻可用且带设定", st == 200 and "猫娘" in ((ctx3 or {}).get("prompt_hint") or ""), (st, (ctx3 or {}).get("prompt_hint", "")[-120:]))

    # 改名（不带 prompt）不该把设定清掉
    st, r = req("/api/agents/update", {"user_id": aid, "nickname": "小墨2" + suf}, token=ta)
    check("只改名不清设定", st == 200 and "猫娘" in (r.get("prompt") or ""), (st, r))

    print(f"\n通过 {len(PASS)} / {len(PASS) + len(FAIL)}")
    if FAIL:
        print("失败项：" + ", ".join(FAIL))
        sys.exit(1)


if __name__ == "__main__":
    main()
