package com.amo.chat;

import android.annotation.SuppressLint;
import android.app.Activity;
import android.content.Intent;
import android.content.SharedPreferences;
import android.net.Uri;
import android.os.Bundle;
import android.view.KeyEvent;
import android.view.ViewGroup;
import android.view.ViewParent;
import android.webkit.CookieManager;
import android.webkit.JavascriptInterface;
import android.webkit.RenderProcessGoneDetail;
import android.webkit.ValueCallback;
import android.webkit.WebChromeClient;
import android.webkit.WebSettings;
import android.webkit.WebView;
import android.webkit.WebViewClient;
import android.widget.Toast;

/**
 * 墨聊 Android 外壳：就是一个 WebView 指向自己的服务器。
 *
 * 几条踩过的坑，改之前先看：
 * 1. 必须把 onResume/onPause/onDestroy 转发给 WebView。少这几行，ColorOS 把 App 冻结再恢复后
 *    画面层不会重绘，表现为"整屏黑但网页其实活着"。
 * 2. 返回键要自己处理：网页是 SPA，没有浏览历史，交给系统默认会直接退出 App。
 *    规则：会话内→回列表；列表页→退到后台；长按(>900ms)→清掉服务器地址回设置页（仅管理员）。
 *    普通用户的角色由网页通过 window.Android.setRole() 写进来，存在 sp 里；不是 admin 就改不了地址。
 * 3. 长按要用"松手时算时长"，不能靠 KeyEvent.getRepeatCount()（不是所有输入源都给重复事件）。
 */
public class MainActivity extends Activity {

    private static final int REQ_FILE = 1001;

    private WebView web;
    private SharedPreferences sp;
    private ValueCallback<Uri[]> pendingFileCb;
    private long backDownAt = 0;

    @Override
    protected void onCreate(Bundle state) {
        super.onCreate(state);
        sp = getSharedPreferences("amo", MODE_PRIVATE);
        WebView.setWebContentsDebuggingEnabled(true); // 调试用：可 adb forward 后 DevTools 驱动

        web = new WebView(this);
        initWebView();
        setContentView(web);

        String url = sp.getString("server", "");
        if (url.isEmpty()) {
            web.loadUrl("file:///android_asset/setup.html");
        } else {
            web.loadUrl(url);
        }
    }

    @SuppressLint("SetJavaScriptEnabled")
    private void initWebView() {
        WebSettings s = web.getSettings();
        s.setJavaScriptEnabled(true);
        s.setDomStorageEnabled(true);
        s.setDatabaseEnabled(true);
        s.setUseWideViewPort(true);
        s.setLoadWithOverviewMode(true);
        s.setSupportZoom(false);
        s.setBuiltInZoomControls(false);
        s.setMediaPlaybackRequiresUserGesture(false);
        s.setMixedContentMode(WebSettings.MIXED_CONTENT_ALWAYS_ALLOW);
        s.setCacheMode(WebSettings.LOAD_DEFAULT);

        CookieManager cm = CookieManager.getInstance();
        cm.setAcceptCookie(true);
        cm.setAcceptThirdPartyCookies(web, true);

        web.addJavascriptInterface(new Bridge(), "Android");

        web.setWebChromeClient(new WebChromeClient() {
            @Override
            public boolean onShowFileChooser(WebView v, ValueCallback<Uri[]> cb, FileChooserParams params) {
                pendingFileCb = cb;
                Intent i = new Intent(Intent.ACTION_GET_CONTENT);
                i.addCategory(Intent.CATEGORY_OPENABLE);
                i.setType("image/*");
                try {
                    startActivityForResult(Intent.createChooser(i, "选择图片"), REQ_FILE);
                    return true;
                } catch (Exception e) {
                    pendingFileCb = null;
                    return false;
                }
            }
        });

        web.setWebViewClient(new WebViewClient() {
            @Override
            public boolean shouldOverrideUrlLoading(WebView v, String url) {
                Uri u = Uri.parse(url);
                String scheme = u.getScheme() == null ? "" : u.getScheme();
                if (scheme.equals("http") || scheme.equals("https") || scheme.equals("file")) {
                    return false;
                }
                try { startActivity(new Intent(Intent.ACTION_VIEW, u)); } catch (Exception ignored) {}
                return true;
            }

            @Override
            public boolean onRenderProcessGone(WebView v, RenderProcessGoneDetail detail) {
                // 渲染进程被系统回收：拆掉重建，别留一片白/黑
                String url = v.getUrl();
                ViewParent parent = v.getParent();
                if (parent instanceof ViewGroup) {
                    ((ViewGroup) parent).removeView(v);
                }
                v.destroy();

                web = new WebView(MainActivity.this);
                initWebView();
                setContentView(web);
                if (url != null && !url.startsWith("file:///android_asset/setup")) {
                    web.loadUrl(url);
                } else {
                    web.loadUrl("file:///android_asset/setup.html");
                }
                return true;
            }
        });
    }

    /** 网页里的 JavaScript 通过 window.Android.xxx 调这里 */
    private class Bridge {
        @JavascriptInterface
        public String server() {
            return sp.getString("server", "");
        }

        @JavascriptInterface
        public void saveServer(final String url) {
            final String u = url == null ? "" : url.trim();
            if (u.isEmpty()) return;
            runOnUiThread(new Runnable() {
                @Override public void run() {
                    sp.edit().putString("server", u).apply();
                    if (web != null) web.loadUrl(u);
                }
            });
        }

        /** 网页登录后把当前账号角色告诉外壳；普通用户不允许改服务器地址 */
        @JavascriptInterface
        public void setRole(final String role) {
            final String r = role == null ? "" : role.trim();
            if (!r.isEmpty()) sp.edit().putString("role", r).apply();
        }

        @JavascriptInterface
        public String role() {
            return sp.getString("role", "");
        }

        @JavascriptInterface
        public void reload() {
            runOnUiThread(new Runnable() {
                @Override public void run() { if (web != null) web.reload(); }
            });
        }
    }

    // ---- 返回键：按下只记时间，松手时按时长分短按/长按 ----
    @Override
    public boolean onKeyDown(int code, KeyEvent e) {
        if (code != KeyEvent.KEYCODE_BACK) return super.onKeyDown(code, e);
        if (e.getRepeatCount() == 0) backDownAt = System.currentTimeMillis();
        return true;
    }

    @Override
    public boolean onKeyUp(int code, KeyEvent e) {
        if (code != KeyEvent.KEYCODE_BACK) return super.onKeyUp(code, e);
        long held = backDownAt > 0 ? System.currentTimeMillis() - backDownAt : 0;
        backDownAt = 0;
        if (web == null) return true;

        if (held > 900) {
            // 只有管理员能看到/使用这个入口；普通用户连提示都不给解释入口在哪
            String role = sp.getString("role", "");
            if (!role.isEmpty() && !"admin".equals(role)) {
                Toast.makeText(this, "服务器地址由管理员设置", Toast.LENGTH_SHORT).show();
                return true;
            }
            sp.edit().remove("server").apply();
            web.loadUrl("file:///android_asset/setup.html");
            return true;
        }
        if (web.canGoBack()) {
            web.goBack();
            return true;
        }
        // 交给网页按"浮层 → 抽屉 → 会话 → 列表"的顺序关；都没得关才轮到这里
        web.evaluateJavascript(
            "(window.amoBack?amoBack():'root')",
            value -> {
                if (value != null && value.contains("root")) confirmExit();
            });
        return true;
    }

    private long lastBackAt = 0;

    /** 已经退无可退：第一次提示，2 秒内再按一次才真的退出到后台 */
    private void confirmExit() {
        long now = System.currentTimeMillis();
        if (now - lastBackAt < 2000) {
            lastBackAt = 0;
            moveTaskToBack(true);
            return;
        }
        lastBackAt = now;
        if (web != null) {
            web.evaluateJavascript("window.toast?toast('再按一次退出'):0", null);
        }
    }

    @Override
    protected void onResume() {
        super.onResume();
        if (web == null) return;
        web.onResume();
        web.resumeTimers();
        web.requestLayout();
        web.invalidate();
    }

    @Override
    protected void onPause() {
        super.onPause();
        if (web != null) {
            web.onPause();
            web.pauseTimers();
        }
        CookieManager.getInstance().flush();
    }

    @Override
    protected void onDestroy() {
        if (web != null) {
            web.loadUrl("about:blank");
            web.destroy();
            web = null;
        }
        super.onDestroy();
    }

    @Override
    protected void onActivityResult(int req, int res, Intent data) {
        if (req == REQ_FILE) {
            Uri[] out = null;
            if (res == RESULT_OK && data != null && data.getData() != null) {
                out = new Uri[]{data.getData()};
            }
            if (pendingFileCb != null) {
                pendingFileCb.onReceiveValue(out);
                pendingFileCb = null;
            }
            return;
        }
        super.onActivityResult(req, res, data);
    }
}
