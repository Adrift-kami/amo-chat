#!/usr/bin/env python3
"""v0.63：Markdown 渲染测试
Playwright 断言 DOM：粗体/斜体/删除线/行内码/代码块/标题/列表/引用/表格卡片/链接/@提及
+ 表格折叠（>10 行折 8 行 + 查看全部）+ 复制 + 链接不外跳（window.open 被拦截）
+ XSS：HTML 标签原样当文本 + 纯文本消息老路径回归 + 话题面板同样渲染。
跑法：BASE=http://127.0.0.1:9556 HOST=127.0.0.1 PORT=9556 CODE_A=... CODE_B=... python markdown_test.py（59 项）
"""
import json
import os
import sys
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from smoke_test import WS, req, check, PASS, FAIL, BASE  # noqa: E402
from playwright.sync_api import sync_playwright  # noqa: E402

CODE_A = os.environ.get("CODE_A", "amo-m1")
CODE_B = os.environ.get("CODE_B", "amo-m2")

M1 = """## 今晚部署计划

已确认 **v0.63** 的三件事：

1. Markdown 渲染（`fillBubble`）
2. 表格卡片：横向滚动 + 首列冻结
3. 代码块：带语言标签和复制按钮

> 注：纯文本消息还是走老路径，避免回归。

详见 https://example.com/docs 或看代码：

```js
function hello(name) {
  return `你好，${name}`;
}
```

- 第一项
  - 子项 A
  - 子项 B
- 第二项"""

M2 = """| 模块 | 文件 | 改动 | 行数 |
| --- | --- | :---: | ---: |
| Markdown | `web/app.js` | 新增渲染器 | 380 |
| 表格 | `web/style.css` | 卡片样式 | 42 |
| 测试 | `tests/md_test.py` | 新用例 | 120 |"""

M3 = ("| # | 名字 | 说明 |\n| --- | --- | --- |\n" +
      "\n".join("| %d | 条目 %d | 这是第 %d 行的说明文字，稍微长一点看看换行 |" % (i, i, i) for i in range(1, 13)))

M4 = "@爱丽丝 帮我看下 **粗体**、*斜体*、~~删除~~ 和 `行内代码`，还有 [官网](https://example.com) 和裸链接 https://amo.example.org/x?a=1。"

M5 = "普通的一段话，没有 markdown。@鲍勃 你好！"

M6 = "**安全** <img src=x onerror=alert(1)> <script>alert(1)</script>"

M_THREAD = "**话题粗体** 和 `tcode`"

M7 = "第一段\n\n---\n\n第二段"
# 不合法 info 的围栏（里面有同种围栏字符）→ 按普通文本显示，内容不能丢
M8 = "```bad lang\n不会丢的一行"
M9 = "```oops `tick`\n仍然在"
# 表格单元格里的转义竖线 / 行内码中的竖线
M10 = "| 表达式 | 含义 |\n| --- | --- |\n| `a\\|b` | 位或 |\n| x \\| y | 转义竖线 |"

# 中文紧贴 *斜体*（没有空格）
M11 = "中文*斜体*中文 和 **粗体**相邻"
# 宽表：手机上必须横向滚动
M12 = ("| 栏目一 | 栏目二 | 栏目三 | 栏目四 | 栏目五 | 栏目六 | 栏目七 | 栏目八 |\n" +
       "| --- | --- | --- | --- | --- | --- | --- | --- |\n" +
       "| 数据一 | 数据二 | 数据三 | 数据四 | 数据五 | 数据六 | 数据七 | 数据八 |")
# CRLF 换行 + 分隔线
M13 = "第一段\r\n\r\n---\r\n\r\n第二段"
# 单元格：代码范围里双反斜杠+竖线 / 裸竖线，都不该拆列
M14 = "| 代码 | 备注 |\n| --- | --- |\n| `a\\\\|b` | 双反斜杠 |\n| `c|d` | 裸竖线 |"


def main():
    suf = str(int(time.time()))[-4:]
    st, ra = req("/api/register", {"code": CODE_A, "username": "mdalice" + suf, "password": "password123", "nickname": "爱丽丝"})
    check("注册 alice", st == 200, (st, ra))
    time.sleep(1.1)
    st, rb = req("/api/register", {"code": CODE_B, "username": "mdbob" + suf, "password": "password123", "nickname": "鲍勃"})
    check("注册 bob", st == 200, (st, rb))
    ta, tb = ra["token"], rb["token"]
    ida, idb = ra["user"]["id"], rb["user"]["id"]
    req("/api/friends/request", {"user_id": idb}, token=ta)
    req("/api/friends/accept", {"user_id": ida}, token=tb)
    st, ag = req("/api/agents", {"nickname": "小墨" + suf}, token=ta)
    check("建 AI", st == 200, (st, ag))
    atok, aid = ag["token"], ag["id"]
    st, grp = req("/api/rooms/group", {"name": "Markdown 群", "members": [idb, aid]}, token=ta)
    check("建群", st == 200, (st, grp))
    room = grp["room_id"]

    print("[1] 准备：agent 发 6 条（5 条 markdown + 1 条纯文本）+ 1 条话题回复")
    for body in (M1, M2, M3, M4, M5, M6, M7, M8, M9, M10, M11, M12, M13, M14):
        st, r = req("/api/agent/send", {"room": room, "body": body}, token=atok)
        check("agent 发送成功(%d 字)" % len(body), st == 200, (st, r))
    st, d = req("/api/messages?room=%d&limit=50" % room, token=ta)
    msgs = d.get("messages") or []
    check("拉到 14 条", len(msgs) == 14, len(msgs))
    root_id = msgs[0]["id"] if msgs else 0
    wsa = WS(ta)
    wsa.send({"t": "ready"})
    time.sleep(0.3)
    wsa.send({"t": "send", "room": room, "kind": "text", "body": M_THREAD, "temp": "thmd1", "thread": root_id})
    time.sleep(0.8)
    try:
        wsa.s.close()
    except Exception:
        pass

    print("[2] 浏览器渲染断言")
    with sync_playwright() as p:
        b = p.chromium.launch(channel="msedge", headless=True)
        ctx = b.new_context(viewport={"width": 1100, "height": 1000}, device_scale_factor=2)
        ctx.grant_permissions(["clipboard-read", "clipboard-write"])
        pg = ctx.new_page()
        errs = []
        pg.on("pageerror", lambda e: errs.append(str(e)))
        pg.add_init_script("window.__amoOpened = []; window.open = function (u) { window.__amoOpened.push(u); return {}; };")
        pg.goto(BASE + "/", wait_until="networkidle")
        pg.fill("#liUser", "mdalice" + suf)
        pg.fill("#liPass", "password123")
        pg.click("#formLogin button")
        pg.wait_for_selector("#app:not(.hidden)", timeout=10000)
        pg.wait_for_timeout(600)
        pg.locator(".room", has_text="Markdown 群").first.click()
        pg.wait_for_timeout(900)

        q = lambda js: pg.evaluate(js)
        check("没有 JS 报错", not errs, errs)
        check("13 条走 markdown 渲染（纯文本那条没有 md-on）", q("document.querySelectorAll('.bubble.md-on').length") == 13,
              q("document.querySelectorAll('.bubble.md-on').length"))
        check("标题 md-h2 = 今晚部署计划", q("document.querySelector('.md-h2') && document.querySelector('.md-h2').textContent") == "今晚部署计划",
              q("document.querySelector('.md-h') && document.querySelector('.md-h').className"))
        check("引用块 md-quote", q("document.querySelectorAll('.md-quote').length") == 1)
        check("列表 3 个（ol + ul + 嵌套 ul）", q("document.querySelectorAll('.md-list').length") == 3,
              q("document.querySelectorAll('.md-list').length"))
        check("嵌套列表里有「子项 A」", "子项 A" in q("[...document.querySelectorAll('.md-list li')].map(x=>x.textContent).join('|')"))
        check("粗体 4 处（含中文紧贴的 **粗体**）", q("document.querySelectorAll('.bubble strong').length") == 4,
              q("document.querySelectorAll('.bubble strong').length"))
        ems = q("[...document.querySelectorAll('.bubble em')].map(x=>x.textContent)")
        check("斜体 2 处（含中文紧贴的 *斜体*）", ems == ["斜体", "斜体"], ems)
        check("删除线 1 处", q("document.querySelectorAll('.bubble del').length") == 1)
        check("行内码 9 处", q("document.querySelectorAll('.md-ic').length") == 9,
              q("document.querySelectorAll('.md-ic').length"))
        check("代码块 2 个（``` 围栏 + 带空格的 info「bad lang」也能开块，内容不丢）",
              q("document.querySelectorAll('.md-code pre').length") == 2 and
              "function hello(name)" in q("document.querySelector('.md-code pre').textContent") and
              "不会丢的一行" in q("[...document.querySelectorAll('.md-code pre')][1].textContent"),
              q("[...document.querySelectorAll('.md-code pre')].map(x=>x.textContent)"))
        check("代码块头有语言 js / bad + 复制按钮",
              q("[...document.querySelectorAll('.md-clang')].map(x=>x.textContent)") == ["js", "bad"] and
              q("document.querySelector('.md-code .md-copy').textContent") == "复制")
        check("分隔线 md-hr = 2（含 CRLF 换行那条）", q("document.querySelectorAll('.md-hr').length") == 2,
              q("document.querySelectorAll('.md-hr').length"))
        bad_fence_ok = q("[...document.querySelectorAll('.bubble')].some(x => x.textContent.includes('oops') && x.textContent.includes('仍然在'))")
        check("info 里夹反引号的假围栏按文本显示，不吞内容", bad_fence_ok is True)
        check("链接 3 个（md 链接 + 官网 + 裸链接）", q("document.querySelectorAll('.md-link').length") == 3,
              q("document.querySelectorAll('.md-link').length"))
        hrefs = q("[...document.querySelectorAll('.md-link')].map(a=>a.getAttribute('href'))")
        check("链接 href 正确", hrefs == ["https://example.com/docs", "https://example.com", "https://amo.example.org/x?a=1"], hrefs)
        check("@提及仍高亮 2 处", q("document.querySelectorAll('.bubble .mention').length") == 2,
              q("document.querySelectorAll('.bubble .mention').length"))
        check("被 @ 的气泡有 has-me", q("!!document.querySelector('.bubble.has-me')"))

        print("[2b] 表格卡片")
        check("5 个表格卡片", q("document.querySelectorAll('.md-table').length") == 5)
        check("表格头写「表格 · 3/12/2/1/2 行」",
              q("[...document.querySelectorAll('.md-tcap')].map(x=>x.textContent)") == ["表格 · 3 行", "表格 · 12 行", "表格 · 2 行", "表格 · 1 行", "表格 · 2 行"],
              q("[...document.querySelectorAll('.md-tcap')].map(x=>x.textContent)"))
        cells14 = q("[...document.querySelectorAll('.md-table')[4].querySelectorAll('tbody td')].map(x=>x.textContent)")
        check("代码范围里的 \\\\| 和裸 | 都不拆列", cells14 == ["a\\|b", "双反斜杠", "c|d", "裸竖线"], cells14)
        cells10 = q("[...document.querySelectorAll('.md-table')[2].querySelectorAll('tbody td')].map(x=>x.textContent)")
        check("单元格里的 \\| 与行内码竖线不拆列", cells10 == ["a|b", "位或", "x | y", "转义竖线"], cells10)
        check("12 行表默认藏 4 行（折 8 行）", q("document.querySelectorAll('.md-row-x.hidden').length") == 4,
              q("document.querySelectorAll('.md-row-x.hidden').length"))
        check("横向滚动容器 overflow-x=auto", q("getComputedStyle(document.querySelector('.md-table-sc')).overflowX") == "auto")
        check("首列 sticky", q("getComputedStyle(document.querySelector('.md-table td')).position") == "sticky")
        check("数字列右对齐", q("document.querySelectorAll('.md-table .md-num').length") >= 4)
        pg.click(".md-more")
        pg.wait_for_timeout(200)
        check("点「查看全部 12 行」后全部显示且按钮消失",
              q("document.querySelectorAll('.md-row-x.hidden').length") == 0 and
              q("document.querySelectorAll('.md-more').length") == 0)
        tsv = q("document.querySelectorAll('.md-table')[0].querySelector('.md-copy').click(), 1")
        pg.wait_for_timeout(300)
        check("点复制 → toast 已复制", q("document.querySelector('#toast').textContent") == "已复制",
              q("document.querySelector('#toast').textContent"))
        clip = ""
        try:
            clip = pg.evaluate("navigator.clipboard.readText()")
        except Exception as e:
            clip = "ERR " + str(e)[:60]
        clip_n = clip.replace("\r", "")
        check("剪贴板是 TSV（表头 + 3 行，去掉了 markdown 记号）",
              clip_n.split("\n")[0] == "模块\t文件\t改动\t行数" and len(clip_n.split("\n")) == 4 and
              "web/app.js" in clip_n and "`" not in clip_n and "新增渲染器" in clip_n, clip_n[:160])

        print("[2c] 链接点击 / XSS / 纯文本回归")
        pg.locator(".md-link").first.click()
        pg.wait_for_timeout(200)
        opened = q("window.__amoOpened")
        check("点链接走 window.open，不在本页跳转", opened == ["https://example.com/docs"] and "/" in pg.url and "example.com" not in pg.url, (opened, pg.url))
        check("XSS：没有 img/script 被注入", q("document.querySelectorAll('.bubble img, .bubble script').length") == 0)
        xss_txt = q("[...document.querySelectorAll('.bubble')].map(x=>x.textContent).find(t=>t.includes('安全'))") or ""
        check("XSS：标签当纯文本显示", "<img src=x onerror=alert(1)>" in xss_txt and "<script>alert(1)</script>" in xss_txt, xss_txt[:100])
        plain = q("[...document.querySelectorAll('.bubble')].find(x=>x.textContent.includes('普通的一段话')) && !([...document.querySelectorAll('.bubble')].find(x=>x.textContent.includes('普通的一段话')).classList.contains('md-on'))")
        check("纯文本消息走老路径（无 md-on）", plain is True)
        check("纯文本里的 @鲍勃 仍高亮", q("[...document.querySelectorAll('.bubble')].find(x=>x.textContent.includes('普通的一段话')).querySelector('.mention').textContent") == "@鲍勃")

        print("[2d] 话题面板里的 markdown")
        pg.locator(".thread-chip").first.click()
        pg.wait_for_timeout(600)
        tr_info = q("[...document.querySelectorAll('.tmsg-body.md-on')].map(x=>({t:x.textContent, s:x.querySelectorAll('strong').length, c:x.querySelectorAll('.md-ic').length}))")
        tr = [x for x in tr_info if "话题粗体" in x["t"]]
        check("话题面板里 md 渲染生效（strong + 行内码）", len(tr) == 1 and tr[0]["s"] == 1 and tr[0]["c"] == 1, tr_info)
        pg.click("#sheetClose") if pg.locator("#sheetClose").count() else None
        ctx.close()

        print("[2e] 手机 390px 视口：不撑破页面、表格容器可横滚")
        mctx = b.new_context(viewport={"width": 390, "height": 844}, device_scale_factor=3, is_mobile=True, has_touch=True)
        mpg = mctx.new_page()
        merrs = []
        mpg.on("pageerror", lambda e: merrs.append(str(e)))
        mpg.goto(BASE + "/", wait_until="networkidle")
        mpg.fill("#liUser", "mdalice" + suf)
        mpg.fill("#liPass", "password123")
        mpg.click("#formLogin button")
        mpg.wait_for_selector("#app:not(.hidden)", timeout=10000)
        mpg.wait_for_timeout(600)
        mpg.locator(".room", has_text="Markdown 群").first.click()
        mpg.wait_for_timeout(900)
        mq = lambda js: mpg.evaluate(js)
        check("手机端无 JS 报错", not merrs, merrs)
        check("页面不横向溢出（documentElement.scrollWidth <= 视口）",
              mq("document.documentElement.scrollWidth <= window.innerWidth + 1"),
              mq("[document.documentElement.scrollWidth, window.innerWidth]"))
        check("手机端表格/代码块在气泡范围内（不超出消息区右边界）",
              mq("(() => { const ml=document.querySelector('#msgList').getBoundingClientRect(); return [...document.querySelectorAll('.md-table,.md-code')].every(x => x.getBoundingClientRect().right <= ml.right + 1); })()"))
        wide = mq("(() => { const sc=document.querySelectorAll('.md-table-sc')[3]; sc.scrollLeft=60; return {ox:getComputedStyle(sc).overflowX, sw:sc.scrollWidth, cw:sc.clientWidth, sl:sc.scrollLeft}; })()")
        check("mdCells 边界：行尾偶数反斜杠+边框 | 折半、未闭合反引号不吞列",
              mq("mdCells('| 尾斜杠 | b' + String.fromCharCode(92).repeat(2) + '|')") == ["尾斜杠", "b" + chr(92)] and
              mq("mdCells('| a | `broken | b |')") == ["a", "`broken", "b"],
              [mq("mdCells('| 尾斜杠 | b' + String.fromCharCode(92).repeat(2) + '|')"), mq("mdCells('| a | `broken | b |')")])
        check("8 列宽表在手机上可横向滚动（scrollWidth > clientWidth 且能滚）",
              wide["ox"] == "auto" and wide["sw"] > wide["cw"] and wide["sl"] > 0, wide)
        mctx.close()
        b.close()

    print("\n%d 通过 / %d 失败" % (len(PASS), len(FAIL)))
    if FAIL:
        print("失败项：", FAIL)
        sys.exit(1)


if __name__ == "__main__":
    main()
