#!/usr/bin/env python3
"""v0.57（② 电脑执行端 / runner）：配对码 → 机器 token → 反向 WS → 白名单目录里的 op。
测试用一个「假 runner」WS 客户端扮演那台电脑；路径白名单直接测 agent_bridge._in_dir。"""
import base64
import json
import os
import re
import socket
import struct
import sys
import threading
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from smoke_test import req, check, PASS, FAIL, BASE, HOST, PORT  # noqa: E402

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "examples"))
import agent_bridge as ab  # noqa: E402

CODE_A = os.environ.get("CODE_A", "amo-t1")
CODE_B = os.environ.get("CODE_B", "amo-t2")


class MWS:
    """连 /api/machines/connect 的最小 WS 客户端（不带 token，连上后首帧 hello）。"""

    def __init__(self, path="/api/machines/connect"):
        self.s = socket.create_connection((HOST, PORT), timeout=10)
        key = base64.b64encode(os.urandom(16)).decode()
        hs = (f"GET {path} HTTP/1.1\r\nHost: {HOST}:{PORT}\r\nUpgrade: websocket\r\n"
              f"Connection: Upgrade\r\nSec-WebSocket-Key: {key}\r\nSec-WebSocket-Version: 13\r\n\r\n")
        self.s.sendall(hs.encode())
        buf = b""
        while b"\r\n\r\n" not in buf:
            ch = self.s.recv(4096)
            if not ch:
                raise RuntimeError("ws handshake closed")
            buf += ch
        head, _, rest = buf.partition(b"\r\n\r\n")
        if b"101" not in head.split(b"\r\n")[0]:
            raise RuntimeError("ws handshake failed: " + head[:120].decode("latin1"))
        self.buf = rest

    def _read(self, n):
        while len(self.buf) < n:
            ch = self.s.recv(65536)
            if not ch:
                raise RuntimeError("ws closed")
            self.buf += ch
        out, self.buf = self.buf[:n], self.buf[n:]
        return out

    def send(self, obj):
        payload = json.dumps(obj, ensure_ascii=False).encode()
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
        self.s.sendall(bytes(hdr) + bytes(b ^ mask[i % 4] for i, b in enumerate(payload)))

    def recv(self, timeout=6):
        self.s.settimeout(timeout)
        while True:
            b1, b2 = self._read(2)
            op = b1 & 0x0F
            ln = b2 & 0x7F
            if ln == 126:
                ln = struct.unpack(">H", self._read(2))[0]
            elif ln == 127:
                ln = struct.unpack(">Q", self._read(8))[0]
            data = self._read(ln)
            if op == 0x9:
                self.s.sendall(bytes([0x8A, 0x80]) + os.urandom(4))
                continue
            if op == 0x1:
                return json.loads(data.decode("utf-8", "replace"))

    def close(self):
        try:
            self.s.close()
        except Exception:
            pass


class FakeRunner(threading.Thread):
    """扮演那台电脑：收到 op 就按规则回 op_result。"""

    def __init__(self, ws, handler):
        super().__init__(daemon=True)
        self.ws = ws
        self.handler = handler
        self.ops = []
        self.stop = False

    def run(self):
        while not self.stop:
            try:
                msg = self.ws.recv(30)
            except Exception:
                break
            if not msg:
                continue
            if msg.get("t") == "op":
                self.ops.append(msg)
                res = self.handler(msg)
                res["t"] = "op_result"
                res["id"] = msg.get("id")
                try:
                    self.ws.send(res)
                except Exception:
                    break


def main():
    suf = str(int(time.time()))[-4:]
    st, ra = req("/api/register", {"code": CODE_A, "username": "ma" + suf, "password": "password123", "nickname": "爱丽丝"})
    check("注册 a", st == 200, (st, ra))
    time.sleep(1.1)
    st, rb = req("/api/register", {"code": CODE_B, "username": "mb" + suf, "password": "password123", "nickname": "鲍勃"})
    check("注册 b", st == 200, (st, rb))
    ta, tb = ra["token"], rb["token"]
    st, ag = req("/api/agents", {"nickname": "小墨" + suf}, token=ta)
    atok = ag["token"]
    st, agb = req("/api/agents", {"nickname": "阿默" + suf}, token=tb)
    atok_b = agb["token"]

    print("[1] 配对码")
    st, r = req("/api/machines/pairing", {"name": "台式机"})
    check("未登录不能生成配对码 401", st == 401, st)
    st, p = req("/api/machines/pairing", {"name": "台式机"}, token=ta)
    code = p.get("code") or ""
    check("生成配对码 XXXX-XXXX", st == 200 and bool(re.match(r"^[A-Z0-9]{4}-[A-Z0-9]{4}$", code)), (st, p))
    check("有效期约 10 分钟", abs((p.get("expires_at") or 0) - (int(time.time()) + 600)) <= 5, p.get("expires_at"))
    st, r = req("/api/machines/pair", {"code": "ZZZZ-ZZZZ", "dir": "x", "host": "h"})
    check("错码 404", st == 404, (st, r))
    # 小写、没横杠也认
    messy = code.replace("-", "").lower()
    st, pr = req("/api/machines/pair", {"code": messy, "dir": "D:/amo-work", "host": "testhost"})
    mid, mTok = pr.get("machine_id"), pr.get("token") or ""
    check("配对成功：拿到机器 token (agm_…)", st == 200 and bool(mid) and mTok.startswith("agm_"), (st, pr))
    st, r = req("/api/machines/pair", {"code": code, "dir": "x", "host": "h"})
    check("配对码一次性：再用 404", st == 404, (st, r))
    st, ls = req("/api/machines", token=ta)
    ms = ls.get("machines") or []
    check("我的电脑列表有它，且离线", len(ms) == 1 and ms[0]["id"] == mid and ms[0]["online"] is False and ms[0]["dir"] == "D:/amo-work", ms)
    st, lsb = req("/api/machines", token=tb)
    check("b 看不到 a 的电脑", (lsb.get("machines") or []) == [], lsb)

    print("[2] 反向 WS：hello 鉴权")
    wbad = MWS()
    wbad.send({"t": "hello", "token": "agm_bad"})
    m = wbad.recv(5)
    check("错的机器 token → error", bool(m) and m.get("t") == "error", m)
    wbad.close()

    def handler(msg):
        op = msg.get("op")
        if op == "exec":
            cmd = msg.get("cmd") or ""
            if "boom" in cmd:
                return {"ok": True, "exit_code": 2, "stdout": "", "stderr": "boom!"}
            if "escape" in cmd:
                return {"ok": False, "error": "路径越界：只能动 D:/amo-work 里面的东西"}
            return {"ok": True, "exit_code": 0, "stdout": "hello\n", "stderr": "", "cwd": msg.get("cwd") or ""}
        if op == "read_file":
            return {"ok": True, "content": "file-content", "size": 12, "truncated": False}
        if op == "write_file":
            return {"ok": True, "bytes": len(msg.get("content") or "")}
        if op == "list_files":
            return {"ok": True, "entries": [{"name": "a.txt", "dir": False, "size": 3}]}
        return {"ok": False, "error": "unknown"}

    ws = MWS()
    ws.send({"t": "hello", "token": mTok})
    m = ws.recv(5)
    check("正确的 token → welcome", bool(m) and m.get("t") == "welcome" and m.get("id") == mid, m)
    time.sleep(0.3)
    st, ls = req("/api/machines", token=ta)
    check("连上后列表里显示在线", (ls.get("machines") or [{}])[0].get("online") is True, ls)
    fr = FakeRunner(ws, handler)
    fr.start()

    print("[3] agent 调电脑（op）")
    st, r = req("/api/agent/exec", {"cmd": "echo hello"}, token=atok)
    check("exec 成功带回 stdout / exit_code", st == 200 and r.get("ok") is True and "hello" in (r.get("stdout") or "")
          and r.get("exit_code") == 0 and r.get("machine_id") == mid, (st, r))
    check("op 真的带着 cwd 校验交给 runner", fr.ops and fr.ops[-1].get("op") == "exec" and fr.ops[-1].get("cmd") == "echo hello", fr.ops[-1:] if fr.ops else None)
    st, r = req("/api/agent/exec", {"cmd": "boom"}, token=atok)
    check("非零退出码原样带回", st == 200 and r.get("ok") is True and r.get("exit_code") == 2 and "boom" in (r.get("stderr") or ""), r)
    st, r = req("/api/agent/exec", {"cmd": "escape ../"}, token=atok)
    check("runner 说越界 → ok:false + 原话", st == 200 and r.get("ok") is False and "路径越界" in (r.get("error") or ""), r)
    st, r = req("/api/agent/exec", {"cmd": ""}, token=atok)
    check("空命令 400", st == 400, (st, r))
    st, r = req("/api/agent/fs/write", {"path": "notes/a.txt", "content": "你好"}, token=atok)
    check("fs/write 通", st == 200 and r.get("ok") is True and r.get("bytes") == 2, r)
    st, r = req("/api/agent/fs/read", {"path": "notes/a.txt"}, token=atok)
    check("fs/read 通", st == 200 and r.get("ok") is True and r.get("content") == "file-content", r)
    st, r = req("/api/agent/fs/list", {"path": ""}, token=atok)
    check("fs/list 通", st == 200 and r.get("ok") is True and (r.get("entries") or [{}])[0].get("name") == "a.txt", r)
    st, r = req("/api/agent/machines", token=atok)
    check("agent 能看到主人的电脑 + 在线", st == 200 and any(m.get("id") == mid and m.get("online") for m in (r.get("machines") or [])), r)
    # 别人的 agent 调不到 a 的电脑（他自己名下没有电脑）
    st, r = req("/api/agent/exec", {"cmd": "echo hi"}, token=atok_b)
    check("b 的 AI 调不到 a 的电脑 400", st == 400 and "不在线" in (r.get("error") or ""), (st, r))
    st, r = req("/api/agent/exec", {"cmd": "echo hi", "machine_id": mid}, token=atok_b)
    check("b 的 AI 指定 a 的机器 id → 400", st == 400, (st, r))

    print("[4] 断线 / 删除")
    fr.stop = True
    ws.close()
    time.sleep(0.8)
    st, ls = req("/api/machines", token=ta)
    check("断开后列表显示离线", (ls.get("machines") or [{}])[0].get("online") is False, ls)
    st, r = req("/api/agent/exec", {"cmd": "echo hi"}, token=atok)
    check("离线后 exec 400「电脑不在线」", st == 400 and "不在线" in (r.get("error") or ""), (st, r))
    st, r = req("/api/machines/delete", {"id": mid}, token=tb)
    check("b 删不了 a 的电脑 404", st == 404, (st, r))
    st, r = req("/api/machines/delete", {"id": mid}, token=ta)
    check("a 删除电脑", st == 200, (st, r))
    st, ls = req("/api/machines", token=ta)
    check("删完列表空了", (ls.get("machines") or []) == [], ls)

    print("[5] 白名单目录（agent_bridge._in_dir）")
    wd = os.path.abspath("./amo-runner-wd")
    os.makedirs(wd, exist_ok=True)
    check("目录内相对路径 OK", ab._in_dir(wd, "a.txt").startswith(os.path.realpath(wd)))
    check("空路径 = 目录根", ab._in_dir(wd, "") == os.path.realpath(wd))
    check("子目录 OK", ab._in_dir(wd, "sub/b.txt").startswith(os.path.realpath(wd) + os.sep))
    bad = 0
    try:
        ab._in_dir(wd, "../outside.txt")
    except ValueError:
        bad += 1
    check("../ 越界被拒", bad == 1)
    bad = 0
    try:
        ab._in_dir(wd, "C:/Windows/win.ini")
    except ValueError:
        bad += 1
    check("绝对路径在目录外被拒", bad == 1)
    # 符号链接跑出去
    link = os.path.join(wd, "evil")
    try:
        if os.path.lexists(link):
            os.remove(link)
        os.symlink(os.path.abspath("."), link)
        bad = 0
        try:
            ab._in_dir(wd, "evil/x.txt")
        except ValueError:
            bad += 1
        check("符号链接跑出目录被拒", bad == 1)
        os.remove(link)
    except OSError as e:
        print("  skip 符号链接测试（系统不让建 symlink）：", e)

    import shutil
    shutil.rmtree(wd, ignore_errors=True)
    print(f"\n通过 {len(PASS)} / {len(PASS) + len(FAIL)}")
    if FAIL:
        print("失败项：" + ", ".join(FAIL))
        sys.exit(1)


if __name__ == "__main__":
    main()
