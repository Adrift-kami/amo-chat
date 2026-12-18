#!/usr/bin/env python3
"""v0.65 bridge 端到端（假 CLI 吐 codex JSONL 事件）：
   run_task → TraceReporter 每 1.5s 刷 POST /api/agent/trace → 消息 meta.trace 落库（state ok + steps）
   跑法：BASE=... CODE_A=... python bridge_trace_e2e_test.py
"""
import json
import os
import sys
import threading
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "examples"))
from smoke_test import req, check, PASS, FAIL, BASE  # noqa: E402

import agent_bridge as ab  # noqa: E402

CODE_A = os.environ.get("CODE_A", "amo-e1")

FAKE = r'''
import sys, time, json
evs = [
 {"type":"thread.started","thread_id":"t-e2e"},
 {"type":"item.started","item":{"id":"i1","type":"command_execution","command":"pwsh.exe -Command 'echo hi-trace'","aggregated_output":"","exit_code":None}},
 {"type":"item.completed","item":{"id":"i1","type":"command_execution","command":"pwsh.exe -Command 'echo hi-trace'","aggregated_output":"hi-trace\n","exit_code":0}},
 {"type":"item.completed","item":{"id":"i2","type":"command_execution","command":"pwsh.exe -Command '$patch = @\"\n*** Begin Patch\n*** Update File: server/agent.go\n@@ x\n-old\n+new\n+new2\n*** End Patch\n\"@\napply_patch $patch'","aggregated_output":"ok\n","exit_code":0}},
 {"type":"item.completed","item":{"id":"i3","type":"agent_message","text":"跑完了，两次测试都过了。"}},
 {"type":"turn.completed","usage":{"input_tokens":1}},
]
for e in evs:
    print(json.dumps(e, ensure_ascii=False), flush=True)
    time.sleep(0.3)
'''


def main():
    suf = str(int(time.time()))[-4:]
    st, ra = req("/api/register", {"code": CODE_A, "username": "e2eown" + suf, "password": "password123", "nickname": "主人"})
    check("注册主人", st == 200, (st, ra))
    if st != 200:
        return 1
    ta = ra["token"]
    st, ag = req("/api/agents", {"nickname": "小测" + suf}, token=ta)
    check("建 agent", st == 200, (st, ag))
    atok, aid = ag["token"], ag["id"]
    st, dm = req("/api/rooms/dm", {"user_id": aid}, token=ta)
    check("建私聊", st == 200 and dm.get("room_id"), (st, dm))
    room = dm["room_id"]
    st, trig = req("/api/agent/send", {"room": room, "body": "跑个测试"}, token=atok)
    check("触发消息", st == 200, (st, trig))

    cfg = {
        "name": ag["nickname"], "token": atok, "workdir": os.getcwd(),
        "cmd": [sys.executable, "-c", FAKE], "parse": "codex", "ack": False,
        "log": "",
    }
    log = ab.Log("")
    a = ab.Agent(cfg, BASE, ra["user"]["id"], log)
    a.timeout = 60
    res = {}


    def run():
        try:
            a.run_task({"room": room, "id": trig["id"], "_prompt": "跑个测试"})
            res["ok"] = True
        except Exception as e:
            res["err"] = repr(e)

    th = threading.Thread(target=run, daemon=True)
    th.start()
    th.join(40)
    check("run_task 跑完没异常", res.get("ok") and "err" not in res, res)

    time.sleep(0.3)
    st, hist = req("/api/messages?room=%d&limit=30" % room, token=ta)
    msgs = hist.get("messages") or []
    tr = [m for m in msgs if m.get("meta") and '"trace"' in (m.get("meta") or "")]
    check("room 里有一条过程消息", len(tr) == 1, [m.get("body") for m in msgs])
    if not tr:
        print("messages:", json.dumps(msgs, ensure_ascii=False)[:800])
        return 1
    tm = tr[0]
    check("过程消息 body=执行过程", tm.get("body") == "执行过程", tm.get("body"))
    check("reply_to 指回触发消息", tm.get("reply_to") == trig["id"], (tm.get("reply_to"), trig["id"]))
    meta = json.loads(tm["meta"])
    t = meta.get("trace") or {}
    check("trace.state=ok", t.get("state") == "ok", t.get("state"))
    steps = t.get("steps") or []
    kinds = [s.get("k") for s in steps]
    check("步骤含 cmd 与 file", kinds.count("cmd") >= 1 and kinds.count("file") >= 1, kinds)
    cmd = next((s for s in steps if s.get("k") == "cmd"), {})
    check("命令剥掉了 pwsh 外壳", cmd.get("c") == "echo hi-trace", cmd.get("c"))
    check("命令输出带上了", "hi-trace" in (cmd.get("o") or ""), cmd.get("o"))
    check("命令行 r=0", cmd.get("r") == 0, cmd.get("r"))
    fl = next((s for s in steps if s.get("k") == "file"), {})
    f0 = (fl.get("f") or [{}])[0]
    check("文件改动解析：server/agent.go +2 −1", f0.get("p") == "server/agent.go" and f0.get("a") == 2 and f0.get("d") == 1, f0)
    check("diff 带上了", "+new" in (fl.get("diff") or ""), fl.get("diff"))
    check("最终回答是单独的文本消息",
          any(m.get("body", "").startswith("跑完了") and not m.get("meta") for m in msgs),
          [m.get("body")[:20] for m in msgs])
    check("过程消息在回答之前",
          [m["id"] for m in msgs].index(tm["id"]) < [m["id"] for m in msgs if m.get("body", "").startswith("跑完了")][0],
          [m["body"][:12] for m in msgs])

    print("\n%d passed, %d failed" % (len(PASS), len(FAIL)))
    if FAIL:
        print("FAILED:", FAIL)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
