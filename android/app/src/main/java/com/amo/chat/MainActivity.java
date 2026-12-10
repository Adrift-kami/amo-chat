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

    private WebView web;
    private SharedPreferences sp;
    private ValueCallback<Uri[]> pendingFileCb;
    private long backDownAt = 0;
    private boolean pendingImageOnly = true;   // 这次文件选择器是"只收图片"那档吗
    private final java.util.Map<Long, String> pendingDl = new java.util.HashMap<>();  // 下载 id -> 文件地址
    private android.content.BroadcastReceiver dlReceiver;
    private String pendingRoom = null;   // 点通知进来时要打开的会话 id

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

        pendingRoom = safeRoom(getIntent());
        askNotifPermission();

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
            public void onPageFinished(WebView v, String url) {
                // 点通知进来：页面一加载好就跳过去（网页可能还没登录完，会重试几次）
                if (pendingRoom != null) v.postDelayed(() -> tryOpenPendingRoom(0), 600);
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

    private boolean askedNotif = false;

    /**
     * Android 13+ 通知要运行时授权，默认是**拒绝**的 —— 不授权的话通知会被系统静默丢掉，
     * 表现就是"App 打开能看到消息、退到后台什么都不弹"。
     *
     * 注意：在 onCreate 里直接 requestPermissions，部分 ROM 会把请求吞掉、连弹窗都不给。
     * 所以这里要求在 Activity 真正 resume 之后再调（见 onResume 里的 post 延迟调用）。
     */
    private void askNotifPermission() {
        if (android.os.Build.VERSION.SDK_INT < 33) return;
        if (checkSelfPermission("android.permission.POST_NOTIFICATIONS")
                == android.content.pm.PackageManager.PERMISSION_GRANTED) return;
        if (askedNotif) return;
        askedNotif = true;
        if (web != null) {
            web.postDelayed(() -> {
                try {
                    requestPermissions(new String[]{"android.permission.POST_NOTIFICATIONS"}, 11);
                } catch (Exception e) {
                    Log.w("amo", "申请通知权限失败: " + e);
                }
            }, 800);
        }
    }

    /**
     * Intent 里的 room 会拼进 evaluateJavascript，而 Activity 是 exported 的
     * —— 别的 App 也能发 Intent 过来。所以只认纯数字，别的一律丢掉。
     */
    private static String safeRoom(Intent it) {
        if (it == null) return null;
        String r = it.getStringExtra("room");
        if (r == null) return null;
        r = r.trim();
        if (!r.matches("\\d{1,12}")) return null;
        return r;
    }

    /** 点通知进来：调网页的 amoOpenRoom，没成功就过一会儿重试（可能还没登录完） */
    private void tryOpenPendingRoom(final int attempt) {
        if (pendingRoom == null || web == null) return;
        final String room = pendingRoom;
        web.evaluateJavascript("(window.amoOpenRoom?window.amoOpenRoom(" + room + "):false)", value -> {
            if (value != null && value.contains("true")) {
                pendingRoom = null;
            } else if (attempt < 5 && pendingRoom != null) {
                web.postDelayed(() -> tryOpenPendingRoom(attempt + 1), 1500);
            } else {
                pendingRoom = null;
            }
        });
    }

    /** 拉起后台收消息服务（前台服务，不拉起来系统很快就会把进程冻住） */
    private void startNotifyService() {
        String tok = sp.getString("token", "");
        if (tok == null || tok.isEmpty()) {
            sp.edit().putString("svcErr", "没有 token，没启动").apply();
            return;
        }
        try {
            Intent i = new Intent(this, NotifyService.class);
            if (android.os.Build.VERSION.SDK_INT >= 26) startForegroundService(i);
            else startService(i);
            sp.edit().putString("svcErr", "").apply();
        } catch (Throwable e) {
            // 启动失败一定要留痕：Android 12+ 后台启动前台服务会被拒
            Log.w("amo", "启动通知服务失败: " + e);
            sp.edit().putString("svcErr", "启动失败: " + e).apply();
        }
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

        /** 通知自检：把服务端/权限/通道的真实状态吐给网页 */
        @JavascriptInterface
        public String notifStatus() {
            try {
                return NotifyService.statusText(MainActivity.this);
            } catch (Throwable t) {
                return "自检失败：" + t;
            }
        }

        /** 立刻发一条测试通知（验权限和通道，跟轮询无关） */
        @JavascriptInterface
        public boolean testNotif() {
            return NotifyService.postTest(MainActivity.this);
        }

        /** 跳到系统里"墨聊"的通知设置页 */
        @JavascriptInterface
        public void openNotifSettings() {
            runOnUiThread(new Runnable() {
                @Override public void run() {
                    try {
                        Intent i = new Intent();
                        if (android.os.Build.VERSION.SDK_INT >= 26) {
                            i.setAction(android.provider.Settings.ACTION_APP_NOTIFICATION_SETTINGS);
                            i.putExtra(android.provider.Settings.EXTRA_APP_PACKAGE, getPackageName());
                        } else {
                            i.setAction(android.provider.Settings.ACTION_APPLICATION_DETAILS_SETTINGS);
                            i.setData(Uri.parse("package:" + getPackageName()));
                        }
                        i.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
                        startActivity(i);
                    } catch (Exception e) {
                        Log.w("amo", "打不开通知设置: " + e);
                    }
                }
            });
        }

        /** 跳系统里"电池优化白名单"，允许墨聊在后台一直跑 */
        @JavascriptInterface
        public void openBatterySettings() {
            runOnUiThread(new Runnable() {
                @Override public void run() {
                    try {
                        // 先直接申请豁免（弹出"允许后台活动"对话框）
                        Intent i = new Intent(
                                android.provider.Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS);
                        i.setData(Uri.parse("package:" + getPackageName()));
                        i.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
                        startActivity(i);
                    } catch (Exception e) {
                        try {
                            startActivity(new Intent(
                                    android.provider.Settings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS));
                        } catch (Exception e2) {
                            Log.w("amo", "打不开电池优化设置: " + e2);
                        }
                    }
                }
            });
        }

        /** 手动重启后台服务（自检发现"没在跑"时可以点一下） */
        @JavascriptInterface
        public void restartNotif() {
            runOnUiThread(new Runnable() {
                @Override public void run() {
                    try { stopService(new Intent(MainActivity.this, NotifyService.class)); } catch (Exception ignored) {}
                    startNotifyService();
                    NotifAlarm.schedule(MainActivity.this);
                }
            });
        }

        /** 网页登录成功后调：存 token + 拉起后台收消息 */
        @JavascriptInterface
        public void setLogin(final String token) {
            runOnUiThread(new Runnable() {
                @Override public void run() {
                    if (token == null || token.isEmpty()) return;
                    sp.edit().putString("token", token).apply();
                    askNotifPermission();
                    startNotifyService();
                    NotifAlarm.schedule(MainActivity.this);   // 看门狗跟着开
                }
            });
        }

        /** 网页退出登录时调：清掉 token 并停掉服务，别拿旧 token 一直轮询 */
        @JavascriptInterface
        public void setLogout() {
            runOnUiThread(new Runnable() {
                @Override public void run() {
                    sp.edit().remove("token").remove("cursor").apply();
                    NotifAlarm.cancel(MainActivity.this);      // 退出登录就别再叫醒自己了
                    try { stopService(new Intent(MainActivity.this, NotifyService.class)); } catch (Exception ignored) {}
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
    protected void onNewIntent(Intent intent) {
        super.onNewIntent(intent);
        setIntent(intent);
        String room = safeRoom(intent);
        if (room != null) {
            pendingRoom = room;
            tryOpenPendingRoom(0);
        }
    }

    @Override
    protected void onResume() {
        super.onResume();
        NotifyService.inForeground = true;   // App 在前台：网页自己会显示，不用弹通知
        askNotifPermission();                // 退到后台前确保权限拿到了
        startNotifyService();                // 从最近任务回来时确保服务还在
        if (web == null) return;
        web.onResume();
        web.resumeTimers();
        web.requestLayout();
        web.invalidate();
    }

    @Override
    protected void onPause() {
        super.onPause();
        NotifyService.inForeground = false;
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
