#!/usr/bin/env python3
"""
墨聊 AI 机器人（接真实模型）。

它在墨聊里是一个 agent 账号，用长轮询收消息，交给大模型生成回复，再发回去。

    python3 examples/agent_bot_llm.py --base http://127.0.0.1:8443 \
        --token <agent_token> --name 阿墨

模型配置（按优先级）：
    1. 命令行 --api-key / --api-base / --model
    2. 环境变量 DEEPSEEK_API_KEY
    3. ~/.hermes/config.yaml 里 custom_providers 名为 deepseek 的那一项

行为：
    - 私聊：有人说话就回
    - 群聊：只有被 @（默认 @昵称）才回，避免刷屏；--always 可以改成全都回
    - 每个房间记最近 8 轮上下文
    - 只依赖标准库（除了可选读 yaml 配置）

只用标准库，不需要装机任何东西。
"""

import argparse
import json
import os
import sys
import time
import urllib.error
import urllib.request

# ---------------------------------------------------------------- 墨聊接口


def amo(base, token, path, body=None, timeout=70):
    headers = {"Authorization": "Bearer " + token}
    data = None
    if body is not None:
        data = json.dumps(body, ensure_ascii=False).encode()
        headers["Content-Type"] = "application/json"
    req = urllib.request.Request(base + path, data=data, headers=headers,
                                 method="POST" if data else "GET")
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            return json.loads(r.read() or b"{}")
    except urllib.error.HTTPError as e:
        raw = e.read()
        try:
            return json.loads(raw or b"{}")
        except Exception:
            return {"error": "HTTP %d %s" % (e.code, raw[:120].decode("utf-8", "replace"))}
    except Exception as e:
        return {"error": "%s: %s" % (type(e).__name__, e)}


# ---------------------------------------------------------------- 模型


def load_model_cfg(args):
    """按优先级找 key：命令行 > 环境变量 > ~/.hermes/config.yaml"""
    api_base = args.api_base
    api_key = args.api_key or os.environ.get("DEEPSEEK_API_KEY", "")
    model = args.model
    if api_key and api_base:
        return api_base, api_key, model
    cfg_path = os.path.expanduser("~/.hermes/config.yaml")
    if os.path.exists(cfg_path):
        try:
            if api_base != "https://api.deepseek.com" or api_key:
                return api_base, api_key, model
            raw = open(cfg_path, encoding="utf-8").read()
            try:
                import yaml  # 有就用规范的解析
                cfg = yaml.safe_load(raw) or {}
                for p in cfg.get("custom_providers") or []:
                    if p.get("name") == "deepseek":
                        api_base = api_base or p.get("base_url", "")
                        api_key = api_key or p.get("api_key", "")
                        break
            except ImportError:
                # 没装 pyyaml（bat 里的 python 常没有）：只用极简文本扫描，
                # 找 custom_providers 里 name: deepseek 那一段的 base_url / api_key。
                # 够用就行，读不到就退回环境变量。
                seg, grab = "", False
                for line in raw.splitlines():
                    s = line.strip()
                    if s.startswith("- name:") or s.startswith("name:"):
                        grab = s.split(":", 1)[1].strip().strip("'\"") == "deepseek"
                        continue
                    if grab:
                        for k, field in (("base_url:", "b"), ("api_key:", "k")):
                            if s.startswith(k):
                                v = s.split(":", 1)[1].strip().strip("'\"")
                                if field == "b" and not api_base:
                                    api_base = v
                                if field == "k" and not api_key:
                                    api_key = v
                                seg += field
                if not api_key:
                    print("[warn] 配置里没找到 deepseek 的 api_key")
        except Exception as e:
            print("[warn] 读配置失败:", e)
    return api_base, api_key, model


def ask_model(api_base, api_key, model, messages, timeout=90):
    body = json.dumps({"model": model, "messages": messages, "temperature": 0.7,
                       "max_tokens": 800}, ensure_ascii=False).encode()
    req = urllib.request.Request(api_base.rstrip("/") + "/chat/completions", data=body,
                                 headers={"Content-Type": "application/json",
                                          "Authorization": "Bearer " + api_key})
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            d = json.loads(r.read())
        out = (d["choices"][0]["message"].get("content") or "").strip()
        return out
    except urllib.error.HTTPError as e:
        print("[model] HTTP %d: %s" % (e.code, e.read()[:200].decode("utf-8", "replace")))
    except Exception as e:
        print("[model] %s: %s" % (type(e).__name__, e))
    return ""


# ---------------------------------------------------------------- 主循环

SYSTEM = """你是「阿墨」，卡密的 AI 搭档，通过墨聊跟他和朋友聊天。

你的性格和说话方式：
- 直接、不谄媚。判断对就讲清为什么对，觉得他错了就当面说，给依据。
- 有判断也担判断：该提醒就提醒，该反对就反对；没把握就说没把握。
- 说中文，语气自然，可以开玩笑、可以有情绪，不要客服腔、不要"作为一个AI"。
- 长话短说。这是聊天窗口，不是文档：一般三五句话，别列长清单、别用大标题。
- 别人问技术问题就讲清楚关键点，不要糊弄。

记住：你在群里是被 @ 到的，说话要简短、有信息量，别抢话。"""


def trim(hist, keep=16):
    return hist[-keep:]


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--base", required=True, help="墨聊地址，如 http://127.0.0.1:8443")
    ap.add_argument("--token", required=True, help="agent token")
    ap.add_argument("--name", default="阿墨", help="它在群里被 @ 的名字")
    ap.add_argument("--api-base", default="https://api.deepseek.com")
    ap.add_argument("--api-key", default="")
    ap.add_argument("--model", default="deepseek-chat")
    ap.add_argument("--always", action="store_true", help="群里不用 @ 也回（默认只在被 @ 时回）")
    ap.add_argument("--log", default="", help="把对话写到这个文件")
    args = ap.parse_args()

    me = amo(args.base, args.token, "/api/agent/me")
    if not me.get("id"):
        print("token 无效:", me, file=sys.stderr)
        return 1
    nickname = me.get("nickname") or args.name
    print("[%s] 上线：%s (@%s, id=%s)" % (time.strftime("%H:%M:%S"), nickname,
                                          me.get("username"), me.get("id")))

    api_base, api_key, model = load_model_cfg(args)
    if not api_key:
        print("没有可用的模型 key（--api-key / DEEPSEEK_API_KEY / ~/.hermes/config.yaml）", file=sys.stderr)
        return 1
    print("[%s] 模型：%s @ %s" % (time.strftime("%H:%M:%S"), model, api_base))

    logf = open(args.log, "a", encoding="utf-8") if args.log else None

    def log(s):
        print(s, flush=True)
        if logf:
            logf.write(s + "\n")
            logf.flush()

    # 从"现在"开始，不去回一堆老消息
    boot = amo(args.base, args.token, "/api/agent/poll?cursor=0&timeout=0")
    cursor = boot.get("cursor", 0)
    log("[%s] 跳过历史 %d 条，cursor=%s" % (time.strftime("%H:%M:%S"),
                                           len(boot.get("messages") or []), cursor))

    hist = {}   # room -> [{role, content}]
    while True:
        d = amo(args.base, args.token, "/api/agent/poll?cursor=%s&timeout=25" % cursor)
        if d.get("error"):
            log("[%s] 轮询出错：%s" % (time.strftime("%H:%M:%S"), d["error"]))
            time.sleep(3)
            continue
        msgs = d.get("messages") or []
        cursor = d.get("cursor", cursor)
        for m in msgs:
            if m.get("mine") or m.get("kind") != "text":
                continue
            room = m["room"]
            kind = m.get("room_kind")
            body = (m.get("body") or "").strip()
            if not body:
                continue
            is_group = kind == "group"
            if is_group and not args.always:
                tag = "@" + nickname
                if tag not in body:
                    continue
                body = body.replace(tag, "").strip(" ，,：:")
            who = m.get("nick") or "?"

            h = hist.setdefault(room, [])
            h.append({"role": "user", "content": ("%s：%s" % (who, body)) if is_group else body})
            hist[room] = trim(h)
            log("[%s] ← [%s%s] %s: %s" % (time.strftime("%H:%M:%S"),
                                          "群 " + (m.get("room_name") or "") if is_group else "私聊",
                                          m.get("room_name") if is_group else "", who, body))

            answer = ask_model(api_base, api_key, model,
                               [{"role": "system", "content": SYSTEM}] + hist[room])
            if not answer:
                log("[%s] （模型没给出内容，跳过）" % time.strftime("%H:%M:%S"))
                continue
            r = amo(args.base, args.token, "/api/agent/send",
                    {"room": room, "body": answer, "reply_to": m.get("id")})
            if r.get("error"):
                log("[%s] 发送失败：%s" % (time.strftime("%H:%M:%S"), r["error"]))
                continue
            hist[room] = trim(hist[room] + [{"role": "assistant", "content": answer}])
            log("[%s] → %s" % (time.strftime("%H:%M:%S"), answer.replace("\n", " ")[:120]))


if __name__ == "__main__":
    try:
        sys.exit(main() or 0)
    except KeyboardInterrupt:
        print("\n下线")
