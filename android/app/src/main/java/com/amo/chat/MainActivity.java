package com.amo.chat;

import android.annotation.SuppressLint;
import android.app.Activity;
import android.app.DownloadManager;
import android.content.Intent;
import android.content.SharedPreferences;
import android.net.Uri;
import android.util.Log;
import android.widget.Toast;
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

/**
 * 墨聊 Android 外壳：就是一个 WebView 指向自己的服务器。
 *
 * 几条踩过的坑，改之前先看：
 * 1. 必须把 onResume/onPause/onDestroy 转发给 WebView。少这几行，ColorOS 把 App 冻结再恢复后
 *    画面层不会重绘，表现为"整屏黑但网页其实活着"。
 * 2. 返回键要自己处理：网页是 SPA，没有浏览历史，交给系统默认会直接退出 App。
 *    规则：会话内→回列表；列表页→退到后台（连按两次）。
 * 4. 服务器地址编译时就写死在 android/server.properties 里，APP 内没有修改入口。
 *    要换地址：改 server.properties -> 重新编译 APK -> 重装。
 * 3. 长按要用"松手时算时长"，不能靠 KeyEvent.getRepeatCount()（不是所有输入源都给重复事件）。
 */
public class MainActivity extends Activity {

    private static final int REQ_FILE = 1001;
    private static final int REQ_MIC = 1002;
    private android.webkit.PermissionRequest pendingMicReq;   // 等系统麦克风权限弹窗结果的那次请求

    private WebView web;
    private SharedPreferences sp;
    private ValueCallback<Uri[]> pendingFileCb;
    private long backDownAt = 0;
    private boolean pendingImageOnly = true;   // 这次文件选择器是"只收图片"那档吗
    private final java.util.Map<Long, String> pendingDl = new java.util.HashMap<>();  // 下载 id -> 文件地址
    private android.content.BroadcastReceiver dlReceiver;

    @Override
    protected void onCreate(Bundle state) {
        super.onCreate(state);
        sp = getSharedPreferences("amo", MODE_PRIVATE);
        WebView.setWebContentsDebuggingEnabled(true); // 调试用：可 adb forward 后 DevTools 驱动

        web = new WebView(this);
        initWebView();
        setContentView(web);

        // 下载完成/失败回调给网页（图标 ↓ → ✓）
        dlReceiver = new android.content.BroadcastReceiver() {
            @Override public void onReceive(android.content.Context ctx, Intent intent) {
                if (!DownloadManager.ACTION_DOWNLOAD_COMPLETE.equals(intent.getAction())) return;
                long id = intent.getLongExtra(DownloadManager.EXTRA_DOWNLOAD_ID, -1);
                final String key = pendingDl.remove(id);
                if (key == null) return;
                boolean ok = false;
                try (android.database.Cursor c = ((DownloadManager) getSystemService(DOWNLOAD_SERVICE))
                        .query(new DownloadManager.Query().setFilterById(id))) {
                    if (c != null && c.moveToFirst()) {
                        int idx = c.getColumnIndex(DownloadManager.COLUMN_STATUS);
                        ok = idx >= 0 && c.getInt(idx) == DownloadManager.STATUS_SUCCESSFUL;
                    }
                } catch (Exception ignored) {
                }
                Log.i("amo", "下载结束 id=" + id + " ok=" + ok);
                jsCall(ok ? "window.amoFileDownloaded(" + jsStr(key) + ")" : "window.amoFileDownloadFailed()");
            }
        };
        android.content.IntentFilter dlFilter = new android.content.IntentFilter(DownloadManager.ACTION_DOWNLOAD_COMPLETE);
        if (android.os.Build.VERSION.SDK_INT >= 33) {
            registerReceiver(dlReceiver, dlFilter, android.content.Context.RECEIVER_EXPORTED);
        } else {
            registerReceiver(dlReceiver, dlFilter);
        }


        // 服务器地址编译时就写死了（android/server.properties），APP 里不提供修改入口
        web.loadUrl(BuildConfig.SERVER_URL);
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
            public void onPermissionRequest(final android.webkit.PermissionRequest request) {
                // 语音消息要麦克风：WebView 默认拒绝 getUserMedia。只放行音频，别的（摄像头等）一律拒。
                boolean wantAudio = false;
                for (String r : request.getResources()) {
                    if (android.webkit.PermissionRequest.RESOURCE_AUDIO_CAPTURE.equals(r)) {
                        wantAudio = true;
                        break;
                    }
                }
                if (!wantAudio) {
                    request.deny();
                    return;
                }
                if (checkSelfPermission(android.Manifest.permission.RECORD_AUDIO)
                        == android.content.pm.PackageManager.PERMISSION_GRANTED) {
                    request.grant(new String[]{android.webkit.PermissionRequest.RESOURCE_AUDIO_CAPTURE});
                    return;
                }
                pendingMicReq = request;
                requestPermissions(new String[]{android.Manifest.permission.RECORD_AUDIO}, REQ_MIC);
            }

            @Override
            public boolean onShowFileChooser(WebView v, ValueCallback<Uri[]> cb, FileChooserParams params) {
                pendingFileCb = cb;
                // 按网页 <input accept="..."> 决定走哪个选择器：
                //   只收图片 -> 相册/图片选择器；其他/不限 -> 系统文件管理器（DocumentsUI）
                java.util.List<String> mimes = new java.util.ArrayList<>();
                String[] accept = params.getAcceptTypes();
                if (accept != null) {
                    for (String a : accept) {
                        if (a == null) continue;
                        for (String one : a.split(",")) {
                            one = one.trim();
                            if (!one.isEmpty() && !"*/*".equals(one)) mimes.add(one);
                        }
                    }
                }
                boolean imagesOnly = mimes.size() == 1 && mimes.get(0).startsWith("image/");
                pendingImageOnly = imagesOnly;
                Intent i;
                if (imagesOnly) {
                    i = new Intent(Intent.ACTION_GET_CONTENT);
                    i.addCategory(Intent.CATEGORY_OPENABLE);
                    i.setType(mimes.get(0));
                } else {
                    i = new Intent(Intent.ACTION_OPEN_DOCUMENT);
                    i.addCategory(Intent.CATEGORY_OPENABLE);
                    i.setType("*/*");
                    if (!mimes.isEmpty()) i.putExtra(Intent.EXTRA_MIME_TYPES, mimes.toArray(new String[0]));
                }
                try {
                    startActivityForResult(Intent.createChooser(i, imagesOnly ? "选择图片" : "选择文件"), REQ_FILE);
                    return true;
                } catch (Exception e) {
                    pendingFileCb = null;
                    return false;
                }
            }
        });

        // WebView 自己不会下载文件：把下载交给系统浏览器（它按 Content-Disposition 存进下载目录）
        web.setDownloadListener((url, userAgent, contentDisposition, mimeType, contentLength) -> {
            try {
                Intent i = new Intent(Intent.ACTION_VIEW, Uri.parse(url));
                i.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
                startActivity(i);
            } catch (Exception e) {
                Log.w("amo", "打不开下载链接: " + e);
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
                if (url != null && !url.startsWith("file:///android_asset/")) {
                    web.loadUrl(url);
                } else {
                    web.loadUrl(BuildConfig.SERVER_URL);
                }
                return true;
            }
        });
    }





    /** 调网页里的函数 */
    private void jsCall(final String js) {
        runOnUiThread(new Runnable() {
            @Override public void run() { if (web != null) web.evaluateJavascript(js, null); }
        });
    }

    /** 把字符串包成 JS 字符串字面量（转义引号和反斜杠） */
    private static String jsStr(String s) {
        StringBuilder b = new StringBuilder("\"");
        for (char c : s.toCharArray()) {
            if (c == '"' || c == '\\') b.append('\\');
            b.append(c);
        }
        return b.append('"').toString();
    }

    /** 允许发送的文件后缀（和 server/api.go 的 fileExtAllow 保持一致） */
    private static final String[] OK_EXT = {
            "pdf", "doc", "docx", "xls", "xlsx", "ppt", "pptx",
            "txt", "md", "csv", "rtf", "odt", "ods", "odp",
            "zip", "7z", "rar", "tar", "gz", "bz2", "xz",
            "json", "yaml", "yml", "log", "ini", "conf",
            "mp3", "wav", "m4a", "flac", "ogg",
            "mp4", "mov", "mkv", "webm", "avi",
    };

    /** 从 content:// 或 file:// 里取显示名（拿不到就返回空） */
    private String displayName(Uri uri) {
        try (android.database.Cursor c = getContentResolver().query(uri, null, null, null, null)) {
            if (c != null && c.moveToFirst()) {
                int idx = c.getColumnIndex(android.provider.OpenableColumns.DISPLAY_NAME);
                if (idx >= 0) return c.getString(idx);
            }
        } catch (Exception ignored) {
        }
        String last = uri.getLastPathSegment();
        return last == null ? "" : last;
    }

    /** 后缀在不在白名单里 */
    private boolean extAllowed(String name) {
        if (name == null) return false;
        int i = name.lastIndexOf('.');
        if (i < 0 || i == name.length() - 1) return false;
        String ext = name.substring(i + 1).toLowerCase(java.util.Locale.ROOT);
        for (String ok : OK_EXT) {
            if (ok.equals(ext)) return true;
        }
        return false;
    }

    /** 网页里的 JavaScript 通过 window.Android.xxx 调这里 */
    private class Bridge {
        /** 网页点「↓」调这个：交给系统 DownloadManager 存到「下载」目录 */
        @JavascriptInterface
        public void downloadFile(final String url, final String name, final String key) {
            runOnUiThread(new Runnable() {
                @Override public void run() {
                    try {
                        if (android.os.Build.VERSION.SDK_INT <= 28
                                && checkSelfPermission(android.Manifest.permission.WRITE_EXTERNAL_STORAGE)
                                != android.content.pm.PackageManager.PERMISSION_GRANTED) {
                            requestPermissions(new String[]{android.Manifest.permission.WRITE_EXTERNAL_STORAGE}, 9);
                        }
                        String fn = (name == null || name.trim().isEmpty())
                                ? ("amo_" + System.currentTimeMillis()) : name.trim();
                        // 同名文件已存在就加 (1)(2)…，免得 DownloadManager 直接失败
                        java.io.File dir = android.os.Environment.getExternalStoragePublicDirectory(
                                android.os.Environment.DIRECTORY_DOWNLOADS);
                        int dot = fn.lastIndexOf('.');
                        String stem = dot > 0 ? fn.substring(0, dot) : fn;
                        String ext = dot > 0 ? fn.substring(dot) : "";
                        int i = 1;
                        while (new java.io.File(dir, fn).exists()) { fn = stem + " (" + i++ + ")" + ext; }

                        DownloadManager.Request req = new DownloadManager.Request(Uri.parse(url));
                        req.setTitle(fn);
                        req.setDescription("来自墨聊");
                        req.setNotificationVisibility(DownloadManager.Request.VISIBILITY_VISIBLE_NOTIFY_COMPLETED);
                        req.setDestinationInExternalPublicDir(android.os.Environment.DIRECTORY_DOWNLOADS, fn);
                        DownloadManager dm = (DownloadManager) getSystemService(DOWNLOAD_SERVICE);
                        long id = dm.enqueue(req);
                        pendingDl.put(id, key);
                        Log.i("amo", "开始下载 " + fn + " id=" + id);
                    } catch (Exception e) {
                        Log.w("amo", "下载失败: " + e);
                        jsCall("window.amoFileDownloadFailed()");
                    }
                }
            });
        }








        /** 网页点外部链接调这个：交给系统浏览器打开（别让 WebView 自己跳走） */
        @JavascriptInterface
        public void openUrl(final String url) {
            if (url == null || !(url.startsWith("http://") || url.startsWith("https://"))) return;
            runOnUiThread(new Runnable() {
                @Override public void run() {
                    try {
                        Intent i = new Intent(Intent.ACTION_VIEW, Uri.parse(url));
                        i.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
                        startActivity(i);
                    } catch (Exception e) {
                        Log.w("amo", "打不开链接: " + e);
                    }
                }
            });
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
        try { if (dlReceiver != null) unregisterReceiver(dlReceiver); } catch (Exception ignored) {}
        if (web != null) {
            web.loadUrl("about:blank");
            web.destroy();
            web = null;
        }
        super.onDestroy();
    }

    @Override
    public void onRequestPermissionsResult(int req, String[] perms, int[] results) {
        super.onRequestPermissionsResult(req, perms, results);
        if (req != REQ_MIC) return;
        android.webkit.PermissionRequest pr = pendingMicReq;
        pendingMicReq = null;
        if (pr == null) return;
        try {
            if (results.length > 0 && results[0] == android.content.pm.PackageManager.PERMISSION_GRANTED) {
                pr.grant(new String[]{android.webkit.PermissionRequest.RESOURCE_AUDIO_CAPTURE});
            } else {
                pr.deny();
                Toast.makeText(this, "没给麦克风权限，发不了语音", Toast.LENGTH_SHORT).show();
            }
        } catch (Exception ignored) {
        }
    }

    @Override
    protected void onActivityResult(int req, int res, Intent data) {
        if (req == REQ_FILE) {
            Uri[] out = null;
            if (res == RESULT_OK && data != null && data.getData() != null) {
                Uri picked = data.getData();
                String name = displayName(picked);
                String mime = getContentResolver().getType(picked);
                boolean isImage = mime != null && mime.startsWith("image/");
                // 选图片那档只放行图片；选文件那档只放行白名单后缀（选到 jpg/asp 之类直接拒）
                boolean ok = pendingImageOnly ? isImage : extAllowed(name);
                if (ok) {
                    out = new Uri[]{picked};
                } else {
                    Toast.makeText(this, "这个类型不能发：" + name, Toast.LENGTH_LONG).show();
                    Log.w("amo", "拒绝文件: " + name + " mime=" + mime);
                }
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
