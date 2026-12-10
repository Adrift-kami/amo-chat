package com.amo.chat;

import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;
import android.content.SharedPreferences;
import android.os.Build;
import android.util.Log;

/**
 * 闹钟响了 / 开机了 —— 只负责把后台服务拉起来（或重新排闹钟）。
 *
 * 这里不搬数据、不发通知，保持极简：任何复杂逻辑出错都会导致"以后再也不醒"。
 */
public class AlarmReceiver extends BroadcastReceiver {

    @Override
    public void onReceive(Context ctx, Intent intent) {
        String action = intent == null ? null : intent.getAction();
        Log.i("amo-alarm", "收到: " + action);

        SharedPreferences sp = ctx.getSharedPreferences("amo", Context.MODE_PRIVATE);
        String token = sp.getString("token", "");
        boolean logged = token != null && !token.isEmpty();

        // 每次触发都重新排下一次，否则只响一次就断了
        if (logged) NotifAlarm.schedule(ctx);

        if (!logged) {
            Log.i("amo-alarm", "还没登录，不拉起服务");
            return;
        }

        try {
            Intent svc = new Intent(ctx, NotifyService.class);
            if (Build.VERSION.SDK_INT >= 26) ctx.startForegroundService(svc);
            else ctx.startService(svc);
        } catch (Exception e) {
            // Android 12+ 对后台启动前台服务有严格限制；精确闹钟是官方豁免之一，
            // 但仍可能被厂商 ROM 拦。拦了也没关系，下次再试。
            Log.w("amo-alarm", "拉起服务失败: " + e);
        }
    }
}
