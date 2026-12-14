#!/usr/bin/env python3
"""v0.59：语音转写（AI 能「听」语音）
服务端：POST /api/agent/transcribe 写 meta.voice.text + patch 广播 + context 里出现 [语音] 文字；
bridge：transcribe_voice() 用 faster-whisper 真转一段 SAPI 合成的中文语音（装了模型才有，没装跳过）。
"""
import json
import os
import subprocess
import sys
import tempfile
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from smoke_test import WS, req, check, PASS, FAIL, BASE  # noqa: E402

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "examples"))

CODE_A = os.environ.get("CODE_A", "amo-t1")
CODE_B = os.environ.get("CODE_B", "amo-t2")
SENTENCE = "阿墨，帮我看看今天的日程，晚上八点要开会"


def make_wav(text):
    """用 Windows SAPI 合成一句中文语音 → 返回 wav 字节；不是 Windows / 没中文语音就返回 b""。"""
    ps = (
        "Add-Type -AssemblyName System.Speech\n"
        "$s = New-Object System.Speech.Synthesis.SpeechSynthesizer\n"
        "try { $s.SelectVoiceByHints([System.Speech.Synthesis.VoiceGender]::Female, "
        "[System.Speech.Synthesis.VoiceAge]::Adult, 0, [System.Globalization.CultureInfo]::GetCultureInfo('zh-CN')) } catch {}\n"
        "$s.SetOutputToWaveFile($env:AMO_WAV_OUT)\n"
        "$s.Speak($env:AMO_WAV_TEXT)\n"
        "$s.Dispose()\n"
    )
    fd, ps1 = tempfile.mkstemp(suffix=".ps1")
    wav = ps1[:-1] + ".wav"
    try:
        with os.fdopen(fd, "w", encoding="utf-8-sig") as f:
            f.write(ps)
        env = dict(os.environ, AMO_WAV_OUT=wav, AMO_WAV_TEXT=text)
        subprocess.run(["powershell", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", ps1],
                       env=env, capture_output=True, timeout=60)
        if os.path.exists(wav) and os.path.getsize(wav) > 2000:
            return open(wav, "rb").read()
        return b""
    finally:
        for p in (ps1, wav):
            try:
                os.remove(p)
            except OSError:
                pass


def upload_audio(token, name, data):
    import urllib.error, urllib.request
    boundary = "----amoSttTestBoundary"
    body = (("--%s\r\nContent-Disposition: form-data; name=\"file\"; filename=\"%s\"\r\n"
             "Content-Type: audio/wav\r\n\r\n" % (boundary, name)).encode() + data +
            ("\r\n--%s--\r\n" % boundary).encode())
    r = urllib.request.Request(BASE + "/api/upload", data=body, method="POST", headers={
        "Authorization": "Bearer " + token, "Content-Type": "multipart/form-data; boundary=" + boundary})
    try:
        with urllib.request.urlopen(r, timeout=15) as resp:
            return resp.status, json.loads(resp.read() or b"{}")
    except urllib.error.HTTPError as e:
        return e.code, json.loads(e.read() or b"{}")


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


def main():
    suf = str(int(time.time()))[-4:]
    st, ra = req("/api/register", {"code": CODE_A, "username": "sttalice" + suf,
                                   "password": "password123", "nickname": "爱丽丝"})
    check("注册 alice", st == 200, (st, ra))
    time.sleep(1.1)
    st, rb = req("/api/register", {"code": CODE_B, "username": "sttbob" + suf,
                                   "password": "password123", "nickname": "鲍勃"})
    check("注册 bob", st == 200, (st, rb))
    ta, tb = ra["token"], rb["token"]
    ida, idb = ra["user"]["id"], rb["user"]["id"]
    req("/api/friends/request", {"user_id": idb}, token=ta)
    req("/api/friends/accept", {"user_id": ida}, token=tb)
    st, ag = req("/api/agents", {"nickname": "小墨" + suf}, token=ta)
    check("建 AI", st == 200 and ag.get("token"), (st, ag))
    atok, aid = ag["token"], ag["id"]
    st, grp = req("/api/rooms/group", {"name": "转写群", "members": [idb, aid]}, token=ta)
    check("建群并把 AI 拉进来", st == 200 and grp.get("room_id"), (st, grp))
    room = grp["room_id"]
    st, ag2 = req("/api/agents", {"nickname": "路人AI" + suf}, token=ta)
    atok2 = ag2["token"]

    print("[1] 上传一段真的中文语音并作为语音消息发出")
    wav = make_wav(SENTENCE)
    have_wav = bool(wav)
    check("SAPI 合成 wav（Windows 中文语音）", have_wav, len(wav))
    payload = wav if have_wav else b"\x1aE\xdf\xa3fake-webm-bytes" * 30
    st, up = upload_audio(ta, "voice.wav" if have_wav else "voice.webm", payload)
    url = up.get("url") or ""
    check("上传成功", st == 200 and url.startswith("/uploads/"), (st, up))
    wsb = WS(tb)
    wsb.send({"t": "ready"})
    time.sleep(0.3)
    wsa = WS(ta)
    wsa.send({"t": "ready"})
    time.sleep(0.2)
    wsa.send({"t": "send", "room": room, "kind": "voice", "body": url, "temp": "v-stt",
              "duration": 3000, "wave": "[10,30,60,80,40]"})
    got = recv_until(wsb, lambda x: x.get("t") == "msg" and x["m"].get("temp") == "v-stt")
    check("bob 收到语音", bool(got), None)
    vid = got["m"]["id"] if got else 0

    print("[2] agent 把转写贴回来 → meta.voice.text + patch 广播")
    text = "转写测试：八点开会"
    st, r = req("/api/agent/transcribe", {"id": vid, "text": "  " + text + "  "}, token=atok)
    check("POST /api/agent/transcribe 200", st == 200 and r.get("ok"), (st, r))
    patch = recv_until(wsb, lambda x: x.get("t") == "patch" and x["m"].get("id") == vid)
    check("房间收到 patch（meta.voice.text 出现）",
          bool(patch) and json.loads(patch["m"].get("meta") or "{}").get("voice", {}).get("text") == text, None)
    if patch:
        vj = json.loads(patch["m"]["meta"])["voice"]
        check("ms/wave 没被覆盖", vj.get("ms") == 3000 and vj.get("wave") == [10, 30, 60, 80, 40], vj)
    st, lst = req("/api/messages?room=%d&after=0&limit=50" % room, token=tb)
    msgs = lst if isinstance(lst, list) else (lst.get("messages") or [])
    one = [x for x in msgs if x.get("id") == vid]
    check("库里 meta.voice.text 存下来了",
          bool(one) and json.loads(one[0].get("meta") or "{}")["voice"].get("text") == text, None)

    print("[3] agent context 里能读到转写（AI 的提示词里有这句）")
    st, ctx = req("/api/agent/context?room=%d&limit=10" % room, token=atok)
    hint = ctx.get("prompt_hint") or ""
    check("prompt_hint 里出现 [语音] + 转写文字", ("[语音] " + text) in hint, hint[-200:])

    print("[4] 越权与脏参数")
    st, r = req("/api/agent/transcribe", {"id": vid, "text": "hi"})
    check("没带 token 401", st == 401, st)
    st, r = req("/api/agent/transcribe", {"id": vid, "text": "   "}, token=atok)
    check("空转写 400", st == 400, (st, r))
    st, r = req("/api/agent/transcribe", {"id": vid, "text": "x" * 3000}, token=atok)
    check("超长转写被截到 1000 字", st == 200 and len(r.get("text") or "") == 1000, (st, len(r.get("text") or "")))
    req("/api/agent/transcribe", {"id": vid, "text": text}, token=atok)  # 复原成短文本
    st, r = req("/api/agent/transcribe", {"id": 99999999, "text": "x"}, token=atok)
    check("不存在的消息 404", st == 404, (st, r))
    st, r = req("/api/agent/transcribe", {"id": vid, "text": "x"}, token=atok2)
    check("不在群里的 AI 403", st == 403, (st, r))
    st, r = req("/api/agent/transcribe", {"id": vid, "text": "x"}, token=tb)
    check("普通用户 token 不能调 401", st == 401, (st, r))
    # 文本消息也不是语音：不能写
    wsa.send({"t": "send", "room": room, "kind": "text", "body": "普通文本", "temp": "txt-1"})
    gm = recv_until(wsb, lambda x: x.get("t") == "msg" and x["m"].get("temp") == "txt-1")
    tid = gm["m"]["id"] if gm else 0
    st, r = req("/api/agent/transcribe", {"id": tid, "text": "想改文本消息"}, token=atok)
    check("对文本消息转写 404（只认语音）", st == 404, (st, r))
    st, lst = req("/api/messages?room=%d&after=0&limit=50" % room, token=tb)
    msgs = lst if isinstance(lst, list) else (lst.get("messages") or [])
    tmsg = [x for x in msgs if x.get("id") == tid]
    check("文本消息的 meta 没被改", bool(tmsg) and not (tmsg[0].get("meta") or ""), tmsg[0].get("meta") if tmsg else None)

    print("[5] bridge 的真转写（faster-whisper，没有库/模型就跳过）")
    try:
        import agent_bridge as ab
    except Exception as e:
        ab = None
        print("  (import agent_bridge 失败：%s)" % e)
    if ab and have_wav:
        try:
            import faster_whisper  # noqa: F401
            have_lib = True
        except Exception:
            have_lib = False
        if not have_lib:
            print("  (没装 faster-whisper，跳过真转写)")
        else:
            t0 = time.time()
            got_text = ab.transcribe_voice(BASE, url, atok)
            dt = time.time() - t0
            check("真转写非空（%.1fs）：%s" % (dt, got_text[:40]), bool(got_text), got_text)
            check("听出了「日程」和「开会」（SAPI 音色不是真人，substring 就算过）",
                  ("日程" in got_text or "日成" in got_text) and ("开会" in got_text or "开绘" in got_text), got_text)
            check("转写不花太久（<30s）", dt < 30, dt)
    wsa.s.close()
    wsb.s.close()
    print("\n结果：通过 %d / %d" % (len(PASS), len(PASS) + len(FAIL)))
    sys.exit(0 if not FAIL else 1)


if __name__ == "__main__":
    main()
