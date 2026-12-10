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
 * 后台收消息 → 系统通知。
 *
 * 为什么这么做（改之前先看）：
 * 1. 国内手机没法用 FCM，WebView 也不支持 Web Push，所以推送只能自己维持一条连接。
 * 2. 用的是**长轮询** GET /api/feed?cursor=&timeout=25，不是 WebSocket：
 *    服务里跑 WS 要引 OkHttp 还要自己做心跳，长轮询一个 HttpURLConnection 就够，
 *    被系统冻结再唤醒时也只是超时重发，不会留半死连接。
 * 3. 必须是**前台服务**，否则后台几秒就被冻结。代价是通知栏常驻一条
 *    （IMPORTANCE_LOW，静音、可被系统折叠），这是"能收到消息"的必要成本。
 * 4. App 在前台时不发通知（网页里本来就能看到），只推进游标，
 *    所以从后台切回来不会突然弹一堆旧消息。
 * 5. 游标落在 SharedPreferences 里，进程被杀重连不会把历史重播一遍。
 */
public class NotifyService extends Service {

    static final String TAG = "amo-notify";
    static final String CH_SVC = "amo_svc";
    static final String CH_MSG = "amo_msg";
    static final int ID_SVC = 10001;
    /**
     * 长轮询一次挂多久（秒）。
     *
     * 这是**耗电的关键参数**：挂得越久，手机射频被唤醒的次数越少。
     *   25 秒  → 3456 次/天
     *   240 秒 → 360 次/天（少 90%）
     * 微信的心跳是 4~5 分钟一次，跟这个量级相当。
     * 挂住期间没有任何数据在流动，射频是睡的；只在"请求发出"和"响应回来"时醒一下。
     */
    static final int HOLD_SEC = 240;

    /** Activity 可见时置 true —— 那时网页自己会显示，不用打扰 */
    public static volatile boolean inForeground = false;

    // ---- 自检用的状态（网页里的「通知自检」读这些）----
    public static volatile boolean alive = false;      // 服务在跑
    public static volatile boolean loopAlive = false;  // 轮询线程活着
    public static volatile int pollCount = 0;          // 成功轮询次数
    public static volatile int notifyCount = 0;        // 发出去的通知条数
    public static volatile long lastOkAt = 0;          // 最后一次成功（毫秒）
    public static volatile long lastMsgAt = 0;         // 最后一次收到新消息
    public static volatile String lastErr = "";        // 最后一次错误

    /** 给网页看的一行行状态。排查"为什么收不到"全看这个。 */
    public static String statusText(Context ctx) {
        StringBuilder b = new StringBuilder();
        android.app.NotificationManager nm =
                (android.app.NotificationManager) ctx.getSystemService(Context.NOTIFICATION_SERVICE);
        boolean perm = true;
        if (android.os.Build.VERSION.SDK_INT >= 33) {
            perm = ctx.checkSelfPermission("android.permission.POST_NOTIFICATIONS")
                    == android.content.pm.PackageManager.PERMISSION_GRANTED;
        }
        b.append("通知权限：").append(perm ? "已授予" : "❌ 未授予（通知会被系统丢掉）").append('\n');
        b.append("系统通知总开关：").append(nm.areNotificationsEnabled() ? "开着" : "❌ 关了").append('\n');
        if (android.os.Build.VERSION.SDK_INT >= 26) {
            android.app.NotificationChannel ch = nm.getNotificationChannel(CH_MSG);
            String imp = ch == null ? "❌ 通道不存在"
                    : (ch.getImportance() == android.app.NotificationManager.IMPORTANCE_NONE
                       ? "❌ 消息通道被关掉了" : "正常");
            b.append("消息通道：").append(imp).append('\n');
            android.app.NotificationChannel sc = nm.getNotificationChannel(CH_SVC);
            b.append("常驻通道：").append(sc == null ? "❌ 不存在" : "正常").append('\n');
        }
        b.append("后台服务：").append(alive ? "运行中" : "❌ 没在跑").append('\n');
        b.append("轮询线程：").append(loopAlive ? "活着" : "❌ 停了").append('\n');
        b.append("成功轮询：").append(pollCount).append(" 次");
        if (lastOkAt > 0) {
            b.append("，最近 ").append((System.currentTimeMillis() - lastOkAt) / 1000).append(" 秒前");
        }
        b.append('\n');
        b.append("已发通知：").append(notifyCount).append(" 条\n");
        boolean ignoreBat = true;
        try {
            android.os.PowerManager pm =
                    (android.os.PowerManager) ctx.getSystemService(Context.POWER_SERVICE);
            ignoreBat = pm != null && pm.isIgnoringBatteryOptimizations(ctx.getPackageName());
        } catch (Throwable ignored) {
        }
        b.append("电池优化：").append(ignoreBat ? "已放行" : "❌ 未放行（息屏后会被冻结）").append('\n');
        b.append("App 在前台：").append(inForeground ? "是（此时不弹通知）" : "否");
        if (lastErr != null && !lastErr.isEmpty()) {
            b.append("\n最近错误：").append(lastErr);
        }
        return b.toString();
    }

    /** 立刻发一条测试通知：验"权限 + 通道"通不通，跟轮询无关 */
    public static boolean postTest(Context ctx) {
        try {
            android.app.NotificationManager nm =
                    (android.app.NotificationManager) ctx.getSystemService(Context.NOTIFICATION_SERVICE);
            if (android.os.Build.VERSION.SDK_INT >= 26
                    && nm.getNotificationChannel(CH_MSG) == null) {
                android.app.NotificationChannel c = new android.app.NotificationChannel(
                        CH_MSG, "新消息", android.app.NotificationManager.IMPORTANCE_HIGH);
                nm.createNotificationChannel(c);
            }
            Notification.Builder b = (android.os.Build.VERSION.SDK_INT >= 26)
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

    private Thread worker;
    private volatile boolean running = false;
    private long cursor = -1;
    private long backoff = 3000;
    private SharedPreferences sp;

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
        alive = true;
        startForegroundCompat();
        worker = new Thread(this::loop, "amo-notify-poll");
        worker.setDaemon(true);
        worker.start();
        Log.i(TAG, "服务启动");
        return START_STICKY;   // 被系统杀掉后尽量拉回来
    }

    @Override
    public void onDestroy() {
        running = false;
        alive = false;
        loopAlive = false;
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

    private void notifyMsg(int room, String roomName, String roomKind, String nick,
                           String kind, String body) {
        String title, text;
        String preview = "image".equals(kind) ? "[图片]"
                : "file".equals(kind) ? "[文件]"
                : "revoked".equals(kind) ? "消息已撤回" : body;
        if (preview != null && preview.length() > 120) preview = preview.substring(0, 120) + "…";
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
                .setContentIntent(openApp(String.valueOf(room), room));
        NotificationManager nm = (NotificationManager) getSystemService(Context.NOTIFICATION_SERVICE);
        try {
            nm.notify(1000 + (room % 90000), b.build());
        } catch (SecurityException e) {
            Log.w(TAG, "没有通知权限，跳过：" + e.getMessage());
        }
    }

    // ---------------- 主循环 ----------------

    private void loop() {
        loopAlive = true;
        while (running) {
            String token = sp.getString("token", "");
            if (token == null || token.isEmpty()) {
                Log.i(TAG, "没有 token（还没登录或已退出），停服务");
                stopSelf();
                return;
            }
            try {
                if (cursor < 0) cursor = sp.getLong("cursor", -1);
                if (cursor < 0) {
                    // 第一次：只取当前游标，不要把历史消息全弹一遍
                    JSONObject o = get("/api/feed?cursor=0&timeout=0", token);
                    cursor = o.optLong("cursor", 0);
                    sp.edit().putLong("cursor", cursor).apply();
                    backoff = 3000;
                    continue;
                }
                JSONObject o = get("/api/feed?cursor=" + cursor + "&timeout=" + HOLD_SEC, token);
                long next = o.optLong("cursor", cursor);
                JSONArray ms = o.optJSONArray("messages");
                if (ms != null && ms.length() > 0) {
                    // 同一批里同一个会话只发一条通知，显示最后一条（有计数感）
                    Map<Integer, JSONObject> last = new LinkedHashMap<>();
                    for (int i = 0; i < ms.length(); i++) {
                        JSONObject m = ms.optJSONObject(i);
                        if (m == null || m.optBoolean("mine", false)) continue;
                        last.put(m.optInt("room"), m);
                    }
                    lastMsgAt = System.currentTimeMillis();
                    if (!inForeground) {
                        for (Map.Entry<Integer, JSONObject> e : last.entrySet()) {
                            JSONObject m = e.getValue();
                            notifyCount++;
                            notifyMsg(e.getKey(), m.optString("room_name", ""),
                                    m.optString("room_kind", ""), m.optString("nick", ""),
                                    m.optString("kind", "text"), m.optString("body", ""));
                        }
                    }
                }
                if (next > cursor) {
                    cursor = next;
                    sp.edit().putLong("cursor", cursor).apply();
                }
                pollCount++;
                lastOkAt = System.currentTimeMillis();
                lastErr = "";
                backoff = 3000;
            } catch (Exception e) {
                String msg = String.valueOf(e.getMessage());
                lastErr = msg.length() > 160 ? msg.substring(0, 160) : msg;
                Log.w(TAG, "轮询失败（" + backoff + "ms 后重试）：" + msg);
                if (msg.contains("401") || msg.contains("403")) {
                    // token 失效了（被换/被删/退出登录）：别死循环，等下次登录再起
                    Log.i(TAG, "token 失效，停服务");
                    stopSelf();
                    return;
                }
                try {
                    Thread.sleep(backoff);
                } catch (InterruptedException ie) {
                    return;
                }
                backoff = Math.min(backoff * 2, 60000);
            }
        }
    }

    private JSONObject get(String path, String token) throws Exception {
        HttpURLConnection c = (HttpURLConnection) new URL(BuildConfig.SERVER_URL + path).openConnection();
        c.setConnectTimeout(15000);
        c.setReadTimeout(HOLD_SEC * 1000 + 60000);   // 服务端最多挂 HOLD_SEC 秒，再留 60 秒余量
        c.setRequestProperty("Authorization", "Bearer " + token);
        c.setRequestProperty("Accept", "application/json");
        try (BufferedReader r = new BufferedReader(new InputStreamReader(c.getInputStream(), "UTF-8"))) {
            StringBuilder sb = new StringBuilder();
            String line;
            while ((line = r.readLine()) != null) sb.append(line);
            return new JSONObject(sb.toString());
        } finally {
            c.disconnect();
        }
    }
}
