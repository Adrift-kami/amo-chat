package main

// v0.62 接入引导：给某个 AI 生成一次性接入码 → 本机 bridge --connect 换 agent token 并写 ~/.amo-bridge.json
// → bridge 每 25 秒上报「在线/正在回答、用的哪个 CLI、工作目录」，管理 AI 面板里看得见。

import (
	_ "embed"
	"net/http"
	"strings"
	"time"
)

// v0.65 标准接入：服务端自己托管 bridge 脚本（内容是 examples/agent_bridge.py 的副本，
// 发版前必须一模一样 —— tests/bridge_sync_test.py 会比对 md5）。
// 这样「接入到我的电脑」那条命令只需要 iwr 我这个地址，不用再去 GitHub raw 下。
//
//go:embed bridge/agent_bridge.py
var bridgePySrc []byte

func handleBridgePy(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/x-python; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(bridgePySrc)
}

// POST /api/agents/connect-code {user_id}（登录，owner）：生成一次性接入码（10 分钟，只存 sha256）
func handleAgentConnectCode(w http.ResponseWriter, r *http.Request, u *User) {
	var req struct {
		UserID int64 `json:"user_id"`
	}
	if err := readJSON(r, &req); err != nil || req.UserID <= 0 {
		writeErr(w, 400, "参数错误")
		return
	}
	var owner int64
	var role string
	if err := db.QueryRow(`SELECT COALESCE(agent_owner,0), role FROM users WHERE id=? AND deleted=0`, req.UserID).Scan(&owner, &role); err != nil || role != "agent" || owner != u.ID {
		writeErr(w, 404, "没有这个 AI")
		return
	}
	code := newPairingCode()
	t := now()
	// 同一个 AI 只留最新一枚码：唯一约束 + upsert（一行搞定，连点两次也不会留下两枚有效的）
	_, _ = db.Exec(`DELETE FROM agent_pairings WHERE expires_at<=?`, t)
	if _, err := db.Exec(`INSERT INTO agent_pairings(code_hash, user_id, agent_id, created_at, expires_at) VALUES(?,?,?,?,?)
		ON CONFLICT(agent_id) DO UPDATE SET code_hash=excluded.code_hash, user_id=excluded.user_id,
			created_at=excluded.created_at, expires_at=excluded.expires_at`,
		sha256Hex(normalizeMachineCode(code)), u.ID, req.UserID, t, t+600); err != nil {
		writeErr(w, 500, "生成失败")
		return
	}
	writeJSON(w, 200, map[string]any{"code": code, "expires_at": t + 600})
}

// POST /api/bridge/connect {code, cli, workdir, host}（无登录，一次性）→ 换一个新 agent token
//
// 每换一次就把这个 AI 的 token 重新生成（旧的立刻失效）——所以「把 AI 接到另一台电脑」是安全的：
// 新电脑连上后，旧电脑那份 bridge 就自动掉线了。
func handleBridgeConnect(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code    string `json:"code"`
		CLI     string `json:"cli"`
		Workdir string `json:"workdir"`
		Host    string `json:"host"`
	}
	// 匿名接口 + 每次会开事务：按 IP 掐一下，别让人拿着脚本硬猜码（8 位码本身有 1e12 种）
	if !userMsgLimiter.allow("bridgeconn:"+ipKey(clientIP(r)), 10, time.Minute) {
		writeErr(w, 429, "试得太频繁了，过一会儿再试")
		return
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, 400, "格式错误")
		return
	}
	code := normalizeMachineCode(req.Code)
	if len(code) != 8 {
		writeErr(w, 400, "接入码不对（要 8 位）")
		return
	}
	h := sha256Hex(code)
	tx, err := db.Begin()
	if err != nil {
		writeErr(w, 500, "服务器忙")
		return
	}
	var uid, aid int64
	err = tx.QueryRow(`SELECT user_id, agent_id FROM agent_pairings WHERE code_hash=? AND expires_at>?`, h, now()).Scan(&uid, &aid)
	if err != nil {
		_ = tx.Rollback()
		writeErr(w, 400, "接入码不存在 / 已经用过 / 过期了（回墨聊重新生成一个）")
		return
	}
	if _, err := tx.Exec(`DELETE FROM agent_pairings WHERE code_hash=?`, h); err != nil {
		_ = tx.Rollback()
		writeErr(w, 500, "兑换失败")
		return
	}
	if err := tx.Commit(); err != nil {
		writeErr(w, 500, "兑换失败")
		return
	}
	tok, err := regenerateAgentToken(uid, aid)
	if err != nil {
		writeErr(w, 404, "这个 AI 已经不在了")
		return
	}
	var nick string
	_ = db.QueryRow(`SELECT nickname FROM users WHERE id=?`, aid).Scan(&nick)
	cli := clipRunes(strings.TrimSpace(req.CLI), 40)
	_, _ = db.Exec(`INSERT INTO agent_bridges(agent_id, status, cli, workdir, host, updated_at) VALUES(?,?,?,?,?,?)
		ON CONFLICT(agent_id) DO UPDATE SET status='idle', cli=excluded.cli, workdir=excluded.workdir, host=excluded.host, updated_at=excluded.updated_at`,
		aid, "idle", cli, clipRunes(strings.TrimSpace(req.Workdir), 200), clipRunes(strings.TrimSpace(req.Host), 60), now())
	writeJSON(w, 200, map[string]any{"agent_id": aid, "token": tok, "nickname": nick, "owner_id": uid})
}

// POST /api/bridge/heartbeat（agentAuth）{status:"idle"|"busy", cli, workdir, host}
func handleBridgeHeartbeat(w http.ResponseWriter, r *http.Request, u *User) {
	if r.Method != http.MethodPost {
		writeErr(w, 405, "只收 POST")
		return
	}
	var req struct {
		Status  string `json:"status"`
		CLI     string `json:"cli"`
		Workdir string `json:"workdir"`
		Host    string `json:"host"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, 400, "格式错误")
		return
	}
	st := "idle"
	if req.Status == "busy" {
		st = "busy"
	}
	_, err := db.Exec(`INSERT INTO agent_bridges(agent_id, status, cli, workdir, host, updated_at) VALUES(?,?,?,?,?,?)
		ON CONFLICT(agent_id) DO UPDATE SET status=excluded.status,
			cli=CASE WHEN excluded.cli<>'' THEN excluded.cli ELSE agent_bridges.cli END,
			workdir=CASE WHEN excluded.workdir<>'' THEN excluded.workdir ELSE agent_bridges.workdir END,
			host=CASE WHEN excluded.host<>'' THEN excluded.host ELSE agent_bridges.host END,
			updated_at=excluded.updated_at`,
		u.ID, st, clipRunes(strings.TrimSpace(req.CLI), 40), clipRunes(strings.TrimSpace(req.Workdir), 200), clipRunes(strings.TrimSpace(req.Host), 60), now())
	if err != nil {
		writeErr(w, 500, "保存失败")
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// agentBridgeOf 给管理面板用：这个 AI 现在接没接上、在忙什么。nil = 从来没接入过
func agentBridgeOf(agentID int64) map[string]any {
	var status, cli, workdir, host string
	var upd int64
	if err := db.QueryRow(`SELECT status, cli, workdir, host, updated_at FROM agent_bridges WHERE agent_id=?`, agentID).Scan(&status, &cli, &workdir, &host, &upd); err != nil {
		return nil
	}
	return map[string]any{"status": status, "cli": cli, "workdir": workdir, "host": host,
		"updated_at": upd, "online": now()-upd <= 70}
}

// agentNoteAppend 给 AI 的记忆本追加一条（满了从最老丢）。handleAgentNotes 和 MCP remember 共用。
func agentNoteAppend(uid int64, text string) (string, error) {
	old := agentNotesOf(uid)
	line := "- " + text
	next := line
	if old != "" {
		next = old + "\n" + line
	}
	for len([]rune(next)) > 4000 {
		i := strings.IndexByte(next, '\n')
		if i < 0 {
			r := []rune(next)
			next = string(r[len(r)-4000:])
			break
		}
		next = next[i+1:]
	}
	if err := saveAgentNotes(uid, next); err != nil {
		return "", err
	}
	return next, nil
}
