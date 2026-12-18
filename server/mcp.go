package main

// mcp.go —— 墨聊的 MCP server（照 agentes-chat ADR 0119「作为远程 MCP server 给 AI 应用用」的思路）。
//
// 目的：让 Claude / Claude Code / Cursor / ChatGPT 这类外面的大模型把「墨聊」当工具用——
// 读我的会话、读聊天记录、搜消息、看人、替我发一句话。
//
// 和 agentes 的差别（有意简化）：
//   - 他们自带一套 OAuth 2.1（aga_/agf_/agp_ 三种 token、CIMD/DCR、consent 页）；
//     我们没人手搞那一套，直接用墨聊的登录 token（Authorization: Bearer <token>），
//     在客户端配置里填一次就行（Claude Code: --header "Authorization: Bearer ..."）。
//   - 无状态：不存 session id，不发 SSE 流，每个 POST 一个 JSON-RPC 请求 → 一个 JSON 响应。
//     方法只实现：initialize / notifications/*（直接 202）/ ping / tools/list / tools/call。
//   - 权限 = 这个 token 本人的权限：只能看自己在的房间（isMember）、只能按本人身份发消息。
//
// 路由：POST /mcp（见 main.go）。

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

type mcpRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// mcpProtocolVersions 我们讲得通的修订版；客户端要哪个（在列表里）就回哪个，否则回最新的
var mcpProtocolVersions = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

func handleMCP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "MCP 端点只收 POST（无状态的 Streamable HTTP）", http.StatusMethodNotAllowed)
		return
	}
	u, err := userByToken(tokenOf(r))
	if err != nil {
		// AI 自己的 agent token 也能用（本机 CLI 的 MCP 工具走这个）
		if ag, aerr := userByAgentToken(tokenOf(r)); aerr == nil {
			u, err = ag, nil
		}
	}
	if err != nil {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeErr(w, 401, "需要 Authorization: Bearer <墨聊登录 token>")
		return
	}
	if !userMsgLimiter.allow("mcp:"+itoa(u.ID), 120, time.Minute) {
		writeErr(w, 429, "调得太频繁了，歇一会儿")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
	if err != nil {
		w.WriteHeader(400)
		return
	}
	if len(body) > 1<<20 {
		writeErr(w, 413, "请求体太大（上限 1MB）")
		return
	}
	var req struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}
	if json.Unmarshal(body, &req) != nil {
		writeMCPError(w, nil, -32700, "不是有效的 JSON（Parse error）")
		return
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		writeMCPError(w, nil, -32600, "不是有效的 JSON-RPC 请求（要 jsonrpc=\"2.0\" + method）")
		return
	}
	// 通知（没有 id）不回内容
	if len(req.ID) == 0 || string(req.ID) == "null" {
		if strings.HasPrefix(req.Method, "notifications/") {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		writeMCPError(w, nil, -32600, "缺少 id")
		return
	}
	// id 只能是字符串或数字（对象/数组/布尔算无效请求）
	if id0 := strings.TrimSpace(string(req.ID)); id0 == "" || !(id0[0] == '"' || id0[0] == '-' || (id0[0] >= '0' && id0[0] <= '9')) {
		writeMCPError(w, nil, -32600, "id 只能是字符串或数字")
		return
	}
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		ver := "2025-06-18"
		for _, v := range mcpProtocolVersions {
			if p.ProtocolVersion == v {
				ver = v
				break
			}
		}
		instr := "墨聊是自建的私人聊天室。先 list_rooms 看你在哪些房间，再用 read_messages / search_messages 读，" +
			"要说话就 send_message（用你 token 本人的身份）。只能看到自己所在的房间。"
		if u.IsAgent() {
			// 通过本机 bridge 接的 AI：回答正文由 bridge 发出去，自己再调 send_message 就会一句回两遍
			instr += "如果你是通过本机 bridge 接的：回答直接写在正文里就行，bridge 会替你发出去，别再用 send_message 重复发。"
		}
		writeMCPResult(w, req.ID, map[string]any{
			"protocolVersion": ver,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "amo-chat", "title": "墨聊", "version": "0.65"},
			"instructions":    instr,
		})
	case "ping":
		writeMCPResult(w, req.ID, map[string]any{})
	case "tools/list":
		writeMCPResult(w, req.ID, map[string]any{"tools": mcpTools()})
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if json.Unmarshal(req.Params, &p) != nil || p.Name == "" {
			writeMCPError(w, req.ID, -32602, "tools/call 缺少 name")
			return
		}
		text, isErr := mcpCallTool(u, p.Name, p.Arguments)
		writeMCPResult(w, req.ID, map[string]any{
			"content": []map[string]any{{"type": "text", "text": text}},
			"isError": isErr,
		})
	default:
		writeMCPError(w, req.ID, -32601, "不支持的方法："+req.Method)
	}
}

func writeMCPResult(w http.ResponseWriter, id json.RawMessage, result any) {
	writeJSON(w, 200, map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func writeMCPError(w http.ResponseWriter, id json.RawMessage, code int, msg string) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	writeJSON(w, 200, map[string]any{"jsonrpc": "2.0", "id": id,
		"error": mcpRPCError{Code: code, Message: msg}})
}

// mcpTools 工具清单（JSON Schema 的 inputSchema）。描述写清楚「能干嘛、要什么」，模型自己挑。
func mcpTools() []map[string]any {
	return []map[string]any{
		{
			"name":        "list_rooms",
			"description": "列出你在墨聊里的会话（私聊和群聊）：id、名字、类型、未读数、最后一条消息。",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			"name":        "read_messages",
			"description": "读某个房间最近的聊天记录（旧→新）。只能读你在的房间；进群前的历史读不到。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"room_id": map[string]any{"type": "integer", "description": "房间 id（来自 list_rooms）"},
					"limit":   map[string]any{"type": "integer", "description": "最多几条，1-100，默认 30"},
					"before":  map[string]any{"type": "integer", "description": "可选：只看这条消息 id 之前的（翻页用）"},
				},
				"required": []string{"room_id"},
			},
		},
		{
			"name":        "search_messages",
			"description": "在墨聊里搜消息（按关键词，只搜你能看到的房间）。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query":   map[string]any{"type": "string", "description": "关键词（≤50 字）"},
					"room_id": map[string]any{"type": "integer", "description": "可选：只搜这个房间"},
				},
				"required": []string{"query"},
			},
		},
		{
			"name":        "list_people",
			"description": "看墨聊里的人（按昵称或用户名搜，可以不带关键词）；返回 id、昵称、用户名、是不是 AI、能不能直接聊。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "可选：昵称/用户名的关键字"},
				},
			},
		},
		{
			"name":        "send_message",
			"description": "用你 token 本人的身份，在某个房间发一条文字消息（会实时出现在所有人的墨聊里）。只发你真想发出去的话。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"room_id":  map[string]any{"type": "integer", "description": "房间 id"},
					"body":     map[string]any{"type": "string", "description": "消息正文（≤4000 字）"},
					"reply_to": map[string]any{"type": "integer", "description": "可选：引用回复某条消息的 id"},
					"thread":   map[string]any{"type": "integer", "description": "可选：发到某个话题下面（根消息 id）"},
				},
				"required": []string{"room_id", "body"},
			},
		},
		{
			"name":        "get_context",
			"description": "取某个会话的上下文（最近消息 id/昵称/类型/正文 + 你自己的记忆本笔记）——AI 账号用它省得自己拼历史。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"room_id": map[string]any{"type": "integer", "description": "房间 id"},
					"limit":   map[string]any{"type": "integer", "description": "最近几条，1-50，默认 15"},
				},
				"required": []string{"room_id"},
			},
		},
		{
			"name":        "remember",
			"description": "把一条事情记进你自己的记忆本（只有 AI 账号能用；以后每次上下文都会带上）。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"text": map[string]any{"type": "string", "description": "要记住的事（≤500 字）"},
				},
				"required": []string{"text"},
			},
		},
	}
}

func mcpMarshal(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// mcpCallTool 执行一个工具。返回 (给模型的文本, 是否出错)。
func mcpCallTool(u *User, name string, rawArgs json.RawMessage) (string, bool) {
	var args struct {
		RoomID  int64  `json:"room_id"`
		Limit   int    `json:"limit"`
		Before  int64  `json:"before"`
		Query   string `json:"query"`
		Body    string `json:"body"`
		ReplyTo int64  `json:"reply_to"`
		Thread  int64  `json:"thread"`
		Text    string `json:"text"`
	}
	if len(rawArgs) > 0 && string(rawArgs) != "null" {
		if json.Unmarshal(rawArgs, &args) != nil {
			return "参数不是合法的 JSON 对象", true
		}
	}
	switch name {
	case "list_rooms":
		rooms, err := userRooms(u.ID)
		if err != nil {
			return "读会话失败：" + err.Error(), true
		}
		out := make([]map[string]any, 0, len(rooms))
		for _, rm := range rooms {
			nm := rm.Name
			kind := rm.Kind
			var members []map[string]any
			if rm.Kind == "dm" {
				if rm.PeerNick != "" {
					nm = rm.PeerNick
				}
				if rm.PeerID != 0 {
					members = []map[string]any{{"id": rm.PeerID, "nick": rm.PeerNick, "role": "user"}}
				}
			} else {
				for _, m := range rm.Members {
					members = append(members, map[string]any{"id": m.ID, "nick": m.Nickname, "role": m.Role})
				}
			}
			out = append(out, map[string]any{
				"id": rm.ID, "name": nm, "kind": kind, "unread": rm.Unread,
				"last_ts": rm.LastTs, "last_body": clipRunes(rm.LastBody, 120),
				"members": members,
			})
		}
		return mcpMarshal(map[string]any{"me": map[string]any{"id": u.ID, "nickname": u.Nickname, "username": u.Username}, "rooms": out}), false

	case "read_messages":
		if args.RoomID <= 0 || !isMember(args.RoomID, u.ID) {
			return "你不在这个房间里（或房间不存在）", true
		}
		limit := args.Limit
		if limit <= 0 {
			limit = 30
		}
		if limit > 100 {
			limit = 100
		}
		ms, err := latestMessages(args.RoomID, u.ID, args.Before, limit)
		if err != nil {
			return "读消息失败：" + err.Error(), true
		}
		out := make([]map[string]any, 0, len(ms))
		for _, m := range ms {
			it := map[string]any{"id": m.ID, "user": m.User, "nick": m.Nick, "kind": m.Kind,
				"body": clipRunes(m.Body, 1000), "ts": m.Ts}
			if m.ReplyTo != 0 {
				it["reply_to"] = m.ReplyTo
			}
			if m.Revoked != 0 {
				it["revoked"] = true
			}
			if m.Meta != "" {
				it["has_card"] = true
			}
			out = append(out, it)
		}
		return mcpMarshal(map[string]any{"room_id": args.RoomID, "messages": out}), false

	case "search_messages":
		q := strings.TrimSpace(args.Query)
		if q == "" {
			return "query 不能为空", true
		}
		if utf8.RuneCountInString(q) > 50 {
			return "query 太长（≤50 字）", true
		}
		if args.RoomID > 0 && !isMember(args.RoomID, u.ID) {
			return "你不在这个房间里", true
		}
		hits, err := searchMessages(u.ID, q, args.RoomID, 50)
		if err != nil {
			return "搜索失败：" + err.Error(), true
		}
		return mcpMarshal(map[string]any{"query": q, "hits": hits}), false

	case "list_people":
		users, err := allUsers()
		if err != nil {
			return "读用户失败：" + err.Error(), true
		}
		q := strings.ToLower(strings.TrimSpace(args.Query))
		out := []map[string]any{}
		for _, x := range users {
			if x.ID == u.ID {
				continue
			}
			if x.IsAgent() && x.AgentOwner != u.ID {
				continue // 别人的私有 AI 不列（跟 /api/users 一样）
			}
			if q != "" && !strings.Contains(strings.ToLower(x.Nickname), q) &&
				!strings.Contains(strings.ToLower(x.Username), q) {
				continue
			}
			out = append(out, map[string]any{
				"id": x.ID, "nickname": x.Nickname, "username": x.Username,
				"role": x.Role, "can_chat": canDM(u, &x),
			})
			if len(out) >= 50 {
				break
			}
		}
		return mcpMarshal(map[string]any{"people": out}), false

	case "send_message":
		if args.RoomID <= 0 || !isMember(args.RoomID, u.ID) {
			return "你不在这个房间里（或房间不存在）", true
		}
		body := strings.TrimSpace(args.Body)
		if body == "" {
			return "body 不能为空", true
		}
		if utf8.RuneCountInString(body) > maxBodyLen {
			return "太长了（最多 4000 字）", true
		}
		replyTo := int64(0)
		if args.ReplyTo > 0 {
			if _, room, _, _, err := messageOwner(args.ReplyTo); err == nil && room == args.RoomID && args.ReplyTo > joinMsg(args.RoomID, u.ID) {
				replyTo = args.ReplyTo
			}
		}
		// 话题：和 WS 发消息同一套校验（根在本房间、未撤回、根自己不在话题里、入群之后）
		threadRoot := int64(0)
		if args.Thread > 0 {
			_, trom, _, trev, terr := messageOwner(args.Thread)
			var tparent int64
			if terr == nil {
				_ = db.QueryRow(`SELECT thread_root FROM messages WHERE id=?`, args.Thread).Scan(&tparent)
			}
			if terr != nil || trom != args.RoomID || trev != 0 || tparent != 0 || args.Thread <= joinMsg(args.RoomID, u.ID) {
				return "thread 不是这个房间里的话题根（或你看不到它）", true
			}
			threadRoot = args.Thread
		}
		// 群选项「慢速模式」：跟 WS 发消息同一条规矩（普通成员受限，群主/群管理员/站管理员/agent 不受限）
		if blocked, msg := slowModeBlocked(args.RoomID, u); blocked {
			return msg, true
		}
		m, err := insertMessageFull(args.RoomID, u.ID, "text", body, "", 0, replyTo)
		if err != nil {
			return "发送失败：" + err.Error(), true
		}
		m.Nick = u.Nickname
		m.Avatar = u.Avatar
		if threadRoot > 0 {
			_ = setThreadRoot(m.ID, threadRoot)
			m.ThreadRoot = threadRoot
		}
		unhideRoom(args.RoomID)
		if b, e := json.Marshal(map[string]any{"t": "msg", "m": m}); e == nil {
			hub.broadcastRoom(args.RoomID, b)
		}
		return mcpMarshal(map[string]any{"ok": true, "id": m.ID, "room_id": args.RoomID, "ts": m.Ts}), false

	case "get_context":
		if args.RoomID <= 0 || !isMember(args.RoomID, u.ID) {
			return "你不在这个房间里（或房间不存在）", true
		}
		limit := args.Limit
		if limit <= 0 {
			limit = 15
		}
		if limit > 50 {
			limit = 50
		}
		ms, err := latestMessages(args.RoomID, u.ID, 0, limit)
		if err != nil {
			return "读消息失败：" + err.Error(), true
		}
		out := make([]map[string]any, 0, len(ms))
		for _, m := range ms {
			it := map[string]any{"id": m.ID, "user": m.User, "nick": m.Nick, "kind": m.Kind,
				"body": clipRunes(m.Body, 300), "ts": m.Ts}
			if m.ReplyTo != 0 {
				it["reply_to"] = m.ReplyTo
			}
			out = append(out, it)
		}
		res := map[string]any{"room_id": args.RoomID, "messages": out}
		if u.Role == "agent" {
			res["notes"] = agentNotesOf(u.ID)
		}
		return mcpMarshal(res), false

	case "remember":
		if u.Role != "agent" {
			return "remember 只有 AI 账号能用", true
		}
		text := strings.TrimSpace(args.Text)
		if text == "" {
			return "text 不能为空", true
		}
		if utf8.RuneCountInString(text) > 500 {
			return "一条笔记最多 500 字", true
		}
		notes, err := agentNoteAppend(u.ID, text)
		if err != nil {
			return "记笔记失败：" + err.Error(), true
		}
		return mcpMarshal(map[string]any{"ok": true, "notes": notes}), false

	default:
		return "没有这个工具：" + name, true
	}
}
