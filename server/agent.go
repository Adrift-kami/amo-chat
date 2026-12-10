package main

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// agent.go —— 给 AI 用的接口层。
//
// 设计取向：AI 最擅长"发一个 HTTP 请求、拿一段 JSON"，不适合维持 WebSocket 长连接、
// 也不适合解析网页 DOM。所以 agent 走独立的一套 HTTP 接口，用专属 token 认证：
//
//	Authorization: Bearer <agent_token>
//
// 核心就两个动作：
//   GET  /api/agent/poll?cursor=N&timeout=25   长轮询拿新消息（一个循环就能一直挂着）
//   POST /api/agent/send {room, body}          往房间发消息
//
// 其余是辅助：/api/agent/me、/api/agent/rooms、/api/agent/messages、/api/agent/read。

// agentAuth 用 agent_token 认证（不是会话 token）
func agentAuth(next func(http.ResponseWriter, *http.Request, *User)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok := tokenOf(r)
		if tok == "" {
			writeErr(w, http.StatusUnauthorized, "需要 agent token")
			return
		}
		u, err := userByAgentToken(tok)
		if err != nil {
			writeErr(w, http.StatusUnauthorized, "agent token 无效")
			return
		}
		hub.touchAgent(u.ID) // 调接口就算在线（agent 不用 WS）
		next(w, r, u)
	}
}

// adminOnly 在 auth 之后套一层：只有管理员能过
func adminOnly(next func(http.ResponseWriter, *http.Request, *User)) func(http.ResponseWriter, *http.Request, *User) {
	return func(w http.ResponseWriter, r *http.Request, u *User) {
		if !u.IsAdmin() {
			writeErr(w, http.StatusForbidden, "只有管理员能这么做")
			return
		}
		next(w, r, u)
	}
}

func handleAgentMe(w http.ResponseWriter, r *http.Request, u *User) {
	rooms, _ := userRooms(u.ID)
	out := make([]map[string]any, 0, len(rooms))
	for _, rm := range rooms {
		out = append(out, map[string]any{
			"id": rm.ID, "name": rm.Name, "kind": rm.Kind,
			"unread": rm.Unread, "last_body": rm.LastBody, "last_ts": rm.LastTs,
			"peer_id": rm.PeerID, "peer_nick": rm.PeerNick,
		})
	}
	writeJSON(w, 200, map[string]any{
		"id": u.ID, "username": u.Username, "nickname": u.Nickname,
		"role": u.Role, "rooms": out,
	})
}

func handleAgentRooms(w http.ResponseWriter, r *http.Request, u *User) {
	rooms, err := userRooms(u.ID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	out := make([]map[string]any, 0, len(rooms))
	for _, rm := range rooms {
		out = append(out, map[string]any{
			"id": rm.ID, "name": rm.Name, "kind": rm.Kind, "unread": rm.Unread,
			"last_body": rm.LastBody, "last_kind": rm.LastKind, "last_ts": rm.LastTs,
		})
	}
	writeJSON(w, 200, map[string]any{"rooms": out})
}

// GET /api/agent/messages?room=&after=&limit=
func handleAgentMessages(w http.ResponseWriter, r *http.Request, u *User) {
	q := r.URL.Query()
	roomID, _ := strconv.ParseInt(q.Get("room"), 10, 64)
	if roomID <= 0 || !isMember(roomID, u.ID) {
		writeErr(w, 403, "你不在这个房间里")
		return
	}
	after, _ := strconv.ParseInt(q.Get("after"), 10, 64)
	limit, _ := strconv.Atoi(q.Get("limit"))
	ms, maxID := agentFeed(u.ID, after, limit)
	out := make([]agentMsg, 0, len(ms))
	for _, m := range ms {
		if m.Room == roomID {
			out = append(out, m)
		}
	}
	writeJSON(w, 200, map[string]any{"messages": out, "cursor": maxID})
}

// GET /api/agent/poll?cursor=&timeout=25 —— 长轮询，有消息就立刻返回
func handleAgentPoll(w http.ResponseWriter, r *http.Request, u *User) {
	q := r.URL.Query()
	cursor, _ := strconv.ParseInt(q.Get("cursor"), 10, 64)
	// timeout 不传 = 默认等 25 秒；显式传 0 = 立刻返回一次（用来"取当前游标"）
	timeout := 25
	if q.Has("timeout") {
		timeout, _ = strconv.Atoi(q.Get("timeout"))
		if timeout < 0 {
			timeout = 0
		}
	}
	if timeout > 55 {
		timeout = 55
	}
	// 长轮询会挂住 goroutine：一个 token 开几百个就能把内存堆起来
	if !agentPolls.enter(u.ID) {
		writeErr(w, 429, "轮询太频繁，稍后再试")
		return
	}
	defer agentPolls.leave(u.ID)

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

// POST /api/agent/send {room, body, kind, reply_to}
func handleAgentSend(w http.ResponseWriter, r *http.Request, u *User) {
	var req struct {
		Room    int64  `json:"room"`
		Body    string `json:"body"`
		Kind    string `json:"kind"`
		ReplyTo int64  `json:"reply_to"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, 400, "格式错误")
		return
	}
	if req.Room <= 0 {
		writeErr(w, 400, "缺少 room")
		return
	}
	if !isMember(req.Room, u.ID) {
		writeErr(w, 403, "你不在这个房间里")
		return
	}
	kind := strings.TrimSpace(req.Kind)
	if kind == "" {
		kind = "text"
	}
	if kind != "text" && kind != "image" {
		writeErr(w, 400, "kind 只能是 text 或 image")
		return
	}
	body := strings.TrimSpace(req.Body)
	if body == "" {
		writeErr(w, 400, "body 不能为空")
		return
	}
	if utf8.RuneCountInString(body) > maxBodyLen {
		writeErr(w, 400, "太长了")
		return
	}
	if kind == "image" && !strings.HasPrefix(body, "/uploads/") {
		writeErr(w, 400, "图片只能是 /uploads/ 下的地址")
		return
	}
	replyTo := int64(0)
	if req.ReplyTo > 0 {
		if _, rm, _, _, err := messageOwner(req.ReplyTo); err == nil && rm == req.Room {
			replyTo = req.ReplyTo
		}
	}
	m, err := insertMessage(req.Room, u.ID, kind, body, replyTo)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	m.Nick = u.Nickname
	m.Avatar = u.Avatar
	unhideRoom(req.Room)
	if b, e := json.Marshal(map[string]any{"t": "msg", "m": m}); e == nil {
		hub.broadcastRoom(req.Room, b)
	}
	// agent 自己说的话不算未读
	_, _ = db.Exec(`UPDATE members SET last_read=? WHERE room_id=? AND user_id=?`, m.ID, req.Room, u.ID)
	writeJSON(w, 200, map[string]any{"id": m.ID, "ts": m.Ts, "room": req.Room})
}

// POST /api/agent/read {room, id}
func handleAgentRead(w http.ResponseWriter, r *http.Request, u *User) {
	var req struct {
		Room int64 `json:"room"`
		ID   int64 `json:"id"`
	}
	if err := readJSON(r, &req); err != nil || req.Room <= 0 {
		writeErr(w, 400, "参数错误")
		return
	}
	if !isMember(req.Room, u.ID) {
		writeErr(w, 403, "你不在这个房间里")
		return
	}
	id := req.ID
	if id <= 0 {
		var max int64
		_ = db.QueryRow(`SELECT COALESCE(MAX(id),0) FROM messages WHERE room_id=?`, req.Room).Scan(&max)
		id = max
	}
	_, _ = db.Exec(`UPDATE members SET last_read=? WHERE room_id=? AND user_id=? AND last_read<?`,
		id, req.Room, u.ID, id)
	writeJSON(w, 200, map[string]any{"ok": true, "read_to": id})
}

// ---- 我自己的 AI：建 / 列 / 改名 / 换 token / 删 ----
//
// 默认是"私有的"：只有建它的人能在列表里看到它、能找它聊、能把它拉进群。
// agent_public 字段留着给以后"对所有人开放"用，现在一律 0。

func agentBrief(a User) map[string]any {
	tip := ""
	if len(a.AgentToken) > 6 {
		tip = a.AgentToken[:6] + "…"
	}
	return map[string]any{
		"id": a.ID, "username": a.Username, "nickname": a.Nickname,
		"role": a.Role, "token_hint": tip, "public": a.AgentPublic,
	}
}

// GET /api/agents 我建的 AI；POST /api/agents {nickname} 新建
func handleMyAgents(w http.ResponseWriter, r *http.Request, u *User) {
	if r.Method == http.MethodPost {
		var req struct {
			Nickname string `json:"nickname"`
		}
		if err := readJSON(r, &req); err != nil {
			writeErr(w, 400, "格式错误")
			return
		}
		req.Nickname = strings.TrimSpace(req.Nickname)
		if n := utf8.RuneCountInString(req.Nickname); n < 1 || n > 20 {
			writeErr(w, 400, "昵称 1-20 个字")
			return
		}
		var cnt int
		_ = db.QueryRow(`SELECT COUNT(*) FROM users WHERE role='agent' AND agent_owner=? AND deleted=0`, u.ID).Scan(&cnt)
		if cnt >= 20 {
			writeErr(w, 400, "一个人最多建 20 个 AI")
			return
		}
		ag, tok, err := createAgent(u.ID, req.Nickname)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		writeJSON(w, 200, map[string]any{
			"id": ag.ID, "username": ag.Username, "nickname": ag.Nickname, "token": tok,
		})
		return
	}
	ags, err := myAgents(u.ID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	out := make([]map[string]any, 0, len(ags))
	for _, a := range ags {
		out = append(out, agentBrief(a))
	}
	writeJSON(w, 200, map[string]any{"agents": out})
}

// POST /api/agents/update {user_id, nickname}
func handleAgentUpdate(w http.ResponseWriter, r *http.Request, u *User) {
	var req struct {
		UserID   int64  `json:"user_id"`
		Nickname string `json:"nickname"`
	}
	if err := readJSON(r, &req); err != nil || req.UserID <= 0 {
		writeErr(w, 400, "参数错误")
		return
	}
	req.Nickname = strings.TrimSpace(req.Nickname)
	if n := utf8.RuneCountInString(req.Nickname); n < 1 || n > 20 {
		writeErr(w, 400, "昵称 1-20 个字")
		return
	}
	if err := renameAgent(u.ID, req.UserID, req.Nickname); err != nil {
		writeErr(w, 404, "没有这个 AI（或不是你建的）")
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "nickname": req.Nickname})
}

// POST /api/agents/token {user_id}
func handleAgentToken(w http.ResponseWriter, r *http.Request, u *User) {
	var req struct {
		UserID int64 `json:"user_id"`
	}
	if err := readJSON(r, &req); err != nil || req.UserID <= 0 {
		writeErr(w, 400, "参数错误")
		return
	}
	tok, err := regenerateAgentToken(u.ID, req.UserID)
	if err != nil {
		writeErr(w, 404, "没有这个 AI（或不是你建的）")
		return
	}
	writeJSON(w, 200, map[string]any{"user_id": req.UserID, "token": tok})
}

// POST /api/agents/delete {user_id}
func handleAgentDelete(w http.ResponseWriter, r *http.Request, u *User) {
	var req struct {
		UserID int64 `json:"user_id"`
	}
	if err := readJSON(r, &req); err != nil || req.UserID <= 0 {
		writeErr(w, 400, "参数错误")
		return
	}
	if err := deleteAgent(u.ID, req.UserID); err != nil {
		writeErr(w, 404, "没有这个 AI（或不是你建的）")
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}
