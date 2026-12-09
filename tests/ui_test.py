#!/usr/bin/env python3
"""前端交互测试：两个浏览器真人对聊，验证实时性 / 未读 / 在线状态"""
import os
import sys

from playwright.sync_api import sync_playwright

BASE = "http://127.0.0.1:8443/"
OUT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", "shots"))
PASS, FAIL = [], []


def check(name, cond, extra=""):
    (PASS if cond else FAIL).append(name)
    print(("  ok   " if cond else "  FAIL ") + name + (f"  <- {extra}" if extra and not cond else ""))


def login(page, user, pwd="password123"):
    page.goto(BASE, wait_until="networkidle")
    page.fill("#liUser", user)
    page.fill("#liPass", pwd)
    page.click("#formLogin button")
    page.wait_for_selector("#app:not(.hidden)", timeout=10000)
    page.wait_for_timeout(600)


def open_room(page, name):
    mobile = (page.viewport_size or {}).get("width", 1280) <= 760
    if mobile and page.evaluate("document.body.classList.contains('chat-open')"):
        page.click("#btnBack")
        page.wait_for_timeout(350)
    page.locator(".room", has_text=name).first.click()
    page.wait_for_timeout(500)


with sync_playwright() as p:
    browser = p.chromium.launch(channel="msedge", headless=True)
    ctx_a = browser.new_context(viewport={"width": 1280, "height": 860}, device_scale_factor=2)
    ctx_b = browser.new_context(viewport={"width": 390, "height": 844}, device_scale_factor=3,
                                is_mobile=True, has_touch=True)
    a = ctx_a.new_page()
    b = ctx_b.new_page()

    print("[1] 两个用户登录")
    login(a, "kami")
    login(b, "xiaoman")
    check("A 进入主界面", a.locator("#app").is_visible())
    check("B 进入主界面", b.locator("#app").is_visible())

    print("[2] 实时收发")
    open_room(a, "夜猫子")
    open_room(b, "夜猫子")
    a.fill("#input", "前端测试：A 发给 B")
    a.press("#input", "Enter")
    try:
        b.wait_for_selector("text=前端测试：A 发给 B", timeout=6000)
        check("B 实时收到 A 的消息", True)
    except Exception as e:
        check("B 实时收到 A 的消息", False, str(e)[:80])

    b.fill("#input", "前端测试：B 回复 A")
    b.press("#input", "Enter")
    try:
        a.wait_for_selector("text=前端测试：B 回复 A", timeout=6000)
        check("A 实时收到 B 的回复", True)
    except Exception as e:
        check("A 实时收到 B 的回复", False, str(e)[:80])

    print("[3] 在线状态")
    sub = a.inner_text("#chatSub")
    check("A 看到群里有人在线", ("在线" in sub) and ("0 在线" not in sub), sub)

    print("[4] 未读角标")
    open_room(b, "阿墨")  # B 切到跟 kami 的私聊（显示的是对方昵称）
    a.fill("#input", "前端测试：未读验证")
    a.press("#input", "Enter")
    b.wait_for_timeout(1200)
    badge = b.locator(".room", has_text="夜猫子").locator(".badge")
    check("B 在别的会话时收到未读角标", badge.count() > 0 and badge.first.inner_text().isdigit(),
          badge.first.inner_text() if badge.count() else "无 badge")

    print("[5] 输入框状态")
    check("发完消息输入框清空", a.input_value("#input") == "")

    print("[6] 换行与 Enter")
    a.fill("#input", "第一行")
    a.press("#input", "Shift+Enter")
    a.type("#input", "第二行")
    v = a.input_value("#input")
    check("Shift+Enter 换行不发送", "\n" in v, repr(v))
    a.fill("#input", "")

    print("[7] 截图")
    open_room(a, "夜猫子")
    a.wait_for_timeout(600)
    a.screenshot(path=os.path.join(OUT, "08-ui-desktop.png"))
    open_room(b, "夜猫子")
    b.wait_for_timeout(600)
    b.screenshot(path=os.path.join(OUT, "09-ui-mobile.png"))
    check("截图产出", os.path.exists(os.path.join(OUT, "08-ui-desktop.png")))

    browser.close()

print(f"\n通过 {len(PASS)} / {len(PASS) + len(FAIL)}")
if FAIL:
    print("失败：" + ", ".join(FAIL))
    sys.exit(1)
