#!/usr/bin/env python3
"""v0.61：AI 回语音（agent 发 kind=voice + bridge [[VOICE]] TTS）+ 话题 threads"""
import json
import os
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from smoke_test import WS, req, check, PASS, FAIL, BASE  # noqa: E402

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "examples"))
CODE_A = os.environ.get("CODE_A", "amo-t1")
CODE_B = os.environ.get("CODE_B", "amo-t2")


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


def upload_ogg(token, name="voice.ogg", data=b"OggS" + b"\x00" * 2000):
    boundary = "----amoThrBoundary"
    body = (("--%s\r\nContent-Disposition: form-data; name=\"file\"; filename=\"%s\"\r\nContent-Type: audio/ogg\r\n\r\n"
             % (boundary, name)).encode() + data + ("\r\n--%s--\r\n" % boundary).encode())
    r = urllib.request.Request(BASE + "/api/upload", data=body, method="POST", headers={
        "Authorization": "Bearer " + token, "Content-Type": "multipart/form-data; boundary=" + boundary})
    try:
        with urllib.request.urlopen(r, timeout=15) as resp:
            return resp.status, json.loads(resp.read() or b"{}")
    except urllib.error.HTTPError as e:
        return e.code, json.loads(e.read() or b"{}")


def main():
    suf = str(int(time.time()))[-4:]
    st, ra = req("/api/register", {"code": CODE_A, "username": "thalice" + suf, "password": "password123", "nickname": "爱丽丝"})
    check("注册 alice", st == 200, (st, ra))
    time.sleep(1.1)
    st, rb = req("/api/register", {"code": CODE_B, "username": "thbob" + suf, "password": "password123", "nickname": "鲍勃"})
    check("注册 bob", st == 200, (st, rb))
    ta, tb = ra["token"], rb["token"]
    ida, idb = ra["user"]["id"], rb["user"]["id"]
    req("/api/friends/request", {"user_id": idb}, token=ta)
    req("/api/friends/accept", {"user_id": ida}, token=tb)
    st, ag = req("/api/agents", {"nickname": "小墨" + suf}, token=ta)
    atok, aid = ag["token"], ag["id"]
    st, grp = req("/api/rooms/group", {"name": "话题群", "members": [idb, aid]}, token=ta)
    room = grp["room_id"]
    st, grp2 = req("/api/rooms/group", {"name": "别处", "members": [idb]}, token=tb)
    room2 = grp2["room_id"]

    wsa = WS(ta); wsb = WS(tb)
    wsa.send({"t": "ready"}); wsb.send({"t": "ready"})
    time.sleep(0.3)

    print("[1] 话题：发根、在话题里回、主聊天流过滤、thread 接口")
    wsa.send({"t": "send", "room": room, "kind": "text", "body": "这条是话题的根", "temp": "root1"})
    r0 = recv_until(wsb, lambda x: x.get("t") == "msg" and x["m"].get("temp") == "root1")
    check("bob 收到根消息", bool(r0), None)
    rid = r0["m"]["id"] if r0 else 0
    wsb.send({"t": "send", "room": room, "kind": "text", "body": "话题回复 %s" % ("很长" * 200), "temp": "th1", "thread": rid})
    wsb.send({"t": "send", "room": room, "kind": "text", "body": "话题回复 2", "temp": "th2", "thread": rid})
    t1 = recv_until(wsa, lambda x: x.get("t") == "msg" and x["m"].get("temp") == "th1")
    t2 = recv_until(wsa, lambda x: x.get("t") == "msg" and x["m"].get("temp") == "th2")
    check("alice 收到话题回复且带 thread_root", bool(t1 and t2) and t1["m"].get("thread_root") == rid and t2["m"].get("thread_root") == rid,
          (t1["m"].get("thread_root") if t1 else None))
    tr1 = t1["m"]["id"] if t1 else 0
    st, d = req("/api/messages?room=%d&limit=50" % room, token=ta)
    main_ids = [x["id"] for x in d.get("messages") or []]
    check("主聊天流只有根、没有回复", rid in main_ids and tr1 not in main_ids and (t2["m"]["id"] if t2 else -1) not in main_ids, (rid, tr1, main_ids))
    rootm = [x for x in d.get("messages") or [] if x["id"] == rid][0]
    check("根消息带 thread_count=2", rootm.get("thread_count") == 2, rootm.get("thread_count"))
    st, d = req("/api/messages?room=%d&thread=%d" % (room, rid), token=tb)
    tm = d.get("messages") or []
    check("thread 接口：2 条回复 + root，正序", [x["id"] for x in tm] == [tr1, t2["m"]["id"] if t2 else -1] and (d.get("root") or {}).get("id") == rid,
          ([x["id"] for x in tm], (d.get("root") or {}).get("id")))
    st, d = req("/api/messages?room=%d&thread=%d" % (room2, rid), token=tb)
    check("thread 跨房间 404", st == 404, (st, d))
    st, d = req("/api/messages?room=%d&thread=%d&after=%d" % (room, rid, tr1), token=tb)
    check("话题分页：after=第一条 → 只剩第 2 条、has_more=false", [x["id"] for x in d.get("messages") or []] == [t2["m"]["id"]] and d.get("has_more") is False, d)
    # 话题回复不该改会话预览/不影响主聊天流排序
    st, rl = req("/api/rooms", token=ta)
    rl = rl if isinstance(rl, list) else (rl.get("rooms") or [])
    r0 = [x for x in rl if x.get("id") == room][0]
    check("会话列表的 last_body 还是根消息（话题回复不顶预览）", r0.get("last_body") == "这条是话题的根", r0.get("last_body"))
    # 搜索不含话题回复
    st, sr = req("/api/search?q=" + urllib.parse.quote("话题回复"), token=ta)
    check("搜索不返回话题里的回复", not [h for h in sr.get("hits") or [] if h["id"] in (tr1, t2["m"]["id"])], sr.get("hits"))

    print("[2] 话题校验：挂到回复上 / 不存在的根 / 别的房间的根 → 都不会落库")
    wsa.send({"t": "send", "room": room, "kind": "text", "body": "挂在回复下面", "temp": "bad1", "thread": tr1})
    wsa.send({"t": "send", "room": room, "kind": "text", "body": "不存在的根", "temp": "bad2", "thread": 99999999})
    # 别处那群的根
    wsb.send({"t": "send", "room": room2, "kind": "text", "body": "别处的根", "temp": "r2"})
    r2 = recv_until(wsb, lambda x: x.get("t") == "msg" and x["m"].get("temp") == "r2")
    wsa.send({"t": "send", "room": room, "kind": "text", "body": "跨群的根", "temp": "bad3", "thread": r2["m"]["id"] if r2 else 0})
    time.sleep(0.8)
    st, d = req("/api/messages?room=%d&limit=100" % room, token=ta)
    bodies = [x["body"] for x in d.get("messages") or []]
    check("脏话题消息一条都没进来", not any(b in bodies for b in ("挂在回复下面", "不存在的根", "跨群的根")), bodies)
    st, d = req("/api/messages?room=%d&thread=%d" % (room, rid), token=ta)
    check("的话题还是 2 条", len(d.get("messages") or []) == 2, len(d.get("messages") or []))

    print("[3] agent 发语音（kind=voice）")
    st, up = upload_ogg(atok)
    url = up.get("url") or ""
    check("agent token 能上传音频", st == 200 and url.startswith("/uploads/"), (st, up))
    st, r = req("/api/agent/send", {"room": room, "kind": "voice", "body": url, "duration": 2000, "wave": "[10,50,90]", "reply_to": rid}, token=atok)
    check("POST /api/agent/send kind=voice 200", st == 200 and r.get("id"), (st, r))
    mv = recv_until(wsb, lambda x: x.get("t") == "msg" and x["m"].get("id") == (r.get("id") or -1))
    check("群里收到 agent 的语音（meta.voice.ms/wave、回复指向根）", bool(mv) and mv["m"].get("kind") == "voice" and
          json.loads(mv["m"].get("meta") or "{}").get("voice", {}).get("ms") == 2000 and mv["m"].get("reply_to") == rid,
          mv["m"] if mv else None)
    for label, body, code in [
        ("duration=0", {"room": room, "kind": "voice", "body": url, "duration": 0, "wave": "[1]"}, 400),
        ("wave 坏", {"room": room, "kind": "voice", "body": url, "duration": 1000, "wave": "nope"}, 400),
        ("body 不是 /uploads/", {"room": room, "kind": "voice", "body": "https://x/a.ogg", "duration": 1000, "wave": "[1]"}, 400),
        ("voice 带 meta", {"room": room, "kind": "voice", "body": url, "duration": 1000, "wave": "[1]", "meta": {"a": 1}}, 400),
        ("未知 kind", {"room": room, "kind": "audio", "body": "x"}, 400),
    ]:
        st, r = req("/api/agent/send", body, token=atok)
        check("agent 语音校验：" + label + " → 400", st == code, (st, r))
    st, r = req("/api/agent/send", {"room": room, "kind": "text", "body": "文字照常"}, token=atok)
    check("agent 文字照常", st == 200, st)

    print("[4] bridge：[[VOICE]] → TTS → 上传 → 发语音条（真跑，没 tts/ffmpeg 就跳过）")
    bat = r"D:\amo-voice\tts_bridge.bat"
    import shutil as _sh
    if os.path.exists(bat) and _sh.which("ffmpeg"):
        import agent_bridge as ab
        fake = ab.Agent.__new__(ab.Agent)
        fake.name, fake.base, fake.token = "小墨", BASE, atok
        fake.log = lambda *a: None
        out = fake._take_voice(room, {"id": rid}, "好的，我用语音说。\n[[VOICE]] 你好，我是小墨，这是一条语音回复。")
        check("[[VOICE]] 行从回答里抠掉", "[[VOICE]]" not in out and "好的，我用语音说。" in out, out)
        got = recv_until(wsb, lambda x: x.get("t") == "msg" and x["m"].get("kind") == "voice" and x["m"].get("user") == aid and
                         (x["m"].get("id") or 0) > (r.get("id") or 0), timeout=40)
        check("bob 收到 bridge 合成的新语音条", bool(got), None)
        if got:
            vj = json.loads(got["m"].get("meta") or "{}").get("voice", {})
            check("真语音带时长(>500ms)与 48 点波形", vj.get("ms", 0) > 500 and len(vj.get("wave") or []) == 48, (vj.get("ms"), len(vj.get("wave") or [])))
        out2 = fake._take_voice(room, {"id": rid}, "[[VOICE]] 嗯嗯")
        check("只有 [[VOICE]] → 正文为空字符串", out2 == "", repr(out2))
    else:
        print("  (没有 tts_bridge.bat 或 ffmpeg，跳过真 TTS 测试)")

    wsa.s.close(); wsb.s.close()
    print("\n结果：通过 %d / %d" % (len(PASS), len(PASS) + len(FAIL)))
    sys.exit(0 if not FAIL else 1)


if __name__ == "__main__":
    main()
