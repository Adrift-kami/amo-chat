package main

import (
	"net/http"
	"strconv"
	"time"
)

// GET /api/feed?cursor=N&timeout=25
//
// 给 Android 那个常驻通知服务用的长轮询：返回**我所有会话**里游标之后的新消息。
//
// 为什么不复用 WebSocket：
//  1. 服务里跑 WS 要自己实现重连/心跳，还得引 OkHttp（APK 会变大）；
//  2. 长轮询一个 HttpURLConnection 就够，断线重连天然简单（重新发一次请求）；
//  3. 系统把进程冻结再唤醒时，长轮询只会超时然后重发，不会留下半死的连接。
//
// 数据用的是 agentFeed（它本来就按 userID 查），所以表现跟 /api/agent/poll 一致。
// 并发闸门单独一套：同一台手机服务端一条、App 开着时 WS 一条，两者不能互相挤掉。
func handleFeed(w http.ResponseWriter, r *http.Request, u *User) {
	q := r.URL.Query()
	cursor, _ := strconv.ParseInt(q.Get("cursor"), 10, 64)
	if cursor < 0 {
		cursor = 0
	}
	// timeout 不传 = 等 25 秒；显式传 0 = 立刻返回一次（启动时用它取当前游标）
	timeout := 25
	if q.Has("timeout") {
		timeout, _ = strconv.Atoi(q.Get("timeout"))
		if timeout < 0 {
			timeout = 0
		}
	}
	// 手机后台通知用的这条，允许挂很久（默认 240 秒）。
	// 挂得越久 = 射频唤醒次数越少 = 越省电；有消息时仍然立刻返回。
	const maxHold = 300
	if timeout > maxHold {
		timeout = maxHold
	}

	// http.Server 的 WriteTimeout 只有 90 秒 —— 不改这个 deadline，
	// 挂超过 90 秒后写响应会直接失败。长轮询必须自己放宽写超时。
	if rc := http.NewResponseController(w); rc != nil {
		_ = rc.SetWriteDeadline(time.Now().Add(time.Duration(timeout)*time.Second + 30*time.Second))
	}

	// snap=1：只给"当前最新 id"，不返回任何消息。
	// 客户端用它建立基线 —— 不能用 cursor=0&timeout=0 当基线，
	// 那返回的是"最早的至多 100 条"及其最大 id，消息多了就会从中间开始重播。
	if q.Get("snap") == "1" {
		var maxID int64
		_ = db.QueryRow(`SELECT COALESCE(MAX(m.id),0) FROM messages m
			JOIN members mem ON mem.room_id=m.room_id AND mem.user_id=?
			WHERE m.id>mem.join_msg`, u.ID).Scan(&maxID)
		writeJSON(w, 200, map[string]any{"cursor": maxID, "messages": []any{}})
		return
	}

	if !feedPolls.enter(u.ID) {
		writeErr(w, 429, "轮询太频繁，稍后再试")
		return
	}
	defer feedPolls.leave(u.ID)

	deadline := time.Now().Add(time.Duration(timeout) * time.Second)
	for {
		ms, maxID := agentFeed(u.ID, cursor, 100)
		if len(ms) > 0 || time.Now().After(deadline) {
			writeJSON(w, 200, map[string]any{"messages": ms, "cursor": maxID})
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(400 * time.Millisecond):
		}
	}
}
