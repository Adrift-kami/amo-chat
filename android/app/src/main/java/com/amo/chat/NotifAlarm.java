package com.amo.chat;

import android.app.AlarmManager;
import android.app.PendingIntent;
import android.content.Context;
import android.content.Intent;
import android.os.Build;
import android.util.Log;

/**
 * 精确闹钟看门狗：每 15 分钟醒一次，只做一件事 —— **服务死了就把它拉起来**。
 *
 * 为什么需要它：前台服务已经是 Android 允许的最高档存活方式，但厂商 ROM 仍会冻结/杀掉。
 * 一旦被杀，没有任何机制会主动叫醒它（我们没有厂商推送通道）。
 * 精确闹钟是系统给的少数几个「后台也能合法启动前台服务」的豁免之一，
 * 所以它能在 Doze 里把服务重新拉起来。
 *
 * 为什么是 15 分钟：`setExactAndAllowWhileIdle` 在 Doze 下系统限制「每 9 分钟最多一次」，
 * 15 分钟留余量；同时它只负责"重启服务"，不负责搬数据，频率低一点更省电。
 */
class NotifAlarm {

    static final String TAG = "amo-alarm";
    static final int REQ = 7001;
    static final long INTERVAL_MS = 15 * 60 * 1000L;

    static PendingIntent pi(Context ctx) {
        Intent i = new Intent(ctx, AlarmReceiver.class);
        i.setAction("com.amo.chat.WATCHDOG");
        int flags = PendingIntent.FLAG_UPDATE_CURRENT;
        if (Build.VERSION.SDK_INT >= 23) flags |= PendingIntent.FLAG_IMMUTABLE;
        return PendingIntent.getBroadcast(ctx, REQ, i, flags);
    }

    /** 排下一次。每次触发后都要重新排（setExact 是一次性的）。 */
    static void schedule(Context ctx) {
        AlarmManager am = (AlarmManager) ctx.getSystemService(Context.ALARM_SERVICE);
        if (am == null) return;
        long at = System.currentTimeMillis() + INTERVAL_MS;
        PendingIntent p = pi(ctx);
        try {
            if (Build.VERSION.SDK_INT >= 23) {
                // 允许在 Doze 里触发，这是保活的关键
                am.setExactAndAllowWhileIdle(AlarmManager.RTC_WAKEUP, at, p);
            } else {
                am.setExact(AlarmManager.RTC_WAKEUP, at, p);
            }
            Log.i(TAG, "下次看门狗：" + INTERVAL_MS / 60000 + " 分钟后");
        } catch (SecurityException e) {
            // 老系统/没给权限：退回非精确闹钟（Doze 下可能被推迟，但聊胜于无）
            Log.w(TAG, "精确闹钟被拒，退回非精确: " + e.getMessage());
            try {
                am.set(AlarmManager.RTC_WAKEUP, at, p);
            } catch (Exception ignored) {
            }
        }
    }

    static void cancel(Context ctx) {
        AlarmManager am = (AlarmManager) ctx.getSystemService(Context.ALARM_SERVICE);
        if (am != null) {
            try {
                am.cancel(pi(ctx));
            } catch (Exception ignored) {
            }
        }
    }
}
