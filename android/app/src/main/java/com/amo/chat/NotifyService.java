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

    /** Activity 可见时置 true —— 那时网页自己会显示，不用打扰 */
    public static volatile boolean inForeground = false;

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
                JSONObject o = get("/api/feed?cursor=" + cursor + "&timeout=25", token);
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
                    if (!inForeground) {
                        for (Map.Entry<Integer, JSONObject> e : last.entrySet()) {
                            JSONObject m = e.getValue();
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
                backoff = 3000;
            } catch (Exception e) {
                String msg = String.valueOf(e.getMessage());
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
        c.setReadTimeout(45000);        // 服务端最长挂 25 秒，留足余量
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
