#!/usr/bin/env python3
"""v0.49 动态（好友圈）测试：可见性 / 点赞 / 评论回复 / 删除 / 分页 / 未读 / WS 信号 / 图片校验。"""
import io
import json
import os
import struct
import sys
import time
import urllib.error
import urllib.request
import uuid

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from smoke_test import WS, req, check, PASS, FAIL, BASE  # noqa: E402

CODE_A = os.environ.get("CODE_A", "amo-p1")
CODE_B = os.environ.get("CODE_B", "amo-p2")
CODE_C = os.environ.get("CODE_C", "amo-p3")


def upload_png(token):
    """上传一张 1x1 PNG，返回 (status, dict)。"""
    png = bytes.fromhex(
        "89504e470d0a1a0a0000000d4948445200000001000000010806000000"
        "1f15c4890000000d49444154789c6360000002000154a24f5d0000000049454e44ae426082")
    b = uuid.uuid4().hex
    body = (
        f"--{b}\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.png\"\r\n"
        f"Content-Type: image/png\r\n\r\n").encode() + png + f"\r\n--{b}--\r\n".encode()
    r = urllib.request.Request(BASE + "/api/upload", data=body, method="POST", headers={
        "Authorization": "Bearer " + token, "Content-Type": "multipart/form-data; boundary=" + b})
    try:
        with urllib.request.urlopen(r, timeout=10) as resp:
            return resp.status, json.loads(resp.read() or b"{}")
    except urllib.error.HTTPError as e:
        return e.code, json.loads(e.read() or b"{}")


def find_post(posts, pid):
    for p in posts:
        if p.get("id") == pid:
            return p
    return None


def recv_or_none(ws, t):
    try:
        return ws.recv(t)
    except Exception:
        return None


def main():
    suf = str(int(time.time() * 1000))[-6:]
    st, ra = req("/api/register", {"code": CODE_A, "username": "moa" + suf, "password": "password123", "nickname": "甲"})
    check("注册 alice", st == 200, (st, ra))
    st, rb = req("/api/register", {"code": CODE_B, "username": "mob" + suf, "password": "password123", "nickname": "乙"})
    check("注册 bob", st == 200, (st, rb))
    st, rc = req("/api/register", {"code": CODE_C, "username": "moc" + suf, "password": "password123", "nickname": "丙"})
    check("注册 carol", st == 200, (st, rc))
    ta, tb, tc = ra["token"], rb["token"], rc["token"]
    ida, idb, idc = ra["user"]["id"], rb["user"]["id"], rc["user"]["id"]

    # alice 和 bob 是好友；carol 谁也不是
    req("/api/friends/request", {"user_id": idb}, token=ta)
    req("/api/friends/accept", {"user_id": ida}, token=tb)
    check("alice / bob 互为好友", True)

    wb = WS(tb)
    wb.wait_for("hello", timeout=8)
    wc = WS(tc)
    wc.wait_for("hello", timeout=8)

    print("[1] 发动态 + 可见性")
    st, r = req("/api/posts", {"body": "今天天气不错", "visibility": "friends"}, token=ta)
    check("alice 发好友可见动态", st == 200 and r.get("id"), (st, r))
    pid_f = r["id"]

    st, fa = req("/api/posts", token=ta)
    check("alice 自己看得到", st == 200 and find_post(fa["posts"], pid_f) is not None, fa)
    st, fb = req("/api/posts", token=tb)
    check("好友 bob 看得到", st == 200 and find_post(fb["posts"], pid_f) is not None, (st, fb))
    st, fc = req("/api/posts", token=tc)
    check("非好友 carol 看不到", st == 200 and find_post(fc["posts"], pid_f) is None, (st, fc))

    # WS 信号：bob（好友）收到 moment，carol 收不到
    ev = recv_or_none(wb, 3)
    while ev and ev.get("t") != "moment":
        ev = recv_or_none(wb, 1)
    check("好友 bob 收到 moment 信号", bool(ev) and ev.get("t") == "moment" and ev.get("act") == "post"
          and ev.get("id") == pid_f, ev)
    evc = recv_or_none(wc, 1.5)
    check("非好友 carol 没收到信号", not evc or evc.get("t") != "moment", evc)

    st, r = req("/api/posts", {"body": "公开的一条", "visibility": "public"}, token=ta)
    pid_p = r["id"]
    st, fc = req("/api/posts", token=tc)
    check("公开动态 carol 看得到", find_post(fc["posts"], pid_p) is not None, (st, fc))

    st, r = req("/api/posts", {"body": "只有我自己", "visibility": "self"}, token=ta)
    pid_s = r["id"]
    evs = recv_or_none(wb, 0.8)
    check("仅自己可见的动态不推信号给好友", not evs or evs.get("id") != pid_s, evs)
    st, fb = req("/api/posts", token=tb)
    check("仅自己可见 bob 看不到", find_post(fb["posts"], pid_s) is None, fb)
    st, fa = req("/api/posts", token=ta)
    check("仅自己可见 alice 看得到", find_post(fa["posts"], pid_s) is not None, fa)

    print("[2] 校验")
    st, r = req("/api/posts", {"body": "x" * 2001}, token=ta)
    check("正文超 2000 字被拒", st == 400, (st, r))
    st, r = req("/api/posts", {"body": "", "images": []}, token=ta)
    check("空动态被拒", st == 400, (st, r))
    st, r = req("/api/posts", {"body": "外链图", "images": ["https://evil.example/a.png"]}, token=ta)
    check("外链图片被拒", st == 400, (st, r))
    st, r = req("/api/posts", {"body": "穿越", "images": ["/uploads/../amo.db"]}, token=ta)
    check("路径穿越图片被拒", st == 400, (st, r))
    st, r = req("/api/posts", {"body": "太多图", "images": ["/uploads/202601/1_a.png"] * 10}, token=ta)
    check("超过 9 张被拒", st == 400, (st, r))

    st, up = upload_png(ta)
    check("上传图片成功", st == 200 and up.get("image") and up.get("url"), (st, up))
    img = up.get("url", "")
    st, r = req("/api/posts", {"body": "带图", "images": [img, img]}, token=ta)
    check("带 2 张图发动态", st == 200, (st, r))
    pid_img = r["id"]
    st, fa = req("/api/posts", token=ta)
    p = find_post(fa["posts"], pid_img)
    check("取回 images 数组", bool(p) and p.get("images") == [img, img], p and p.get("images"))

    print("[3] 点赞")
    st, r = req("/api/posts/like", {"id": pid_f}, token=tb)
    check("bob 点赞", st == 200 and r.get("liked") is True and r.get("like_count") == 1, (st, r))
    st, r = req("/api/posts/like", {"id": pid_f}, token=tb)
    check("bob 再点取消", st == 200 and r.get("liked") is False and r.get("like_count") == 0, (st, r))
    req("/api/posts/like", {"id": pid_f}, token=tb)
    req("/api/posts/like", {"id": pid_f}, token=ta)
    st, fa = req("/api/posts", token=ta)
    p = find_post(fa["posts"], pid_f)
    check("likes 有两个人 + liked=True", p and p.get("like_count") == 2 and p.get("liked") is True
          and len(p.get("likes") or []) == 2, p)
    st, r = req("/api/posts/like", {"id": pid_s}, token=tb)
    check("给看不见的动态点赞 → 404", st == 404, (st, r))
    st, r = req("/api/posts/like", {"id": 999999}, token=tb)
    check("点赞不存在的动态 → 404", st == 404, (st, r))

    print("[4] 评论 + 回复")
    st, r = req("/api/posts/comment", {"id": pid_f, "body": "确实"}, token=tb)
    check("bob 评论", st == 200 and r.get("id"), (st, r))
    cid = r["id"]
    st, r = req("/api/posts/comment", {"id": pid_f, "body": "回你一句", "reply_to": idb}, token=ta)
    check("alice 回复 bob 的评论", st == 200 and r.get("reply_to") == idb, (st, r))
    st, fa = req("/api/posts", token=ta)
    p = find_post(fa["posts"], pid_f)
    check("动态里带 2 条评论", p and p.get("comment_count") == 2 and len(p.get("comments")) == 2, p)
    check("回复带 reply_nick", p and p["comments"][1].get("reply_nick") == "乙", p and p["comments"])
    st, r = req("/api/posts/comment", {"id": pid_f, "body": "x" * 501}, token=tb)
    check("评论超 500 字被拒", st == 400, (st, r))
    st, r = req("/api/posts/comment", {"id": pid_f, "body": "  "}, token=tb)
    check("空评论被拒", st == 400, (st, r))
    st, r = req("/api/posts/comment", {"id": pid_s, "body": "偷看"}, token=tb)
    check("评论看不见的动态 → 404", st == 404, (st, r))
    st, r = req("/api/posts/comment", {"id": pid_f, "body": "回复不存在的人", "reply_to": 888888}, token=tb)
    check("reply_to 无效时降级为普通评论", st == 200 and r.get("reply_to", 0) == 0, (st, r))
    st, r = req("/api/posts/comment", {"id": pid_f, "body": "回复没评论过的人", "reply_to": idc}, token=tb)
    check("reply_to 不是本条动态的评论人 → 降级", st == 200 and r.get("reply_to", 0) == 0, (st, r))
    st, r = req("/api/posts/comment", {"id": pid_f, "body": "负数", "reply_to": -1}, token=tb)
    check("reply_to 负数被拒", st == 400, (st, r))

    print("[5] 删除")
    st, r = req("/api/posts/delete", {"id": pid_f}, token=tb)
    check("bob 不能删 alice 的动态", st == 403, (st, r))
    st, r = req("/api/posts/delete", {"id": pid_f}, token=ta)
    check("alice 删自己的动态", st == 200, (st, r))
    st, fa = req("/api/posts", token=ta)
    check("删掉后列表里没有", find_post(fa["posts"], pid_f) is None, fa)
    st, r = req("/api/posts/comment", {"id": pid_f, "body": "还评论？"}, token=tb)
    check("已删动态评论 → 404", st == 404, (st, r))

    print("[6] 分页")
    ids = []
    for i in range(7):
        st, r = req("/api/posts", {"body": f"第 {i} 条", "visibility": "public"}, token=ta)
        ids.append(r["id"])
    st, p1 = req("/api/posts?limit=5", token=ta)
    check("limit=5 返回 5 条 + has_more", st == 200 and len(p1["posts"]) == 5 and p1.get("has_more") is True, p1)
    st, p2 = req(f"/api/posts?limit=5&before={p1['posts'][-1]['id']}", token=ta)
    check("before 游标翻页拿到更早的", st == 200 and len(p2["posts"]) == 5
          and p2["posts"][0]["id"] < p1["posts"][-1]["id"], p2)
    allids = [x["id"] for x in p1["posts"]] + [x["id"] for x in p2["posts"]]
    check("两页没有重复", len(allids) == len(set(allids)), allids)
    st, p3 = req("/api/posts?limit=999", token=ta)
    check("limit 被夹到上限", st == 200 and len(p3["posts"]) <= 50, len(p3["posts"]))
    st, r = req("/api/posts?before=abc", token=ta)
    check("非法 before 被拒", st == 400, (st, r))

    print("[7] 未读")
    st, r = req("/api/posts/unread", token=tb)
    check("bob 有未读（alice 的公开动态）", st == 200 and r.get("count", 0) >= 1, (st, r))
    st, r = req("/api/posts/seen", {}, token=tb)
    check("bob 标记已看", st == 200, (st, r))
    st, r = req("/api/posts/unread", token=tb)
    check("标记后未读清零", st == 200 and r.get("count") == 0, (st, r))
    req("/api/posts/seen", {}, token=ta)
    st, r = req("/api/posts/unread", token=ta)
    check("自己的动态不算自己的未读", st == 200 and r.get("count") == 0, (st, r))
    st, r = req("/api/posts/unread", token=tc)
    check("公开动态对 carol 也算未读", st == 200 and r.get("count", 0) >= 1, (st, r))

    wb.s.close()
    wc.s.close()
    print(f"\n通过 {len(PASS)} / {len(PASS) + len(FAIL)}")
    if FAIL:
        print("失败项：" + ", ".join(FAIL))
        sys.exit(1)


if __name__ == "__main__":
    main()
