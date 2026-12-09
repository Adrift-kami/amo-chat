#!/usr/bin/env python3
"""用本机 Edge 给墨聊截图（桌面 + 手机两种视口）"""
import os
import sys
import time

from playwright.sync_api import sync_playwright

BASE = "http://127.0.0.1:8443/"
OUT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", "shots"))
os.makedirs(OUT, exist_ok=True)


def login(page, user="kami", pwd="password123"):
    page.goto(BASE, wait_until="networkidle")
    page.fill("#liUser", user)
    page.fill("#liPass", pwd)
    page.click("#formLogin button")
    page.wait_for_selector("#app:not(.hidden)", timeout=8000)
    page.wait_for_timeout(700)


def shot_desktop(p):
    b = p.chromium.launch(channel="msedge", headless=True)
    ctx = b.new_context(viewport={"width": 1440, "height": 900}, device_scale_factor=2)
    page = ctx.new_page()

    page.goto(BASE, wait_until="networkidle")
    page.wait_for_timeout(400)
    page.screenshot(path=os.path.join(OUT, "01-login.png"))

    login(page)
    page.screenshot(path=os.path.join(OUT, "02-empty.png"))

    # 进群，等消息加载
    page.click(".room >> nth=0")
    page.wait_for_timeout(900)
    page.screenshot(path=os.path.join(OUT, "03-group.png"))

    # 私聊
    rooms = page.query_selector_all(".room")
    if len(rooms) > 1:
        rooms[1].click()
        page.wait_for_timeout(700)
        page.screenshot(path=os.path.join(OUT, "04-dm.png"))

    # 新建会话面板
    page.click("#btnNew")
    page.wait_for_timeout(500)
    page.screenshot(path=os.path.join(OUT, "05-newchat.png"))

    b.close()


def shot_mobile(p):
    b = p.chromium.launch(channel="msedge", headless=True)
    ctx = b.new_context(
        viewport={"width": 390, "height": 844},
        device_scale_factor=3,
        is_mobile=True,
        has_touch=True,
        user_agent="Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1",
    )
    page = ctx.new_page()
    login(page)
    page.wait_for_timeout(400)
    page.screenshot(path=os.path.join(OUT, "06-mobile-list.png"))

    page.click(".room >> nth=0")
    page.wait_for_timeout(900)
    page.screenshot(path=os.path.join(OUT, "07-mobile-chat.png"))
    b.close()


with sync_playwright() as p:
    shot_desktop(p)
    shot_mobile(p)

for f in sorted(os.listdir(OUT)):
    print(f, os.path.getsize(os.path.join(OUT, f)))
