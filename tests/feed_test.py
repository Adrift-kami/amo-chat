#!/usr/bin/env python3
"""后台通知用的 /api/feed 长轮询测试。

用法（先起一个带 -register 的实例）：
    BASE=http://127.0.0.1:8540 python3 tests/feed_test.py

覆盖：
- 未登录 401
- timeout=0 立刻返回当前游标（Android 服务启动时用它取快照，避免历史重播）
- 没有新消息时挂到超时才返回
- 有消息时立刻返回（不等超时）
- 游标之后的消息才返回；mine 标记正确；同一个游标不重复给
"""
import base64
import json
import os
import socket
import struct
import time
import urllib.error
import urllib.request

BASE = os.environ.get("BASE", "http://127.0.0.1:8443")
HOST = os.environ.get("HOST", "127.0.0.1")
PORT = int(os.environ.get("PORT", "8443"))
CODE = os.environ.get("CODE", "")
PASS, FAIL = [], []


def check(name, cond, extra=""):
    (PASS if cond else FAIL).append(name)
    print(("  ok   " if cond else "  FAIL ") + name + (("  <- " + str(extra)) if extra and not cond else ""))


def req(path, data=None, token=None, timeout=60):
    h = {"Content-Type": "application/json"}
    if token:
        h["Authorization"] = "Bearer " + token
    body = json.dumps(data).encode() if data is not None else None
    r = urllib.request.Request(BASE + path, data=body, headers=h,
                               method="POST" if body is not None else "GET")
    try:
        with urllib.request.urlopen(r, timeout=timeout) as resp:
            return resp.status, json.loads(resp.read() or b"{}")
    except urllib.error.HTTPError as e:
        try:
            return e.code, json.loads(e.read() or b"{}")
        except Exception:
            return e.code, {}


class WS:
    """最小 WebSocket 客户端（发消息只能走 WS，没有 POST /api/messages）"""

    def __init__(self, token):
        self.s = socket.create_connection((HOST, PORT), timeout=10)
        key = base64.b64encode(os.urandom(16)).decode()
        hs = (f"GET /ws?token={token} HTTP/1.1\r\nHost: {HOST}:{PORT}\r\n"
              "Upgrade: websocket\r\nConnection: Upgrade\r\n"
              f"Sec-WebSocket-Key: {key}\r\nSec-WebSocket-Version: 13\r\n\r\n")
        self.s.sendall(hs.encode())
        buf = b""
        while b"\r\n\r\n" not in buf:
            chunk = self.s.recv(4096)
            if not chunk:
                raise RuntimeError("ws handshake closed")
            buf += chunk
        head, _, rest = buf.partition(b"\r\n\r\n")
        if b"101" not in head.split(b"\r\n")[0]:
            raise RuntimeError("ws handshake failed")
        self.buf = rest

    def _read(self, n):
        while len(self.buf) < n:
            chunk = self.s.recv(65536)
            if not chunk:
                raise RuntimeError("ws closed")
            self.buf += chunk
        out, self.buf = self.buf[:n], self.buf[n:]
        return out

    def send(self, obj):
        p = json.dumps(obj).encode()
        mask = os.urandom(4)
        hdr = bytearray([0x81])
        n = len(p)
        if n < 126:
            hdr.append(0x80 | n)
        elif n < 65536:
            hdr.append(0x80 | 126)
            hdr += struct.pack(">H", n)
        else:
            hdr.append(0x80 | 127)
            hdr += struct.pack(">Q", n)
        hdr += mask
        self.s.sendall(bytes(hdr) + bytes(b ^ mask[i % 4] for i, b in enumerate(p)))

    def recv(self, timeout=6):
        self.s.settimeout(timeout)
        b1, b2 = self._read(2)
        ln = b2 & 0x7F
        if ln == 126:
            ln = struct.unpack(">H", self._read(2))[0]
        elif ln == 127:
            ln = struct.unpack(">Q", self._read(8))[0]
        data = self._read(ln)
        return json.loads(data) if (b1 & 0x0F) == 0x1 else None

    def wait_for(self, t, timeout=8):
        end = time.time() + timeout
        while time.time() < end:
            m = self.recv(max(0.5, end - time.time()))
            if m and m.get("t") == t:
                return m
        raise RuntimeError("timeout waiting for " + t)


def main():
    st, _ = req("/api/feed?timeout=0")
    check("未登录 401", st == 401, st)

    tag = str(int(time.time()))[-6:]
    st, a = req("/api/register", {"username": "feeda" + tag, "nickname": "喂A",
                                  "password": "Pass12345!", "code": CODE})
    st2, b = req("/api/register", {"username": "feedb" + tag, "nickname": "喂B",
                                   "password": "Pass12345!", "code": CODE})
    if not (st == 200 and st2 == 200):
        print("注册失败（实例要用 -register 起）：", st, st2)
        return
    ta, tb, uid_b = a["token"], b["token"], b["user"]["id"]

    # 注册出来的都是普通用户，先互相加好友才能开私聊
    req("/api/friends/request", {"user_id": uid_b}, ta)
    st, fr = req("/api/friends", None, tb)
    if any(x.get("id") == a["user"]["id"] for x in (fr.get("incoming") or [])):
        req("/api/friends/accept", {"user_id": a["user"]["id"]}, tb)

    t0 = time.time()
    st, snap = req("/api/feed?timeout=0", None, ta)
    dt = time.time() - t0
    check("timeout=0 立刻返回（取游标）", st == 200 and dt < 3, (st, round(dt, 2)))
    cur = snap.get("cursor", -1)

    st, room = req("/api/rooms/dm", {"user_id": uid_b}, ta)
    check("能开私聊", st == 200 and room.get("room_id"), (st, room))
    rid = room.get("room_id")

    # 空轮询应当挂到超时
    t0 = time.time()
    st, r = req(f"/api/feed?cursor={cur}&timeout=3", None, ta)
    dt = time.time() - t0
    check("没消息时挂住（≈3s）", st == 200 and 2.5 <= dt <= 9, round(dt, 2))
    check("空轮询不返回消息", not r.get("messages"), r)

    # B 用 WS 发一条 -> A 的 feed 应当立刻返回
    ws = WS(tb)
    ws.wait_for("hello")
    ws.send({"t": "send", "room": rid, "kind": "text", "body": "推送测试"})
    ws.wait_for("msg")

    t0 = time.time()
    st, got = req(f"/api/feed?cursor={cur}&timeout=25", None, ta, timeout=40)
    dt = time.time() - t0
    check("有消息时立刻返回（不等 25s）", st == 200 and dt < 10, round(dt, 2))
    ms = got.get("messages") or []
    check("拿到了那条消息", any(m.get("body") == "推送测试" for m in ms), ms)
    check("mine=false（别人发的）", all(m.get("mine") is False for m in ms), ms)
    check("游标前进了", got.get("cursor", 0) > cur, (cur, got.get("cursor")))

    st, again = req(f"/api/feed?cursor={got.get('cursor')}&timeout=0", None, ta)
    check("同一个游标不重复返回", not again.get("messages"), again)

    # 自己发的也会进 feed（服务端标记 mine=true，客户端据此不弹通知）
    wsa = WS(ta)                      # 用 A 自己的连接发，才会是 mine=true
    wsa.wait_for("hello")
    wsa.send({"t": "send", "room": rid, "kind": "text", "body": "我自己发的"})
    wsa.wait_for("msg")
    st, mine = req(f"/api/feed?cursor={got.get('cursor')}&timeout=5", None, ta, timeout=20)
    mine_ms = [m for m in (mine.get("messages") or []) if m.get("body") == "我自己发的"]
    check("自己发的进 feed 但标 mine=true", bool(mine_ms) and mine_ms[0].get("mine") is True, mine_ms)


if __name__ == "__main__":
    main()
    print()
    print(f"通过 {len(PASS)} / {len(PASS)+len(FAIL)}")
    if FAIL:
        print("失败:", FAIL)
        raise SystemExit(1)
