package com.amo.chat;

import android.annotation.SuppressLint;
import android.app.Activity;
import android.content.Intent;
import android.content.SharedPreferences;
import android.net.Uri;
import android.os.Bundle;
import android.view.KeyEvent;
import android.webkit.CookieManager;
import android.webkit.JavascriptInterface;
import android.webkit.ValueCallback;
import android.webkit.WebChromeClient;
import android.webkit.WebSettings;
import android.webkit.WebView;
import android.webkit.WebViewClient;

/**
 * 墨聊 Android 外壳：就是一个 WebView 指向自己的服务器。
 * 首次启动让用户填服务器地址（存 SharedPreferences），以后换 IP/端口不用重装。
 */
public class MainActivity extends Activity {

    private static final int REQ_FILE = 1001;
    private WebView web;
    private SharedPreferences sp;
    private ValueCallback<Uri[]> pendingFileCb;

    @SuppressLint("SetJavaScriptEnabled")
    @Override
    protected void onCreate(Bundle state) {
        super.onCreate(state);
        sp = getSharedPreferences("amo", MODE_PRIVATE);

        WebView.setWebContentsDebuggingEnabled(true); // 调试用：可 adb forward 后用 DevTools 驱动
        web = new WebView(this);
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

        web.setWebViewClient(new WebViewClient() {
            @Override
            public boolean shouldOverrideUrlLoading(WebView v, String url) {
                // 站内链接留在 WebView 里；其它（比如点开外链）丢给系统浏览器
                Uri u = Uri.parse(url);
                String scheme = u.getScheme() == null ? "" : u.getScheme();
                if (scheme.equals("http") || scheme.equals("https") || scheme.equals("file")) {
                    return false;
                }
                try { startActivity(new Intent(Intent.ACTION_VIEW, u)); } catch (Exception ignored) {}
                return true;
            }
        });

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

        setContentView(web);

        String url = sp.getString("server", "");
        if (url.isEmpty()) {
            web.loadUrl("file:///android_asset/setup.html");
        } else {
            web.loadUrl(url);
        }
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
                    web.loadUrl(u);
                }
            });
        }

        @JavascriptInterface
        public void reload() {
            runOnUiThread(new Runnable() {
                @Override public void run() { web.reload(); }
            });
        }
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

    private long backDownAt = 0;

    // 返回键：按下只记时间，松手时按时长区分短按/长按。
    // 用时长判断而不是 KeyEvent 的 repeatCount——adb 的 --longpress 之类的实现不一定产生重复事件。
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
            // 长按：清掉服务器地址，回到设置页
            sp.edit().remove("server").apply();
            web.loadUrl("file:///android_asset/setup.html");
            return true;
        }
        if (web.canGoBack()) {
            web.goBack();
            return true;
        }
        // 网页没有浏览历史：先让网页判断是不是正开着会话；已经在列表才退到后台
        web.evaluateJavascript(
            "(function(){if(document.body.classList.contains('chat-open')){"
                + "document.getElementById('btnBack').click();return 'closed';}return 'root';})()",
            value -> {
                if (value != null && value.contains("root")) moveTaskToBack(true);
            });
        return true;
    }

    @Override
    protected void onPause() {
        super.onPause();
        CookieManager.getInstance().flush();
    }
}
