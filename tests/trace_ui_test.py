#!/usr/bin/env python3
"""v0.65 执行过程卡片的浏览器断言（Playwright，桌面视口 + 截图）。
跑法：BASE=http://127.0.0.1:9556 HOST=127.0.0.1 PORT=9556 CODE_A=... CODE_B=... python trace_ui_test.py
"""
import os
import sys
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from smoke_test import req, check, PASS, FAIL, BASE  # noqa: E402
from playwright.sync_api import sync_playwright  # noqa: E402

CODE_A = os.environ.get("CODE_A", "amo-ui1")
CODE_B = os.environ.get("CODE_B", "amo-ui2")

STEPS_RUN = [
    {"k": "say", "t": "我先看一下目录"},
    {"k": "cmd", "c": "ls -la", "o": "a.txt\nb.txt", "r": 0},
    {"k": "cmd", "c": "go test ./...", "o": "", "r": None},
    {"k": "file", "f": [{"p": "server/agent.go", "k": "Update", "a": 2, "d": 1}], "diff": "+new line\n-old line"},
]


def main():
    suf = str(int(time.time()))[-4:]
    st, ra = req("/api/register", {"code": CODE_A, "username": "uiAlice" + suf, "password": "password123", "nickname": "爱丽丝"})
    check("注册 alice", st == 200, (st, ra))
    time.sleep(1.1)
    st, rb = req("/api/register", {"code": CODE_B, "username": "uiBob" + suf, "password": "password123", "nickname": "鲍勃"})
    check("注册 bob", st == 200, (st, rb))
    ta, tb = ra["token"], rb["token"]
    idb = rb["user"]["id"]
    ida = ra["user"]["id"]
    req("/api/friends/request", {"user_id": idb}, token=ta)
    req("/api/friends/accept", {"user_id": ida}, token=tb)
    st, ag = req("/api/agents", {"nickname": "小墨" + suf}, token=ta)
    atok, aid = ag["token"], ag["id"]
    st, grp = req("/api/rooms/group", {"name": "过程测试群", "members": [idb, aid]}, token=ta)
    room = grp["room_id"]
    st, tmsg = req("/api/agent/send", {"room": room, "body": "帮我看看项目"}, token=atok)
    trig = tmsg["id"]

    st, r1 = req("/api/agent/trace", {"room": room, "reply_to": trig,
                                       "trace": {"state": "run", "secs": 4, "steps": STEPS_RUN}}, token=atok)
    check("建 run 态过程消息", st == 200 and r1.get("id"), (st, r1))
    tid = r1["id"]
    # 一条普通回答
    req("/api/agent/send", {"room": room, "body": "**看完了**，没有大问题", "reply_to": trig}, token=atok)

    with sync_playwright() as p:
        b = p.chromium.launch(channel="msedge", headless=True)
        ctx = b.new_context(viewport={"width": 390, "height": 900}, device_scale_factor=2, is_mobile=True)
        pg = ctx.new_page()
        errs = []
        pg.on("pageerror", lambda e: errs.append(str(e)))
        pg.goto(BASE + "/", wait_until="networkidle")
        pg.fill("#liUser", "uiAlice" + suf)
        pg.fill("#liPass", "password123")
        pg.click("#formLogin button")
        pg.wait_for_selector("#app:not(.hidden)", timeout=10000)
        pg.wait_for_timeout(600)
        pg.locator(".room", has_text="过程测试群").first.click()
        pg.wait_for_timeout(900)

        q = lambda js: pg.evaluate(js)
        check("没有 JS 报错", not errs, errs)
        check("有 .trace-card", q("document.querySelectorAll('.trace-card').length") == 1)
        check("run 态标题含「正在输出」", "正在输出" in (q("document.querySelector('.trace-title').textContent") or ""),
              q("document.querySelector('.trace-title').textContent"))
        check("run 态默认展开", q("!!document.querySelector('.trace-body')"))
        check("命令 2 条（含一条 ⏳ 进行中）", q("document.querySelectorAll('.trace-cmd').length") == 2,
              q("document.querySelectorAll('.trace-cmd').length"))
        check("第一条命令带 ✓", "✓ $ ls -la" in (q("document.querySelector('.trace-cmd').textContent") or ""),
              q("document.querySelector('.trace-cmd').textContent"))
        check("进行中那条带 ⏳", "⏳ $ go test" in q("[...document.querySelectorAll('.trace-cmd')].map(x=>x.textContent).join('|')"),
              q("[...document.querySelectorAll('.trace-cmd')].map(x=>x.textContent).join('|')"))
        check("输出 pre 显示 a.txt", "a.txt" in (q("document.querySelector('.trace-out').textContent") or ""))
        check("文件改动行 +2 −1", "server/agent.go" in (q("document.querySelector('.trace-file').textContent") or "")
              and "+2" in q("document.querySelector('.trace-file').textContent") and "−1" in q("document.querySelector('.trace-file').textContent"),
              q("document.querySelector('.trace-file').textContent"))
        check("中间发言 💬", "💬 我先看一下目录" in (q("document.querySelector('.trace-step.say').textContent") or ""))
        check("引用块存在（reply_to 指回触发消息）", q("document.querySelectorAll('.trace-b .quote, .msg .quote').length") >= 1)
        pg.screenshot(path=os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "shots", "trace_run.png"))

        # 点标题 → 收起
        pg.locator(".trace-head").click()
        pg.wait_for_timeout(300)
        check("点一下收起", q("!document.querySelector('.trace-body')") and q("document.querySelector('.trace-caret').textContent") == "▸",
              q("document.querySelector('.trace-caret') && document.querySelector('.trace-caret').textContent"))
        # 再点 → 展开
        pg.locator(".trace-head").click()
        pg.wait_for_timeout(300)
        check("再点展开", q("!!document.querySelector('.trace-body')"))

        # live 更新：patch 成 ok（用户已手动展开 → 保持展开）
        tr_ok = {"state": "ok", "secs": 9, "steps": STEPS_RUN[:1] + [
            {"k": "cmd", "c": "ls -la", "o": "a.txt\nb.txt", "r": 0},
            {"k": "cmd", "c": "go test ./...", "o": "ok 0.1s", "r": 0},
            STEPS_RUN[3],
        ]}
        st, _ = req("/api/agent/trace", {"id": tid, "trace": tr_ok}, token=atok)
        check("patch ok", st == 200, st)
        pg.wait_for_timeout(900)
        check("实时变成「干完了」", "干完了" in (q("document.querySelector('.trace-title').textContent") or ""),
              q("document.querySelector('.trace-title').textContent"))
        check("用户展开过 → patch 后仍展开", q("!!document.querySelector('.trace-body')"))
        check("更新后 ✓ ✓ 两条", q("document.querySelectorAll('.trace-cmd').length") == 2 and
              "⏳" not in q("[...document.querySelectorAll('.trace-cmd')].map(x=>x.textContent).join('|')"))
        pg.screenshot(path=os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "shots", "trace_ok.png"))

        # 新开一条：直接 ok 态、没点过 → 默认折叠成一行
        st, r2 = req("/api/agent/trace", {"room": room, "trace": {"state": "ok", "secs": 12, "steps": [STEPS_RUN[1]]}}, token=atok)
        st, r3 = req("/api/agent/trace", {"room": room, "trace": {"state": "fail", "secs": 2, "steps": [], "tail": "（我刚卡住了：超时 300 秒）"}}, token=atok)
        pg.wait_for_timeout(1000)
        cards = q("document.querySelectorAll('.trace-card').length")
        check("现在有 3 张卡片", cards == 3, cards)
        check("ok 态默认折叠（新那张没 body，之前点开的那张还开着）",
              q("document.querySelectorAll('.trace-card.ok').length") == 2
              and q("document.querySelectorAll('.trace-card.ok .trace-body').length") == 1)
        check("fail 态有 ⚠️ 卡住了 + 尾巴",
              "卡住了" in q("[...document.querySelectorAll('.trace-card.fail .trace-title')].map(x=>x.textContent).join('|')")
              and "卡住了" in q("[...document.querySelectorAll('.trace-tail')].map(x=>x.textContent).join('|')"))
        check("没有 JS 报错(终)", not errs, errs)
        pg.screenshot(path=os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "shots", "trace_list.png"))
        b.close()

    print("\n%d passed, %d failed" % (len(PASS), len(FAIL)))
    if FAIL:
        print("FAILED:", FAIL)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
