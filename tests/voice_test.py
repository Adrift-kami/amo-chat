#!/usr/bin/env python3
"""v0.58：语音消息（kind=voice）：上传音频附件 + WS 带 duration/wave 发 + meta.voice{ms,wave} + 校验"""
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
        try:
            m = ws.recv(max(0.5, end - time.time()))
        except Exception:
            break
        if m and pred(m):
            return m
    return None


def upload_voice(token, name="voice.webm", data=b"\x1aE\xdf\xa3fake-webm-opus-bytes" * 20):
    import urllib.error, urllib.request
    boundary = "----amoVoiceTestBoundary"
    body = (("--%s\r\nContent-Disposition: form-data; name=\"file\"; filename=\"%s\"\r\n"
             "Content-Type: audio/webm\r\n\r\n" % (boundary, name)).encode() + data +
            ("\r\n--%s--\r\n" % boundary).encode())
    r = urllib.request.Request(BASE + "/api/upload", data=body, method="POST", headers={
        "Authorization": "Bearer " + token, "Content-Type": "multipart/form-data; boundary=" + boundary})
    try:
        with urllib.request.urlopen(r, timeout=10) as resp:
            return resp.status, json.loads(resp.read() or b"{}")
    except urllib.error.HTTPError as e:
        return e.code, json.loads(e.read() or b"{}")


def main():
    suf = str(int(time.time()))[-4:]
    st, ra = req("/api/register", {"code": CODE_A, "username": "vcalice" + suf,
                                   "password": "password123", "nickname": "爱丽丝"})
    check("注册 alice", st == 200, (st, ra))
    time.sleep(1.1)
    st, rb = req("/api/register", {"code": CODE_B, "username": "vcbob" + suf,
                                   "password": "password123", "nickname": "鲍勃"})
    check("注册 bob", st == 200, (st, rb))
    ta, tb = ra["token"], rb["token"]
    ida, idb = ra["user"]["id"], rb["user"]["id"]
    req("/api/friends/request", {"user_id": idb}, token=ta)
    req("/api/friends/accept", {"user_id": ida}, token=tb)
    st, grp = req("/api/rooms/group", {"name": "语音群", "members": [idb]}, token=ta)
    check("建群", st == 200 and grp.get("room_id"), (st, grp))
    room = grp["room_id"]

    print("[1] 上传音频附件")
    st, up = upload_voice(ta)
    url = up.get("url") or ""
    check("上传 .webm 成功、不当图片", st == 200 and url.startswith("/uploads/") and not up.get("image"), (st, up))
    st, bad = upload_voice(ta, name="evil.exe")
    check("上传 .exe 被拒 415", st == 415, (st, bad))

    wsa = WS(ta)
    wsb = WS(tb)
    wsa.send({"t": "ready"})
    wsb.send({"t": "ready"})
    time.sleep(0.3)

    print("[2] 正常语音消息")
    wave = [10, 22.4, 50, 99.6, 100, 3]
    wsa.send({"t": "send", "room": room, "kind": "voice", "body": url, "temp": "v1",
              "duration": 3200, "wave": json.dumps(wave)})
    m = recv_until(wsb, lambda x: x.get("t") == "msg" and x["m"].get("temp") == "v1")
    check("bob 收到语音消息", bool(m), None)
    if m:
        mom = m["m"]
        check("kind=voice、body 是附件地址", mom.get("kind") == "voice" and mom.get("body") == url, mom)
        mj = json.loads(mom.get("meta") or "{}")
        v = mj.get("voice") or {}
        check("meta.voice.ms == 3200", v.get("ms") == 3200, mj)
        check("meta.voice.wave 四舍五入成整数", v.get("wave") == [10, 22, 50, 100, 100, 3], v.get("wave"))
        vm = mom.get("id")

    print("[3] 落库与回读")
    st, lst = req("/api/messages?room=%d&after=0&limit=50" % room, token=tb)
    msgs = lst if isinstance(lst, list) else (lst.get("messages") or [])
    got = [x for x in msgs if x.get("kind") == "voice"]
    check("GET 消息里能读到语音", st == 200 and len(got) == 1 and got[0]["body"] == url, (st, len(got)))
    if got:
        vj = (json.loads(got[0].get("meta") or "{}").get("voice") or {})
        check("meta 也回来了", vj.get("ms") == 3200 and vj.get("wave") == [10, 22, 50, 100, 100, 3], vj)

    print("[4] 列表预览是 [语音]")
    st, rooms = req("/api/rooms", token=tb)
    rl = rooms if isinstance(rooms, list) else (rooms.get("rooms") or [])
    r0 = [r for r in rl if r.get("id") == room]
    check("会话列表 last_kind=voice、last_body=[语音]",
          bool(r0) and r0[0].get("last_kind") == "voice" and r0[0].get("last_body") == "[语音]",
          r0[0].get("last_body") if r0 else rooms)

    print("[5] 各种脏数据不收")
    bads = [
        ("时长 0", {"kind": "voice", "body": url, "duration": 0, "wave": "[1,2]"}),
        ("时长超 10 分钟", {"kind": "voice", "body": url, "duration": 600001, "wave": "[1,2]"}),
        ("波形不是 JSON", {"kind": "voice", "body": url, "duration": 1000, "wave": "abc"}),
        ("波形越界 101", {"kind": "voice", "body": url, "duration": 1000, "wave": "[1,101]"}),
        ("波形为空", {"kind": "voice", "body": url, "duration": 1000, "wave": "[]"}),
        ("波形 65 个点", {"kind": "voice", "body": url, "duration": 1000, "wave": json.dumps([5] * 65)}),
        ("波形带负数", {"kind": "voice", "body": url, "duration": 1000, "wave": "[-1,5]"}),
        ("不是 /uploads/ 地址", {"kind": "voice", "body": "https://evil.example/a.webm", "duration": 1000, "wave": "[1]"}),
        ("附件不是音频后缀", {"kind": "voice", "body": "/uploads/202612/x.exe", "duration": 1000, "wave": "[1]"}),
        ("body 带 .. 跳目录", {"kind": "voice", "body": "/uploads/../data/amo.db.ogg", "duration": 1000, "wave": "[1]"}),
    ]
    n = 0
    for label, payload in bads:
        n += 1
        p = dict(payload, t="send", room=room, temp="bad%d" % n)
        wsa.send(p)
    time.sleep(0.8)
    # 连发 10 条脏的之后：不该有任何新消息到 bob（前面那条 v1 已经收过了）
    extra = recv_until(wsb, lambda x: x.get("t") == "msg", timeout=1.2)
    check("10 种脏语音消息一条都没发出去", extra is None, extra)
    st, lst = req("/api/messages?room=%d&after=0&limit=50" % room, token=tb)
    msgs = lst if isinstance(lst, list) else (lst.get("messages") or [])
    check("库里语音消息仍然只有 1 条", len([x for x in msgs if x.get("kind") == "voice"]) == 1, None)

    print("[6] 慢速/未登录这些老路没被带坏")
    st, r = req("/api/messages?room=%d&after=0&limit=50" % room)
    check("未登录读消息 401", st == 401, st)
    wsa.s.close()
    wsb.s.close()
    print("\n结果：通过 %d / %d" % (len(PASS), len(PASS) + len(FAIL)))
    sys.exit(0 if not FAIL else 1)


if __name__ == "__main__":
    main()
