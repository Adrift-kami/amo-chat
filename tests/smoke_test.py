#!/usr/bin/env python3
"""墨聊端到端冒烟测试：注册 -> 登录 -> 建群 -> WebSocket 收发 -> 历史消息"""
import base64
import json
import os
import socket
import struct
import sys
import time
import urllib.error
import urllib.request

BASE = os.environ.get("BASE", "http://127.0.0.1:8443")
HOST = os.environ.get("HOST", "127.0.0.1")
PORT = int(os.environ.get("PORT", "8443"))
CODE_A = os.environ.get("CODE_A", "kami-test")
CODE_B = os.environ.get("CODE_B", "kami-friend")
PASS = []
FAIL = []


def check(name, cond, extra=""):
    (PASS if cond else FAIL).append(name)
    print(("  ok   " if cond else "  FAIL ") + name + (("  <- " + str(extra)) if extra and not cond else ""))


def req(path, data=None, token=None):
    headers = {"Content-Type": "application/json"}
    if token:
        headers["Authorization"] = "Bearer " + token
    body = json.dumps(data).encode() if data is not None else None
    r = urllib.request.Request(BASE + path, data=body, headers=headers,
                               method="POST" if body else "GET")
    try:
        with urllib.request.urlopen(r, timeout=10) as resp:
            return resp.status, json.loads(resp.read() or b"{}")
    except urllib.error.HTTPError as e:
        return e.code, json.loads(e.read() or b"{}")


# ---- 最小 WebSocket 客户端 ----
class WS:
    def __init__(self, token):
        self.s = socket.create_connection((HOST, PORT), timeout=10)
        key = base64.b64encode(os.urandom(16)).decode()
        handshake = (
            f"GET /ws?token={token} HTTP/1.1\r\n"
            f"Host: {HOST}:{PORT}\r\n"
            "Upgrade: websocket\r\nConnection: Upgrade\r\n"
            f"Sec-WebSocket-Key: {key}\r\nSec-WebSocket-Version: 13\r\n\r\n"
        )
        self.s.sendall(handshake.encode())
        buf = b""
        while b"\r\n\r\n" not in buf:
            chunk = self.s.recv(4096)
            if not chunk:
                raise RuntimeError("ws handshake closed")
            buf += chunk
        head, _, rest = buf.partition(b"\r\n\r\n")
        if b"101" not in head.split(b"\r\n")[0]:
            raise RuntimeError("ws handshake failed: " + head[:200].decode(errors="replace"))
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
        payload = json.dumps(obj).encode()
        mask = os.urandom(4)
        hdr = bytearray([0x81])
        n = len(payload)
        if n < 126:
            hdr.append(0x80 | n)
        elif n < 65536:
            hdr.append(0x80 | 126)
            hdr += struct.pack(">H", n)
        else:
            hdr.append(0x80 | 127)
            hdr += struct.pack(">Q", n)
        hdr += mask
        masked = bytes(b ^ mask[i % 4] for i, b in enumerate(payload))
        self.s.sendall(bytes(hdr) + masked)

    def recv(self, timeout=6):
        self.s.settimeout(timeout)
        b1, b2 = self._read(2)
        ln = b2 & 0x7F
        if ln == 126:
            ln = struct.unpack(">H", self._read(2))[0]
        elif ln == 127:
            ln = struct.unpack(">Q", self._read(8))[0]
        data = self._read(ln)
        op = b1 & 0x0F
        if op == 0x9:  # ping -> pong
            self.s.sendall(bytes([0x8A, 0x80]) + os.urandom(4))
            return self.recv(timeout)
        return json.loads(data) if op == 0x1 else None

    def wait_for(self, t, timeout=8):
        end = time.time() + timeout
        while time.time() < end:
            m = self.recv(max(0.5, end - time.time()))
            if m and m.get("t") == t:
                return m
        raise RuntimeError("timeout waiting for " + t)


def main():
    suffix = str(int(time.time()))
    a_user, b_user = "alice" + suffix[-4:], "bob" + suffix[-4:]

    print("[1] 注册")
    st, reg_a = req("/api/register", {"code": CODE_A, "username": a_user,
                                      "password": "password123", "nickname": "爱丽丝"})
    check("alice 注册成功", st == 200 and "token" in reg_a, (st, reg_a))
    st2, _ = req("/api/register", {"code": CODE_A, "username": "x" + suffix[-4:],
                                   "password": "password123", "nickname": "重复"})
    check("邀请码不能被重复使用", st2 == 403, st2)
    st, reg_b = req("/api/register", {"code": CODE_B, "username": b_user,
                                      "password": "password123", "nickname": "鲍勃"})
    check("bob 注册成功", st == 200 and "token" in reg_b, (st, reg_b))
    st, bad = req("/api/register", {"code": "nope", "username": "zz" + suffix[-4:],
                                    "password": "password123", "nickname": "无码"})
    check("无效邀请码被拒", st == 403, (st, bad))

    print("[2] 登录")
    st, lg = req("/api/login", {"username": a_user, "password": "password123"})
    check("登录成功", st == 200 and lg.get("token"), (st, lg))
    ta = lg["token"]
    tb = reg_b["token"]
    st, bad = req("/api/login", {"username": a_user, "password": "wrongpass1"})
    check("错误密码被拒", st == 401, st)
    st, me = req("/api/me", token=ta)
    check("/api/me 返回自己", st == 200 and me["user"]["username"] == a_user, (st, me))

    print("[3] 建群")
    st, grp = req("/api/rooms/group", {"name": "测试群", "members": [reg_b["user"]["id"]]}, token=ta)
    check("建群成功", st == 200 and grp.get("room_id"), (st, grp))
    room = grp["room_id"]
    st, rb = req("/api/rooms", token=tb)
    check("bob 能看到群", st == 200 and any(r["id"] == room for r in rb["rooms"]), (st, rb))
    st, bad = req("/api/messages?room=%d" % room, token="badtoken")
    check("无效 token 被拒", st == 401, st)

    print("[4] WebSocket 实时收发")
    wa = WS(ta)
    hello_a = wa.wait_for("hello")
    check("alice 收到 hello", hello_a and hello_a["user"]["username"] == a_user, hello_a)
    wb = WS(tb)
    wb.wait_for("hello")
    pres = wa.wait_for("presence")
    check("alice 收到 bob 上线", pres["user"] == reg_b["user"]["id"] and pres["online"] is True, pres)

    wa.send({"t": "send", "room": room, "kind": "text", "body": "你好鲍勃", "temp": "t1"})
    ma = wa.wait_for("msg")
    mb = wb.wait_for("msg")
    check("alice 收到自己发的消息（带 temp 回执）", ma["m"]["body"] == "你好鲍勃" and ma["m"].get("temp") == "t1", ma)
    check("bob 收到消息", mb["m"]["body"] == "你好鲍勃" and mb["m"]["id"] == ma["m"]["id"], mb)

    print("[5] 历史消息 & 未读")
    st, hist = req(f"/api/messages?room={room}", token=tb)
    check("历史消息可拉取", st == 200 and len(hist["messages"]) >= 1 and hist["messages"][-1]["body"] == "你好鲍勃", (st, hist))
    st, rooms_b = req("/api/rooms", token=tb)
    r_b = next(r for r in rooms_b["rooms"] if r["id"] == room)
    check("bob 有 1 条未读", r_b["unread"] == 1, r_b)
    wb.send({"t": "read", "room": room, "id": ma["m"]["id"]})
    time.sleep(0.4)
    st, rooms_b2 = req("/api/rooms", token=tb)
    r_b2 = next(r for r in rooms_b2["rooms"] if r["id"] == room)
    check("已读后未读清零", r_b2["unread"] == 0, r_b2)

    print("[6] 私聊房间")
    st, dm = req("/api/rooms/dm", {"user_id": reg_b["user"]["id"]}, token=ta)
    check("建立私聊", st == 200 and dm.get("room_id"), (st, dm))
    st2, dm2 = req("/api/rooms/dm", {"user_id": reg_b["user"]["id"]}, token=ta)
    check("重复建私聊返回同一间", st2 == 200 and dm2["room_id"] == dm["room_id"], (st2, dm2))

    print("[7] 权限")
    st, _ = req(f"/api/messages?room={room}")
    check("未登录无法读消息", st == 401, st)

    wa.s.close()
    wb.s.close()

    print(f"\n通过 {len(PASS)} / {len(PASS) + len(FAIL)}")
    if FAIL:
        print("失败项：" + ", ".join(FAIL))
        sys.exit(1)


if __name__ == "__main__":
    main()
