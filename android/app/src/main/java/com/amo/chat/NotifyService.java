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
import java.net.SocketTimeoutException;
import java.net.URL;
import java.net.URLEncoder;
import java.util.HashMap;
import java.util.LinkedHashMap;
import java.util.Map;

/**
 * 后台收消息 → 系统通知。
 *
 * 架构（改之前先看）：
 * 1. **主路径是自建 WebSocket 长连接**：`wss://<服务器>/ws?token=...`。
 *    连上后是一条常驻连接，有新消息服务端立刻推过来 —— 和微信那套思路一致。
 *    心跳靠"读超时后发 ping"：280 秒没数据就发一个 ping，等于 4~5 分钟一次心跳，
 *    和微信的间隔同量级，也跟长轮询兜底的耗电量对齐。
 * 2. **兜底是长轮询** `GET /api/feed?cursor=N&timeout=240`。
 *    WS 连续连不上 3 次（代理拦 Upgrade 等）就退回它，跑一轮再重试 WS。
 * 3. **看门狗是精确闹钟**（`NotifAlarm`）：每 15 分钟醒一次，服务死了就拉起来。
 *    我们没有厂商推送通道，被系统杀掉后没有任何东西会主动叫醒它 ——
 *    精确闹钟是系统给的少数几个「后台也能合法启动前台服务」的豁免之一。
 * 4. 必须是**前台服务**，否则后台几秒就被冻结；代价是通知栏常驻一条（IMPORTANCE_LOW）。
 * 5. App 在前台时不发通知（网页自己会显示），所以切回前台不会炸出一堆。
 * 6. 游标落 SharedPreferences，进程被杀重连不会把历史重播一遍。
 */
public class NotifyService extends Service {

    static final String TAG = "amo-notify";
    static final String CH_SVC = "amo_svc";
    static final String CH_MSG = "amo_msg";
    static final int ID_SVC = 10001;

    /** 长轮询兜底：一次挂多久（秒）。挂得越久射频唤醒越少。 */
    static final int HOLD_SEC = 240;
    /** WebSocket 多久没数据就发一次 ping（毫秒）——这就是心跳间隔 */
    static final int WS_IDLE_MS = 280000;

    /** Activity 可见时置 true —— 那时网页自己会显示，不用打扰 */
    public static volatile boolean inForeground = false;

    // ---- 自检用的状态（网页里的「通知自检」读这些）----
    public static volatile boolean alive = false;
    public static volatile boolean loopAlive = false;
    public static volatile int pollCount = 0;
    public static volatile int notifyCount = 0;
    public static volatile int suppressedCount = 0;   // 因为"以为你在前台"被压掉的条数
    public static volatile long lastOkAt = 0;
    public static volatile long lastMsgAt = 0;
    public static volatile String lastErr = "";
    public static volatile String connMode = "未连接";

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
        }
        b.append("后台服务：").append(alive ? "运行中" : "❌ 没在跑").append('\n');
        String svcErr = ctx.getSharedPreferences("amo", Context.MODE_PRIVATE).getString("svcErr", "");
        if (svcErr != null && !svcErr.isEmpty()) b.append("启动服务错误：").append(svcErr).append('\n');
        b.append("连接方式：").append(connMode).append('\n');
        b.append("接收线程：").append(loopAlive ? "活着" : "❌ 停了").append('\n');
        b.append("成功收发：").append(pollCount).append(" 次");
        if (lastOkAt > 0) {
            b.append("，最近 ").append((System.currentTimeMillis() - lastOkAt) / 1000).append(" 秒前");
        }
        b.append('\n');
        b.append("已发通知：").append(notifyCount).append(" 条\n");
        b.append("被压掉（当时判断在前台）：").append(suppressedCount).append(" 条\n");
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
        b.append("精确闹钟：").append(exact ? "可用（每 15 分钟看一次）" : "❌ 不可用（被系统限制）").append('\n');
        boolean visible = false;
        try {
            android.app.ActivityManager.RunningAppProcessInfo info =
                    new android.app.ActivityManager.RunningAppProcessInfo();
            android.app.ActivityManager.getMyMemoryState(info);
            android.os.PowerManager pm2 =
                    (android.os.PowerManager) ctx.getSystemService(Context.POWER_SERVICE);
            visible = (pm2 == null || pm2.isInteractive())
                    && info.importance == android.app.ActivityManager.RunningAppProcessInfo.IMPORTANCE_FOREGROUND;
        } catch (Throwable ignored) {
        }
        b.append("App 在前台：").append(visible ? "是（此时不弹通知）" : "否").append('\n');
        b.append("— 最近日志 —\n").append(traceText(ctx));
        if (lastErr != null && !lastErr.isEmpty()) {
            b.append("\n最近错误：").append(lastErr);
        }
        return b.toString();
    }

    /** 立刻发一条测试通知：验"权限 + 通道"通不通，跟连接无关 */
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
    private WsClient ws;
    private long meId = 0;
    /** 房间 id → {名字, 类型}，从 hello / /api/rooms 拿，通知标题要用 */
    private final Map<Long, String[]> rooms = new HashMap<>();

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
        try {
            running = true;
            alive = true;
            trace("onStartCommand");
            lastOkAt = System.currentTimeMillis();   // 看门狗要有起点，否则永远不触发
            startForegroundCompat();
            trace("startForeground 完成");
            NotifAlarm.schedule(this);          // 看门狗：每 15 分钟确认一次还活着
            trace("闹钟已排");
            worker = new Thread(this::loop, "amo-notify");
            worker.setDaemon(true);
            worker.start();
            Thread wd = new Thread(this::watchdog, "amo-notify-wd");
            wd.setDaemon(true);
            wd.start();
            trace("线程已启动");
        } catch (Throwable t) {
            // 这里一旦抛出去就是崩溃，什么都不留。改成记下来再退。
            trace("onStartCommand 异常: " + t);
            lastErr = "启动失败: " + t;
        }
        return START_STICKY;
    }

    @Override
    public void onDestroy() {
        running = false;
        alive = false;
        loopAlive = false;
        connMode = "未连接";
        if (ws != null) ws.close();
        if (worker != null) worker.interrupt();
        Log.i(TAG, "服务停止");
        super.onDestroy();
    }


    /**
     * App 此刻是否真的在眼前（前台 + 亮屏）。
     *
     * 原来用的是 MainActivity 里维护的静态标志，问题是：只要有一次 onPause 没跑到
     * （ROM 直接杀 Activity、或进程被重建），那个标志就一直停在 true，
     * 于是"后台收不到通知"——消息明明拉到了，被自己压掉了。改用系统的进程 importance。
     */
    private boolean appVisible() {
        try {
            android.app.ActivityManager.RunningAppProcessInfo info =
                    new android.app.ActivityManager.RunningAppProcessInfo();
            android.app.ActivityManager.getMyMemoryState(info);
            android.os.PowerManager pm =
                    (android.os.PowerManager) getSystemService(Context.POWER_SERVICE);
            boolean screenOn = pm == null || pm.isInteractive();
            return screenOn
                    && info.importance == android.app.ActivityManager.RunningAppProcessInfo.IMPORTANCE_FOREGROUND;
        } catch (Throwable t) {
            return false;
        }
    }


    // ---- 追踪日志（崩溃/卡死时唯一的证据）----
    private static final int TRACE_MAX = 40;

    private void trace(String line) {
        try {
            String ts = new java.text.SimpleDateFormat("HH:mm:ss", java.util.Locale.US)
                    .format(new java.util.Date());
            String all = sp.getString("trace", "");
            all = ts + " " + line + "\n" + all;
            if (all.length() > 4000) all = all.substring(0, 4000);
            sp.edit().putString("trace", all).apply();
            traceNet(line);
        } catch (Throwable ignored) {
        }
    }

    /**
     * 把 trace 也发到服务端，这样"卡在哪一步"不用用户截图我也能看到。
     * 独立线程 + 5 秒超时，卡住也不影响主流程。服务端 /api/feed 会把 query 记进日志。
     */
    private void traceNet(final String line) {
        final String token = sp.getString("token", "");
        if (token == null || token.isEmpty()) return;
        new Thread(() -> {
            try {
                String q = "/api/feed?cursor=0&timeout=0&v=" + BuildConfig.VERSION_CODE
                        + "&stage=trace&m=" + URLEncoder.encode(
                        line.length() > 70 ? line.substring(0, 70) : line, "UTF-8");
                get(q, token, 5000);
            } catch (Throwable ignored) {
            }
        }, "amo-trace").start();
    }

    static String traceText(Context ctx) {
        String t = ctx.getSharedPreferences("amo", Context.MODE_PRIVATE).getString("trace", "");
        String[] lines = t.split("\n");
        StringBuilder b = new StringBuilder();
        int n = Math.min(lines.length, 12);
        for (int i = 0; i < n; i++) {
            if (lines[i] != null && !lines[i].isEmpty()) b.append(lines[i]).append('\n');
        }
        return b.toString();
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
        String title, text;
        String preview = "image".equals(kind) ? "[图片]"
                : "file".equals(kind) ? "[文件]"
                : "revoked".equals(kind) ? "消息已撤回"
                : (body == null ? "" : body);
        if (preview.length() > 120) preview = preview.substring(0, 120) + "…";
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
            Log.w(TAG, "没有通知权限，跳过：" + e.getMessage());
        }
    }

    // ---------------- 主循环 ----------------

    private void loop() {
        loopAlive = true;
        trace("loop 开始");
        int wsFails = 0;
        int coolRounds = 0;
        int authFails = 0;   // 已经连续走了几轮长轮询兜底
        while (running) {
            String token = sp.getString("token", "");
            if (token == null || token.isEmpty()) {
                Log.i(TAG, "没有 token（还没登录或已退出），停服务");
                stopSelf();
                return;
            }
            try {
                if (cursor < 0) {
                    // 启动信标：服务端日志里出现 stage=start 就说明服务真的跑起来了
                    trace("启动信标");
                    JSONObject o = get("/api/feed?cursor=0&timeout=0&v=" + BuildConfig.VERSION_CODE
                            + "&stage=start", token, 20000);
                    cursor = o.optLong("cursor", 0);
                    sp.edit().putLong("cursor", cursor).apply();
                    trace("信标返回 cursor=" + cursor);
                }
                if (wsFails >= 1 && coolRounds < 5) {
                    // WS 反复连不上：先在长轮询上待 5 轮（每轮 240 秒 ≈ 20 分钟）再回去试，
                    // 否则会在"WS 秒失败 → 长轮询 → WS 秒失败"之间疯狂打转。
                    trace("长轮询兜底 " + (coolRounds + 1) + "/5 轮");
                    runLongPoll(token);
                    coolRounds++;
                    wsFails = 3;
                } else {
                    wsFails = 0;
                    coolRounds = 0;
                    runWs(token);              // 主路径：长连接，正常情况一直不返回
                }
            } catch (Exception e) {
                String msg = String.valueOf(e.getMessage());
                lastErr = msg.length() > 160 ? msg.substring(0, 160) : msg;
                wsFails++;
                trace("连接失败: " + msg);
                if (msg.contains("401") || msg.contains("403")) {
                    // 只在"真的 HTTP 请求"被拒时才认定 token 失效（WS 握手失败可能有别的解释）
                    authFails++;
                    if (authFails >= 4) {
                        trace("连续 4 次 401，停服务");
                        stopSelf();
                        return;
                    }
                } else {
                    authFails = 0;
                }
                Log.w(TAG, "连接失败（" + backoff + "ms 后重试，wsFails=" + wsFails + "）：" + msg);
                try {
                    Thread.sleep(backoff);
                } catch (InterruptedException ie) {
                    return;
                }
                backoff = Math.min(backoff * 2, 60000);
            }
        }
    }

    /**
     * 看门狗：6 分钟没有"进展"就把连接掐掉，逼主循环重连/退回长轮询。
     *
     * 为什么需要：主循环是阻塞式的（读 socket / 读 HTTP）。任何一处卡住，
     * 线程就再也不动了 —— 服务看着还活着（常驻通知在），但一条消息都收不到。
     * 这次就是卡在 TLS 握手（startHandshake 没设超时）。除了修那个根因，
     * 再加一道"卡住就自杀重来"，以后不管卡在哪都能自愈。
     */
    private void watchdog() {
        while (running) {
            try {
                Thread.sleep(60000);
            } catch (InterruptedException ie) {
                return;
            }
            long last = lastOkAt;
            if (!alive || last <= 0) continue;
            long idle = System.currentTimeMillis() - last;
            if (idle > 6 * 60 * 1000L) {
                trace("看门狗：卡了 " + (idle / 1000) + " 秒，强制重连");
                lastOkAt = System.currentTimeMillis();   // 先复位，免得反复触发
                WsClient c = ws;
                if (c != null) {
                    try {
                        c.close();
                    } catch (Throwable ignored) {
                    }
                }
                ws = null;
                connMode = "重连中";
            }
        }
    }

    /** 主路径：WebSocket 长连接。正常情况一直挂在这里，断线才抛异常返回。 */
    private void runWs(String token) throws Exception {
        String base = BuildConfig.SERVER_URL;
        String wsUrl = (base.startsWith("https") ? "wss" : "ws")
                + base.substring(base.indexOf("://") + 3)
                + "/ws?token=" + URLEncoder.encode(token, "UTF-8")
                + "&v=" + BuildConfig.VERSION_CODE;
        final WsClient c = new WsClient(wsUrl);
        ws = c;                       // 先挂上引用：卡住时看门狗能把它关掉
        trace("WS 握手…");
        // 不能只靠 SO_TIMEOUT：某些 Android TLS 实现在 startHandshake 里不认它，
        // 会一直等到服务器说话（我们这台是裸 IP、无 SNI 的场景，正好撞上）。
        // 所以握手放到独立线程，主线程只等 25 秒，超了就把 socket 关掉当失败。
        final Exception[] herr = new Exception[1];
        Thread ht = new Thread(() -> {
            try {
                c.connect(20000);
            } catch (Exception e) {
                herr[0] = e;
            }
        }, "amo-ws-handshake");
        ht.setDaemon(true);
        ht.start();
        ht.join(12000);
        if (ht.isAlive()) {
            try { c.close(); } catch (Throwable ignored) {}
            throw new java.io.IOException("握手超时 12 秒（线程还挂着）");
        }
        if (herr[0] != null) throw herr[0];
        trace("WS 已连上");
        // 握手的 20 秒超时是给 connect 用的；连接建立后要改成"空闲这么久才发心跳"，
        // 否则每 20 秒就超时一次 → 每 20 秒一个 ping，比长轮询还费电。
        c.setTimeout(WS_IDLE_MS);
        connMode = "WebSocket（长连接）";
        lastOkAt = System.currentTimeMillis();
        lastErr = "";
        backoff = 3000;
        Log.i(TAG, "WS 已连接");
        try {
            while (running) {
                String txt;
                try {
                    txt = c.readText();
                } catch (SocketTimeoutException te) {
                    // 4~5 分钟没数据 → 发心跳，确认连接还活着
                    c.sendPing();
                    lastOkAt = System.currentTimeMillis();
                    pollCount++;
                    continue;
                }
                if (txt == null) continue;
                JSONObject o = new JSONObject(txt);
                String t = o.optString("t");
                if ("hello".equals(t)) {
                    JSONObject me = o.optJSONObject("user");
                    if (me != null) meId = me.optLong("id", 0);
                    applyRooms(o.optJSONArray("rooms"));
                    pollCount++;
                    lastOkAt = System.currentTimeMillis();
                } else if ("msg".equals(t)) {
                    onWsMsg(o.optJSONObject("m"));
                    pollCount++;
                    lastOkAt = System.currentTimeMillis();
                } else if ("room_new".equals(t)) {
                    refreshRooms(token);
                }
                // presence / typing / patch / members_changed：通知用不上，忽略
            }
        } finally {
            c.close();
            ws = null;
            connMode = "未连接";
        }
    }

    private void applyRooms(JSONArray arr) {
        if (arr == null) return;
        rooms.clear();
        for (int i = 0; i < arr.length(); i++) {
            JSONObject r = arr.optJSONObject(i);
            if (r == null) continue;
            long id = r.optLong("id");
            String kind = r.optString("kind", "");
            // 私聊房名是"创建者视角的对方昵称"，对接收方是错的，所以用 peer_nick
            String name = "dm".equals(kind) ? r.optString("peer_nick", "") : r.optString("name", "");
            rooms.put(id, new String[]{name, kind});
        }
    }

    /** 新会话出现时刷新房间表（私聊通知要用对方昵称当标题） */
    private void refreshRooms(String token) {
        try {
            JSONObject o = get("/api/rooms", token, 15000);
            applyRooms(o.optJSONArray("rooms"));
        } catch (Exception e) {
            Log.w(TAG, "刷新房间失败: " + e.getMessage());
        }
    }

    private void onWsMsg(JSONObject m) {
        if (m == null) return;
        long room = m.optLong("room");
        long user = m.optLong("user");
        if (meId != 0 && user == meId) return;   // 自己发的
        lastMsgAt = System.currentTimeMillis();
        if (appVisible()) { suppressedCount++; return; }   // 真的在前台：网页自己显示
        String[] meta = rooms.get(room);
        String name = meta == null ? "" : meta[0];
        String kind = meta == null ? "" : meta[1];
        notifyMsg(room, name, kind, m.optString("nick", ""),
                m.optString("kind", "text"), m.optString("body", ""));
    }

    /** 兜底路径：长轮询。WS 走不通时用一轮。 */
    private void runLongPoll(String token) throws Exception {
        connMode = "长轮询（兜底）";
        if (cursor < 0) cursor = sp.getLong("cursor", -1);
        if (cursor < 0) {
            JSONObject o = get("/api/feed?cursor=0&timeout=0", token, 20000);
            cursor = o.optLong("cursor", 0);
            sp.edit().putLong("cursor", cursor).apply();
            return;
        }
        String q = "/api/feed?cursor=" + cursor + "&timeout=" + HOLD_SEC
                + "&v=" + BuildConfig.VERSION_CODE + "&fg=" + (appVisible() ? 1 : 0);
        if (lastErr != null && !lastErr.isEmpty()) {
            // 把最近一次错误(尤其是 WS 握手失败的原因)塞进 URL，
            // 服务端 /api/feed 会把 query 记进日志 —— 不用用户截图我就能看到
            String e = lastErr;
            if (e.length() > 90) e = e.substring(0, 90);
            q += "&e=" + URLEncoder.encode(e, "UTF-8");
        }
        JSONObject o = get(q, token,
                HOLD_SEC * 1000 + 60000);
        long next = o.optLong("cursor", cursor);
        JSONArray ms = o.optJSONArray("messages");
        if (ms != null && ms.length() > 0) {
            Map<Integer, JSONObject> last = new LinkedHashMap<>();
            for (int i = 0; i < ms.length(); i++) {
                JSONObject m = ms.optJSONObject(i);
                if (m == null || m.optBoolean("mine", false)) continue;
                last.put(m.optInt("room"), m);
            }
            lastMsgAt = System.currentTimeMillis();
            if (appVisible()) {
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
        if (next > cursor) {
            cursor = next;
            sp.edit().putLong("cursor", cursor).apply();
        }
        pollCount++;
        lastOkAt = System.currentTimeMillis();
        lastErr = "";
        backoff = 3000;
    }

    private JSONObject get(String path, String token, int readTimeoutMs) throws Exception {
        HttpURLConnection c = (HttpURLConnection) new URL(BuildConfig.SERVER_URL + path).openConnection();
        c.setConnectTimeout(15000);
        c.setReadTimeout(readTimeoutMs);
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
