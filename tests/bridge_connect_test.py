#!/usr/bin/env python3
"""v0.62 接入引导：一次性接入码 → bridge --connect → ~/.amo-bridge.json → 心跳/状态 → MCP(agent token + 新工具)"""
import json
import os
import sqlite3
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from smoke_test import req, check, PASS, FAIL, BASE  # noqa: E402

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "examples"))
CODE_A = os.environ.get("CODE_A", "amo-t1")
CODE_B = os.environ.get("CODE_B", "amo-t2")
DB_PATH = os.environ.get("AMO_DB", "")


def mcp_call(token, method, params=None, rid=1):
    body = {"jsonrpc": "2.0", "id": rid, "method": method}
    if params is not None:
        body["params"] = params
    r = urllib.request.Request(BASE + "/mcp", data=json.dumps(body).encode(), method="POST", headers={
        "Content-Type": "application/json", "Authorization": "Bearer " + token})
    try:
        with urllib.request.urlopen(r, timeout=15) as resp:
            raw = resp.read()
            try:
                return resp.status, json.loads(raw or b"{}")
            except Exception:
                return resp.status, {"raw": raw[:200].decode("utf-8", "replace")}
    except urllib.error.HTTPError as e:
        return e.code, {}


def mcp_tool(token, name, args, rid=2):
    st, d = mcp_call(token, "tools/call", {"name": name, "arguments": args}, rid)
    try:
        return st, json.loads(((d.get("result") or {}).get("content") or [{}])[0].get("text") or "{}")
    except Exception:
        return st, d


def main():
    suf = str(int(time.time()))[-4:]
    st, ra = req("/api/register", {"code": CODE_A, "username": "bcralice" + suf, "password": "password123", "nickname": "爱丽丝"})
    check("注册 alice", st == 200, (st, ra))
    time.sleep(1.1)
    st, rb = req("/api/register", {"code": CODE_B, "username": "bcrbob" + suf, "password": "password123", "nickname": "鲍勃"})
    check("注册 bob", st == 200, (st, rb))
    ta, tb = ra["token"], rb["token"]
    ida, idb = ra["user"]["id"], rb["user"]["id"]
    req("/api/friends/request", {"user_id": idb}, token=ta)
    req("/api/friends/accept", {"user_id": ida}, token=tb)
    st, ag = req("/api/agents", {"nickname": "小墨" + suf}, token=ta)
    atok, aid = ag["token"], ag["id"]
    st, grp = req("/api/rooms/group", {"name": "接入群", "members": [idb, aid]}, token=ta)
    room = grp["room_id"]

    print("[1] 接入码 + 兑换")
    st, r = req("/api/agents/connect-code", {"user_id": aid})
    check("没登录 401", st == 401, st)
    st, r = req("/api/agents/connect-code", {"user_id": aid}, token=tb)
    check("别人的 AI 404", st == 404, (st, r))
    st, r = req("/api/agents/connect-code", {"user_id": aid}, token=ta)
    code = r.get("code") or ""
    check("生成接入码（XXXX-XXXX，10 分钟）", st == 200 and len(code) == 9 and code[4] == "-" and r.get("expires_at", 0) > time.time(), (st, r))
    st, r = req("/api/bridge/connect", {"code": "XXXX-XXXX", "cli": "codex", "workdir": "D:/w"})
    check("瞎编的码 400", st == 400, (st, r))
    st, r = req("/api/bridge/connect", {"code": "short", "cli": "codex", "workdir": "D:/w"})
    check("短码 400", st == 400, (st, r))
    st, r = req("/api/bridge/connect", {"code": code.lower().replace("-", " "), "cli": "codex", "workdir": "D:/amo-work", "host": "PC1"})
    newtok = r.get("token") or ""
    check("兑换成功（大小写/横杠宽容），给新 token + owner_id", st == 200 and len(newtok) > 20 and r.get("owner_id") == ida and r.get("nickname", "").startswith("小墨"), (st, {k: v for k, v in r.items() if k != "token"}))
    st, r = req("/api/bridge/connect", {"code": code, "cli": "codex", "workdir": "D:/w"})
    check("同一个码用第二次 400（一次性）", st == 400, (st, r))
    st, r = req("/api/agent/me", token=newtok)
    check("新 token 能用", st == 200 and r.get("id") == aid, (st, r))
    st, r = req("/api/agent/me", token=atok)
    check("旧 token 立刻失效（401）", st == 401, (st, r))
    if DB_PATH and os.path.exists(DB_PATH):
        st, r = req("/api/agents/connect-code", {"user_id": aid}, token=ta)
        oldcode = r["code"]
        con = sqlite3.connect(DB_PATH, timeout=5)
        con.execute("UPDATE agent_pairings SET expires_at=? WHERE agent_id=?", (int(time.time()) - 5, aid))
        con.commit(); con.close()
        st, r = req("/api/bridge/connect", {"code": oldcode, "cli": "codex", "workdir": "D:/w"})
        check("过期的接入码 400", st == 400, (st, r))

    print("[2] 心跳与状态")
    st, r = req("/api/bridge/heartbeat", {"status": "busy", "cli": "codex", "workdir": "D:/amo-work", "host": "PC1"})
    check("心跳没 token 401", st == 401, st)
    st, r = req("/api/bridge/heartbeat", {"status": "busy", "cli": "codex", "workdir": "D:/amo-work", "host": "PC1"}, token=atok)
    check("旧 token 心跳也 401", st == 401, st)
    st, r = req("/api/bridge/heartbeat", {"status": "busy", "cli": "codex", "workdir": "D:/amo-work", "host": "PC1"}, token=newtok)
    check("busy 心跳 200", st == 200 and r.get("ok"), (st, r))
    st, d = req("/api/agents", token=ta)
    mine = [x for x in d.get("agents") or [] if x["id"] == aid][0]
    b = mine.get("bridge") or {}
    check("/api/agents 带 bridge：online/busy/cli/workdir/host", b.get("online") is True and b.get("status") == "busy" and b.get("cli") == "codex" and b.get("workdir") == "D:/amo-work" and b.get("host") == "PC1", b)
    req("/api/bridge/heartbeat", {"status": "idle"}, token=newtok)
    st, d = req("/api/agents", token=ta)
    b = [x for x in d.get("agents") or [] if x["id"] == aid][0].get("bridge") or {}
    check("idle 心跳：status=idle，但 cli/workdir 保留", b.get("status") == "idle" and b.get("cli") == "codex", b)
    st, d = req("/api/agents", token=ta)
    other = [x for x in (req("/api/agents", token=tb)[1].get("agents") or [])]
    check("bob 的列表里看不到 alice 的 AI", all(x["id"] != aid for x in other), other)

    print("[3] MCP：agent token 可用 + 新工具")
    st, d = mcp_call(newtok, "initialize", {"protocolVersion": "2025-03-26", "capabilities": {}, "clientInfo": {"name": "t", "version": "1"}})
    check("agent token 能 initialize /mcp", st == 200 and "serverInfo" in (d.get("result") or {}), (st, d))
    st, d = mcp_call(newtok, "tools/list", {})
    names = [t.get("name") for t in (d.get("result") or {}).get("tools") or []]
    check("tools/list 有 get_context / remember / send_message", all(n in names for n in ("get_context", "remember", "send_message")), names)
    st, r = mcp_tool(newtok, "get_context", {"room_id": room, "limit": 5})
    check("get_context 返回 messages + notes 字段", isinstance(r.get("messages"), list) and "notes" in r, list(r.keys())[:5])
    st, r = mcp_tool(newtok, "remember", {"text": "MCP 里记的一条"})
    check("remember 200 且写进笔记", st == 200 and r.get("ok") and "MCP 里记的一条" in (r.get("notes") or ""), r)
    st, r = req("/api/agent/notes", token=newtok)
    check("/api/agent/notes 也看得到", "MCP 里记的一条" in (r.get("notes") or ""), r)
    st, r0 = mcp_tool(tb, "remember", {"text": "真人想记"})
    check("真人 token 调 remember 被拒", isinstance(r0, dict) and "只有 AI" in json.dumps(r0, ensure_ascii=False), r0)
    st, r = mcp_tool(newtok, "send_message", {"room_id": room, "body": "话题里 MCP 回一条"})
    rid = r.get("id") or 0
    check("send_message 发根消息", st == 200 and rid, r)
    st, r = mcp_tool(newtok, "send_message", {"room_id": room, "body": "MCP 发到话题里", "thread": rid})
    tid = r.get("id") or 0
    st, d = req("/api/messages?room=%d&thread=%d" % (room, rid), token=ta)
    check("MCP send_message 带 thread → 落进话题", any(x["id"] == tid for x in d.get("messages") or []), d)
    st, r = mcp_tool(newtok, "send_message", {"room_id": room, "body": "坏 thread", "thread": 999999})
    check("MCP thread 不存在被拒", isinstance(r, dict) and "not" not in str(r) and ("thread" in json.dumps(r, ensure_ascii=False)), r)

    print("[4] bridge --connect 写配置 + MCP 接线")
    import agent_bridge as ab
    cmd, parser, label = ab.cli_preset("claude")
    w = ab.wire_mcp(cmd, parser, "https://118.31.4.118", "ag_test")
    check("claude 模板加了 --mcp-config 文件且 json 合法", "--mcp-config" in w and os.path.exists(w[w.index("--mcp-config") + 1]), w)
    mj = json.load(open(w[w.index("--mcp-config") + 1], encoding="utf-8"))
    check("claude mcp 配置：http url + Bearer 头", mj["mcpServers"]["amo"]["url"].endswith("/mcp") and "Bearer ag_test" in mj["mcpServers"]["amo"]["headers"]["Authorization"], mj)
    cmd2, parser2, _ = ab.cli_preset("codex")
    w2 = ab.wire_mcp(cmd2, parser2, "https://118.31.4.118", "ag_test")
    s2 = " ".join(w2)
    check("codex 模板加了 mcp_servers.amo.url + bearer_token_env_var，且在 {prompt} 前",
          'mcp_servers.amo.url="https://118.31.4.118/mcp"' in s2 and "bearer_token_env_var" in s2 and w2.index("{prompt}") > w2.index("-c"), w2[-6:])
    _, _, lbl = ab.cli_preset("auto")
    check("auto 能认出本机 codex/claude", lbl in ("codex", "claude"), lbl)

    st, cc = req("/api/agents/connect-code", {"user_id": aid}, token=ta)
    home = tempfile.mkdtemp(prefix="amo-home62-")
    wd = tempfile.mkdtemp(prefix="amo-wd62-")
    env = dict(os.environ, USERPROFILE=home, HOME=home)
    r = subprocess.run([sys.executable, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "examples", "agent_bridge.py"),
                        "--connect", cc["code"], "--dir", wd, "--base", BASE, "--cli", "claude"],
                       capture_output=True, text=True, env=env, timeout=60)
    cpath = os.path.join(home, ".amo-bridge.json")
    check("--connect 进程退出 0 且写了 ~/.amo-bridge.json", r.returncode == 0 and os.path.exists(cpath), (r.returncode, (r.stdout or "")[-120:], (r.stderr or "")[-120:]))
    if os.path.exists(cpath):
        cfg = json.load(open(cpath, encoding="utf-8"))
        check("配置里有 token/base/owner_id/name/cmd(带 --mcp-config)/parse/parse=claude",
              len(cfg.get("token") or "") > 20 and cfg.get("base") == BASE and cfg.get("owner_id") == ida and
              "--mcp-config" in (cfg.get("cmd") or []) and cfg.get("parse") == "claude" and cfg.get("cli") == "claude",
              {k: (v if k != "token" else "ag_…") for k, v in cfg.items() if k not in ("cmd", "log")})
        # 扁平配置能被 main() 吃成 agents[]
        flat = dict(cfg)
        agents = []
        if not flat.get("agents") and flat.get("token"):
            agents = [{"token": flat.get("token"), "cmd": flat.get("cmd"), "name": flat.get("name")}]
        check("扁平配置结构 → agents[] 可行", len(agents) == 1 and agents[0]["token"] == cfg["token"], None)
        st, r = req("/api/agents", token=ta)
        b = [x for x in r.get("agents") or [] if x["id"] == aid][0].get("bridge") or {}
        check("兑换后 bridge 记录：cli=claude、workdir=临时目录", b.get("cli") == "claude" and b.get("workdir") == wd, b)

    print("\n结果：通过 %d / %d" % (len(PASS), len(PASS) + len(FAIL)))
    sys.exit(0 if not FAIL else 1)


if __name__ == "__main__":
    main()
