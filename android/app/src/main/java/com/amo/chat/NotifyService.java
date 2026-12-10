package com.amo.chat;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.app.Service;
import android.content.Context;
import android.content.Intent;
import android.content.SharedPreferences;
import android.os.Build;
import android.os.IBinder;
import android.util.Log;

import org.json.JSONArray;
import org.json.JSONObject;

import java.io.BufferedReader;
import java.io.InputStreamReader;
import java.net.HttpURLConnection;
import java.net.URL;
import java.net.URLEncoder;
import java.util.LinkedHashMap;
import java.util.Map;

/**
 * 后台收消息 → 系统通知。**只走一条路：HTTP 长轮询。**
 *
 * 这一版把自写的 WebSocket 客户端砍掉了（WsClient.java 还留在仓库里但不参与）。
 * 原因（经过 codex 独立审查 + 服务端日志验证）：Android 上裸 IP + 自建 SSLSocket
 * 的 TLS 握手会卡住且不认 SO_TIMEOUT，线程一卡就再也不发请求，表现是
 * "服务在跑、常驻通知在、但一条消息都收不到"。
 * 长轮询这条链路被现实反复验证过（服务端日志里几百次请求），所以只留它。
 *
 * 可靠性设计（都是踩过的坑）：
 * 1. **基线游标用 /api/feed?snap=1**，只返回"当前最新 id"。
 *    不能用 cursor=0&timeout=0 —— 那返回的是最早的至多 100 条及其最大 id，
 *    消息多了会从第 100 条开始重播，把旧消息当新消息弹。
 * 2. 单线程串行：一次只有一个请求在飞，失败按 3s→60s 退避，不做并发。
 * 3. 请求超时：连接 15 秒、读 300 秒（服务端最多挂 240 秒）。
 * 4. 看门狗线程：超过 8 分钟没有任何成功，就 disconnect 当前连接逼它重来。
 * 5. 通知抑制用系统的进程 importance（不是静态标志），锁屏一定弹。
 * 6. 精确闹钟看门狗：服务被系统杀掉后每 15 分钟拉起来一次。
 */
public class NotifyService extends Service {

    static final String TAG = "amo-notify";
    static final String CH_SVC = "amo_svc";
    static final String CH_MSG = "amo_msg";
    static final int ID_SVC = 10001;

    /**
     * 一次长轮询挂多久（秒）。
     *
     * 240 秒是省电最优，但这台手机（ColorOS + 未放行电池优化）在息屏后会把
     * 闲置连接掐掉（日志里是 "Software caused connection abort"，约 3 分钟后出现），
     * 于是永远等不到消息。实测下来 60 秒是能稳定活到返回的长度。
     * 放行省电白名单之后可以再调回 240。
     */
    static final int HOLD_SEC = 60;

    public static volatile boolean inForeground = false;   // 仅用于自检显示

    // ---- 自检状态 ----
    public static volatile boolean alive = false;
    public static volatile boolean loopAlive = false;
    public static volatile int pollCount = 0;
    public static volatile int notifyCount = 0;
    public static volatile int suppressedCount = 0;
    public static volatile long lastOkAt = 0;
    public static volatile String lastErr = "";
    public static volatile String connMode = "未连接";
    public static volatile long cursorNow = -1;

    public static String statusText(Context ctx) {
        StringBuilder b = new StringBuilder();
        NotificationManager nm =
                (NotificationManager) ctx.getSystemService(Context.NOTIFICATION_SERVICE);
        boolean perm = true;
        if (Build.VERSION.SDK_INT >= 33) {
            perm = ctx.checkSelfPermission("android.permission.POST_NOTIFICATIONS")
                    == android.content.pm.PackageManager.PERMISSION_GRANTED;
        }
        b.append("通知权限：").append(perm ? "已授予" : "❌ 未授予（通知会被系统丢掉）").append('\n');
        b.append("系统通知总开关：").append(nm.areNotificationsEnabled() ? "开着" : "❌ 关了").append('\n');
        if (Build.VERSION.SDK_INT >= 26) {
            NotificationChannel ch = nm.getNotificationChannel(CH_MSG);
            String imp = ch == null ? "❌ 通道不存在"
                    : (ch.getImportance() == NotificationManager.IMPORTANCE_NONE
                       ? "❌ 消息通道被关掉了" : "正常");
            b.append("消息通道：").append(imp).append('\n');
        }
        b.append("后台服务：").append(alive ? "运行中" : "❌ 没在跑").append('\n');
        String svcErr = ctx.getSharedPreferences("amo", Context.MODE_PRIVATE).getString("svcErr", "");
        if (svcErr != null && !svcErr.isEmpty()) b.append("启动服务错误：").append(svcErr).append('\n');
        b.append("接收线程：").append(loopAlive ? "活着" : "❌ 停了").append('\n');
        b.append("连接方式：").append(connMode).append('\n');
        b.append("游标：").append(cursorNow).append('\n');
        b.append("成功收发：").append(pollCount).append(" 次");
        if (lastOkAt > 0) {
            b.append("，最近 ").append((System.currentTimeMillis() - lastOkAt) / 1000).append(" 秒前");
        }
        b.append('\n');
        b.append("已发通知：").append(notifyCount).append(" 条\n");
        b.append("被压掉（判断在前台）：").append(suppressedCount).append(" 条\n");
        boolean ignoreBat = true;
        try {
            android.os.PowerManager pm =
                    (android.os.PowerManager) ctx.getSystemService(Context.POWER_SERVICE);
            ignoreBat = pm != null && pm.isIgnoringBatteryOptimizations(ctx.getPackageName());
        } catch (Throwable ignored) {
        }
        b.append("电池优化：").append(ignoreBat ? "已放行" : "❌ 未放行（息屏后会被冻结）").append('\n');
        boolean exact = true;
        try {
            if (Build.VERSION.SDK_INT >= 31) {
                android.app.AlarmManager am =
                        (android.app.AlarmManager) ctx.getSystemService(Context.ALARM_SERVICE);
                exact = am != null && am.canScheduleExactAlarms();
            }
        } catch (Throwable ignored) {
        }
        b.append("精确闹钟：").append(exact ? "可用" : "❌ 不可用").append('\n');
        b.append("App 在前台：").append(appVisible(ctx) ? "是（此时不弹通知）" : "否").append('\n');
        if (lastErr != null && !lastErr.isEmpty()) b.append("最近错误：").append(lastErr).append('\n');
        b.append("— 最近日志 —\n").append(traceText(ctx));
        return b.toString();
    }

    public static boolean postTest(Context ctx) {
        try {
            NotificationManager nm =
                    (NotificationManager) ctx.getSystemService(Context.NOTIFICATION_SERVICE);
            if (Build.VERSION.SDK_INT >= 26 && nm.getNotificationChannel(CH_MSG) == null) {
                NotificationChannel c = new NotificationChannel(
                        CH_MSG, "新消息", NotificationManager.IMPORTANCE_HIGH);
                nm.createNotificationChannel(c);
            }
            Notification.Builder b = (Build.VERSION.SDK_INT >= 26)
                    ? new Notification.Builder(ctx, CH_MSG) : new Notification.Builder(ctx);
            b.setSmallIcon(R.drawable.ic_notify)
                    .setContentTitle("墨聊 · 测试通知")
                    .setContentText("看到这条，说明通知权限和通道都通了")
                    .setAutoCancel(true);
            nm.notify(99001, b.build());
            return true;
        } catch (Throwable t) {
            return false;
        }
    }

    /** App 是否真的在眼前（前台 + 亮屏）。用系统状态，不用静态标志（那个会卡住）。 */
    static boolean appVisible(Context ctx) {
        try {
            android.app.ActivityManager.RunningAppProcessInfo info =
                    new android.app.ActivityManager.RunningAppProcessInfo();
            android.app.ActivityManager.getMyMemoryState(info);
            android.os.PowerManager pm =
                    (android.os.PowerManager) ctx.getSystemService(Context.POWER_SERVICE);
            boolean screenOn = pm == null || pm.isInteractive();
            return screenOn && info.importance
                    == android.app.ActivityManager.RunningAppProcessInfo.IMPORTANCE_FOREGROUND;
        } catch (Throwable t) {
            return false;
        }
    }

    // ---------------- 实例 ----------------

    private Thread worker;
    private Thread watchdog;
    private volatile boolean running = false;
    private long cursor = -1;
    private long backoff = 1500;
    private SharedPreferences sp;
    private volatile HttpURLConnection connNow;

    @Override
    public IBinder onBind(Intent i) { return null; }

    @Override
    public void onCreate() {
        super.onCreate();
        sp = getSharedPreferences("amo", MODE_PRIVATE);
        makeChannels();
    }

    @Override
    public int onStartCommand(Intent intent, int flags, int startId) {
        if (running) return START_STICKY;
        running = true;
        try {
            alive = true;
            lastOkAt = System.currentTimeMillis();
            trace("onStartCommand");
            startForegroundCompat();
            trace("startForeground 完成");
            NotifAlarm.schedule(this);
            worker = new Thread(this::loop, "amo-notify");
            worker.setDaemon(true);
            worker.start();
            watchdog = new Thread(this::watch, "amo-notify-wd");
            watchdog.setDaemon(true);
            watchdog.start();
            trace("线程已启动");
        } catch (Throwable t) {
            // 前台化失败：一定要复位，否则以后再 startService 会直接 return，永远起不来
            trace("启动失败: " + t);
            lastErr = "启动失败: " + t;
            running = false;
            alive = false;
            stopSelf();
        }
        return START_STICKY;
    }

    @Override
    public void onDestroy() {
        running = false;
        alive = false;
        loopAlive = false;
        connMode = "未连接";
        HttpURLConnection c = connNow;
        if (c != null) {
            try { c.disconnect(); } catch (Throwable ignored) {}
        }
        if (worker != null) worker.interrupt();
        Log.i(TAG, "服务停止");
        super.onDestroy();
    }

    // ---------------- 通知 ----------------

    private void makeChannels() {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.O) return;
        NotificationManager nm = (NotificationManager) getSystemService(Context.NOTIFICATION_SERVICE);
        if (nm.getNotificationChannel(CH_SVC) == null) {
            NotificationChannel c = new NotificationChannel(CH_SVC, "后台接收", NotificationManager.IMPORTANCE_LOW);
            c.setShowBadge(false);
            c.setSound(null, null);
            c.enableVibration(false);
            nm.createNotificationChannel(c);
        }
        if (nm.getNotificationChannel(CH_MSG) == null) {
            NotificationChannel c = new NotificationChannel(CH_MSG, "新消息", NotificationManager.IMPORTANCE_HIGH);
            c.setShowBadge(true);
            c.enableVibration(true);
            nm.createNotificationChannel(c);
        }
    }

    private void startForegroundCompat() {
        Notification.Builder b = (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O)
                ? new Notification.Builder(this, CH_SVC) : new Notification.Builder(this);
        b.setSmallIcon(R.drawable.ic_notify)
                .setContentTitle("墨聊")
                .setContentText("正在后台接收消息")
                .setOngoing(true)
                .setShowWhen(false)
                .setContentIntent(openApp(null, 0));
        Notification n = b.build();
        if (Build.VERSION.SDK_INT >= 29) {
            startForeground(ID_SVC, n, android.content.pm.ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC);
        } else {
            startForeground(ID_SVC, n);
        }
    }

    private PendingIntent openApp(String room, int reqCode) {
        Intent it = new Intent(this, MainActivity.class);
        it.setFlags(Intent.FLAG_ACTIVITY_NEW_TASK | Intent.FLAG_ACTIVITY_SINGLE_TOP);
        if (room != null) it.putExtra("room", room);
        int flags = PendingIntent.FLAG_UPDATE_CURRENT;
        if (Build.VERSION.SDK_INT >= 23) flags |= PendingIntent.FLAG_IMMUTABLE;
        return PendingIntent.getActivity(this, reqCode, it, flags);
    }

    private void notifyMsg(long room, String roomName, String roomKind, String nick,
                           String kind, String body) {
        String preview = "image".equals(kind) ? "[图片]"
                : "file".equals(kind) ? "[文件]"
                : "revoked".equals(kind) ? "消息已撤回"
                : (body == null ? "" : body);
        if (preview.length() > 120) preview = preview.substring(0, 120) + "…";
        String title, text;
        if ("dm".equals(roomKind) || roomName == null || roomName.isEmpty()) {
            title = nick;
            text = preview;
        } else {
            title = roomName;
            text = nick + "：" + preview;
        }
        Notification.Builder b = (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O)
                ? new Notification.Builder(this, CH_MSG) : new Notification.Builder(this);
        b.setSmallIcon(R.drawable.ic_notify)
                .setContentTitle(title)
                .setContentText(text)
                .setStyle(new Notification.BigTextStyle().bigText(text))
                .setAutoCancel(true)
                .setWhen(System.currentTimeMillis())
                .setShowWhen(true)
                .setContentIntent(openApp(String.valueOf(room), (int) room));
        NotificationManager nm = (NotificationManager) getSystemService(Context.NOTIFICATION_SERVICE);
        try {
            nm.notify(1000 + (int) (room % 90000), b.build());
            notifyCount++;
        } catch (SecurityException e) {
            lastErr = "没有通知权限：" + e.getMessage();
            Log.w(TAG, "没有通知权限，跳过");
        }
    }

    // ---------------- 主循环（只有一个） ----------------

    private void loop() {
        loopAlive = true;
        trace("loop 开始");
        try {
            while (running) {
                String token = sp.getString("token", "");
                if (token == null || token.isEmpty()) {
                    trace("没有 token，停服务");
                    stopSelf();
                    return;
                }
                try {
                    if (cursor < 0) {
                        // 基线：只取"当前最新 id"，不重播历史
                        trace("取基线");
                        JSONObject o = get("/api/feed?snap=1&v=" + BuildConfig.VERSION_CODE,
                                token, 20000);
                        cursor = o.optLong("cursor", 0);
                        sp.edit().putLong("cursor", cursor).apply();
                        cursorNow = cursor;
                        trace("基线=" + cursor);
                    }
                    connMode = "长轮询";
                    JSONObject o = get("/api/feed?cursor=" + cursor + "&timeout=" + HOLD_SEC
                            + "&v=" + BuildConfig.VERSION_CODE + "&fg=" + (appVisible(this) ? 1 : 0),
                            token, HOLD_SEC * 1000 + 60000);
                    handleFeed(o);
                    pollCount++;
                    lastOkAt = System.currentTimeMillis();
                    lastErr = "";
                    backoff = 1500;
                } catch (Exception e) {
                    String msg = String.valueOf(e.getMessage());
                    lastErr = msg.length() > 160 ? msg.substring(0, 160) : msg;
                    trace("轮询失败: " + msg);
                    if (msg.contains("401") || msg.contains("403")) {
                        trace("token 失效，停服务");
                        stopSelf();
                        return;
                    }
                    try {
                        Thread.sleep(backoff);
                    } catch (InterruptedException ie) {
                        return;
                    }
                    // 被系统掐断（abort）时要马上重连，不要退避到一分钟
                    backoff = Math.min(backoff * 2, 15000);
                }
            }
        } catch (Throwable t) {
            trace("loop 异常退出: " + t);
        } finally {
            loopAlive = false;
            trace("loop 结束");
        }
    }

    private void handleFeed(JSONObject o) {
        long next = o.optLong("cursor", cursor);
        JSONArray ms = o.optJSONArray("messages");
        int n = ms == null ? 0 : ms.length();
        if (n > 0) {
            // 同一批里同一个会话只弹一条（显示最后一条）
            Map<Integer, JSONObject> last = new LinkedHashMap<>();
            for (int i = 0; i < n; i++) {
                JSONObject m = ms.optJSONObject(i);
                if (m == null || m.optBoolean("mine", false)) continue;
                last.put(m.optInt("room"), m);
            }
            if (!last.isEmpty()) {
                if (appVisible(this)) {
                    suppressedCount += last.size();
                } else {
                    for (Map.Entry<Integer, JSONObject> e : last.entrySet()) {
                        JSONObject m = e.getValue();
                        notifyMsg(e.getKey(), m.optString("room_name", ""),
                                m.optString("room_kind", ""), m.optString("nick", ""),
                                m.optString("kind", "text"), m.optString("body", ""));
                    }
                }
            }
        }
        if (next > cursor) {
            cursor = next;
            cursorNow = cursor;
            sp.edit().putLong("cursor", cursor).apply();
        }
    }

    /** 看门狗：8 分钟没有成功就掐掉当前连接，逼主循环重来 */
    private void watch() {
        while (running) {
            try {
                Thread.sleep(60000);
            } catch (InterruptedException ie) {
                return;
            }
            if (!alive || !loopAlive) continue;
            long idle = System.currentTimeMillis() - lastOkAt;
            if (idle > 3 * 60 * 1000L) {
                trace("看门狗：卡了 " + (idle / 1000) + " 秒，断开重连");
                lastOkAt = System.currentTimeMillis();
                HttpURLConnection c = connNow;
                if (c != null) {
                    try { c.disconnect(); } catch (Throwable ignored) {}
                }
            }
        }
    }

    private JSONObject get(String path, String token, int readTimeoutMs) throws Exception {
        HttpURLConnection c = (HttpURLConnection) new URL(BuildConfig.SERVER_URL + path).openConnection();
        connNow = c;
        try {
            c.setConnectTimeout(15000);
            c.setReadTimeout(readTimeoutMs);
            c.setRequestProperty("Authorization", "Bearer " + token);
            c.setRequestProperty("Accept", "application/json");
            try (BufferedReader r = new BufferedReader(
                    new InputStreamReader(c.getInputStream(), "UTF-8"))) {
                StringBuilder sb = new StringBuilder();
                String line;
                while ((line = r.readLine()) != null) sb.append(line);
                return new JSONObject(sb.toString());
            }
        } finally {
            connNow = null;
            c.disconnect();
        }
    }

    // ---------------- trace ----------------

    private void trace(String line) {
        try {
            String ts = new java.text.SimpleDateFormat("HH:mm:ss", java.util.Locale.US)
                    .format(new java.util.Date());
            String all = sp.getString("trace", "");
            all = ts + " " + line + "\n" + all;
            if (all.length() > 4000) all = all.substring(0, 4000);
            sp.edit().putString("trace", all).apply();
        } catch (Throwable ignored) {
        }
    }

    static String traceText(Context ctx) {
        String t = ctx.getSharedPreferences("amo", Context.MODE_PRIVATE).getString("trace", "");
        String[] lines = t.split("\n");
        StringBuilder b = new StringBuilder();
        for (int i = 0; i < Math.min(lines.length, 12); i++) {
            if (lines[i] != null && !lines[i].isEmpty()) b.append(lines[i]).append('\n');
        }
        return b.toString();
    }
}
