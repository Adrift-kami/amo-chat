package main

import (
	"encoding/json"
	"net/http"
)

// 执行过程直播（v0.65）
//
// bridge 把本机 CLI 跑的过程（命令 / 文件改动 / 中间发言）刷进一条名叫「执行过程」的消息里：
//   POST /api/agent/trace {id?, room, reply_to?, trace}
//   - id=0（或没给）：在 room 里建一条新消息，body="执行过程"，meta={"trace": {...}}，返回 {"ok":true,"id":N}
//   - 给了 id：改那条消息的 meta.trace，然后往房间里广播 patch（前端原地重画，不新发气泡）
//
// trace 是结构化 JSON 对象（内容由 bridge 定，前端按 k 渲染）：
//   {"state":"run|ok|fail","secs":12,"steps":[{"k":"cmd","c":"...","o":"...","r":0}, ...],"tail":"..."}
//
// 规矩：
//   - 只能改自己发的、且 meta 里本来就带 trace 的消息（不许改别人的/普通消息）
//   - trace 是合法 JSON 对象、≤ 12000 字节；合并后的整份 meta ≤ 16000 字节
//   - 建消息照 /api/agent/send 那一套：要 isMember、广播 msg 事件、不给自己涨未读

const (
	maxTraceBytes = 12000
	maxTraceMeta  = 16000
	traceBody     = "执行过程"
)

func handleAgentTrace(w http.ResponseWriter, r *http.Request, u *User) {
	var req struct {
		ID      int64           `json:"id"`
		Room    int64           `json:"room"`
		ReplyTo int64           `json:"reply_to"`
		Trace   json.RawMessage `json:"trace"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, 400, "格式错误")
		return
	}
	if len(req.Trace) == 0 || string(req.Trace) == "null" {
		writeErr(w, 400, "缺 trace")
		return
	}
	if len(req.Trace) > maxTraceBytes {
		writeErr(w, 400, "trace 太大")
		return
	}
	var tj map[string]any
	if json.Unmarshal(req.Trace, &tj) != nil {
		writeErr(w, 400, "trace 必须是 JSON 对象")
		return
	}

	if req.ID > 0 {
		// 改已有的那条：只能改自己发的、撤回不了、本来就带 trace 的消息
		owner, room, _, revoked, err := messageOwner(req.ID)
		if err != nil || owner != u.ID || revoked != 0 {
			writeErr(w, 404, "没有这条消息")
			return
		}
		if !isMember(room, u.ID) {
			writeErr(w, 403, "你不在这个房间")
			return
		}
		var rawMeta string
		if err := db.QueryRow(`SELECT meta FROM messages WHERE id=?`, req.ID).Scan(&rawMeta); err != nil {
			writeErr(w, 404, "没有这条消息")
			return
		}
		mj := map[string]any{}
		if json.Unmarshal([]byte(rawMeta), &mj) != nil || mj == nil {
			mj = map[string]any{}
		}
		if _, ok := mj["trace"]; !ok {
			writeErr(w, 400, "这条消息不是执行过程")
			return
		}
		mj["trace"] = tj
		nb, err := json.Marshal(mj)
		if err != nil || len(nb) > maxTraceMeta {
			writeErr(w, 400, "trace 太大")
			return
		}
		if _, err := db.Exec(`UPDATE messages SET meta=? WHERE id=? AND revoked=0`, string(nb), req.ID); err != nil {
			writeErr(w, 500, "保存失败")
			return
		}
		if msg, err := messageByID(req.ID); err == nil && msg != nil {
			raw, _ := json.Marshal(map[string]any{"t": "patch", "m": msg})
			hub.broadcastRoom(room, raw)
		}
		writeJSON(w, 200, map[string]any{"ok": true, "id": req.ID})
		return
	}

	// 新建：和 /api/agent/send 建一条文本消息一样
	if req.Room <= 0 {
		writeErr(w, 400, "缺少 room")
		return
	}
	if !isMember(req.Room, u.ID) {
		writeErr(w, 403, "你不在这个房间里")
		return
	}
	replyTo := int64(0)
	if req.ReplyTo > 0 {
		if _, rm, _, _, err := messageOwner(req.ReplyTo); err == nil && rm == req.Room {
			replyTo = req.ReplyTo
		}
	}
	metaStr, err := json.Marshal(map[string]any{"trace": tj})
	if err != nil || len(metaStr) > maxTraceMeta {
		writeErr(w, 400, "trace 太大")
		return
	}
	m, err := insertMessageMeta(req.Room, u.ID, "text", traceBody, replyTo, string(metaStr), "agent")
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
	_, _ = db.Exec(`UPDATE members SET last_read=? WHERE room_id=? AND user_id=?`, m.ID, req.Room, u.ID)
	writeJSON(w, 200, map[string]any{"ok": true, "id": m.ID})
}
