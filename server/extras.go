package main

// v0.60 杂项功能：定时活（routines）、AI 记忆本（agent_notes）、消息定位（around）、
// 搜索过滤器（from:/in:/has:）、电脑上下线提示。

import (
	"encoding/json"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

/* ======================= 定时活（routines） =======================
   主人定一条「每天 8:00」或「每 N 分钟」，到点服务端以主人身份往房间发一条普通文本消息
   （origin=routine）。@了 AI 或群开了「自主回复」，AI 就照常接活 —— 不新增任何 agent 协议。
   照 agentes 的 routines 思路：服务端只存 + 到点发；时间按服务器本地时区（CST）。 */

type Routine struct {
	ID        int64  `json:"id"`
	RoomID    int64  `json:"room_id"`
	RoomName  string `json:"room_name"`
	Title     string `json:"title"`
	Prompt    string `json:"prompt"`
	SchedKind string `json:"sched_kind"`
	SchedTime string `json:"sched_time"`
	SchedMin  int    `json:"sched_min"`
	NextAt    int64  `json:"next_at"`
	LastRun   int64  `json:"last_run"`
	Enabled   bool   `json:"enabled"`
}

func parseHHMM(s string) (h, m int, ok bool) {
	if len(s) != 5 || s[2] != ':' {
		return 0, 0, false
	}
	h, e1 := strconv.Atoi(s[:2])
	m, e2 := strconv.Atoi(s[3:])
	if e1 != nil || e2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, 0, false
	}
	return h, m, true
}

// cst 定时活一律按北京时间算（VPS 的 time.Local 是 UTC，不能直接信它——「每天 08:00」得是北京的 08:00）
var cst = time.FixedZone("CST", 8*3600)

// routineNext 下一次该跑的时间（unix 秒）。daily：今天/明天的 HH:MM（严格晚于 after，按北京时间）；every：after + N 分钟。
func routineNext(kind, tm string, min int, after time.Time) int64 {
	if kind == "daily" {
		h, m, _ := parseHHMM(tm)
		loc := after.In(cst)
		t := time.Date(loc.Year(), loc.Month(), loc.Day(), h, m, 0, 0, cst)
		if !t.After(after) {
			t = t.Add(24 * time.Hour)
		}
		return t.Unix()
	}
	if min < 1 {
		min = 1
	}
	return after.Add(time.Duration(min) * time.Minute).Unix()
}

func routineList(uid int64) []Routine {
	rows, err := db.Query(`SELECT r.id, r.room_id, COALESCE(rm.name,''), r.title, r.prompt, r.sched_kind, r.sched_time,
		r.sched_min, r.next_at, r.last_run, r.enabled
		FROM routines r LEFT JOIN rooms rm ON rm.id=r.room_id WHERE r.user_id=? ORDER BY r.id DESC`, uid)
	if err != nil {
		return []Routine{}
	}
	defer rows.Close()
	out := []Routine{}
	for rows.Next() {
		var x Routine
		var en int
		if rows.Scan(&x.ID, &x.RoomID, &x.RoomName, &x.Title, &x.Prompt, &x.SchedKind, &x.SchedTime,
			&x.SchedMin, &x.NextAt, &x.LastRun, &en) == nil {
			x.Enabled = en != 0
			out = append(out, x)
		}
	}
	return out
}

// GET /api/routines → 自己的定时活；POST /api/routines → 新建（id=0）/ 改（id>0）
func handleRoutines(w http.ResponseWriter, r *http.Request, u *User) {
	if r.Method == http.MethodGet {
		writeJSON(w, 200, map[string]any{"routines": routineList(u.ID)})
		return
	}
	var req struct {
		ID        int64  `json:"id"`
		RoomID    int64  `json:"room_id"`
		Title     string `json:"title"`
		Prompt    string `json:"prompt"`
		SchedKind string `json:"sched_kind"`
		SchedTime string `json:"sched_time"`
		SchedMin  int    `json:"sched_min"`
		Enabled   *bool  `json:"enabled"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, 400, "格式错误")
		return
	}
	req.Prompt = strings.TrimSpace(req.Prompt)
	req.Title = strings.TrimSpace(req.Title)
	req.SchedTime = strings.TrimSpace(req.SchedTime)
	if n := utf8.RuneCountInString(req.Prompt); n < 1 || n > 500 {
		writeErr(w, 400, "要做的事 1-500 个字")
		return
	}
	if utf8.RuneCountInString(req.Title) > 30 {
		writeErr(w, 400, "名字最多 30 个字")
		return
	}
	if req.SchedKind != "daily" && req.SchedKind != "every" {
		writeErr(w, 400, "频率只支持 daily（每天）或 every（每隔几分钟）")
		return
	}
	if req.SchedKind == "daily" {
		if _, _, ok := parseHHMM(req.SchedTime); !ok {
			writeErr(w, 400, "时间要写成 HH:MM")
			return
		}
		req.SchedMin = 0
	} else if req.SchedMin < 1 || req.SchedMin > 1440 {
		writeErr(w, 400, "间隔 1-1440 分钟")
		return
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	if req.ID > 0 {
		var oldRoom int64
		var oldEn int
		if err := db.QueryRow(`SELECT room_id, enabled FROM routines WHERE id=? AND user_id=?`, req.ID, u.ID).Scan(&oldRoom, &oldEn); err != nil {
			writeErr(w, 404, "没有这条定时活")
			return
		}
		if req.Enabled == nil {
			enabled = oldEn != 0 // 改名/改时间没传 enabled：沿用原来开着还是停着，别偷偷把它重新开起来
		}
		if req.RoomID <= 0 {
			req.RoomID = oldRoom
		}
		if !isMember(req.RoomID, u.ID) {
			writeErr(w, 403, "你不在那个房间")
			return
		}
		if req.Title == "" {
			rs := []rune(req.Prompt)
			if len(rs) > 12 {
				rs = rs[:12]
			}
			req.Title = string(rs)
		}
		nxt := int64(0)
		if enabled {
			nxt = routineNext(req.SchedKind, req.SchedTime, req.SchedMin, time.Now())
		}
		en := 0
		if enabled {
			en = 1
		}
		if _, err := db.Exec(`UPDATE routines SET room_id=?, title=?, prompt=?, sched_kind=?, sched_time=?, sched_min=?, next_at=?, enabled=? WHERE id=? AND user_id=?`,
			req.RoomID, req.Title, req.Prompt, req.SchedKind, req.SchedTime, req.SchedMin, nxt, en, req.ID, u.ID); err != nil {
			writeErr(w, 500, "保存失败")
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "id": req.ID})
		return
	}
	nxt := int64(0)
	if enabled {
		nxt = routineNext(req.SchedKind, req.SchedTime, req.SchedMin, time.Now())
	}
	if req.RoomID <= 0 || !isMember(req.RoomID, u.ID) {
		writeErr(w, 403, "先选一个你在的房间")
		return
	}
	var cnt int
	_ = db.QueryRow(`SELECT COUNT(*) FROM routines WHERE user_id=?`, u.ID).Scan(&cnt)
	if cnt >= 30 {
		writeErr(w, 400, "一个人最多 30 条定时活")
		return
	}
	if req.Title == "" {
		rs := []rune(req.Prompt)
		if len(rs) > 12 {
			rs = rs[:12]
		}
		req.Title = string(rs)
	}
	en := 0
	if enabled {
		en = 1
	}
	res, err := db.Exec(`INSERT INTO routines(user_id, room_id, title, prompt, sched_kind, sched_time, sched_min, next_at, last_run, enabled, created_at)
		VALUES(?,?,?,?,?,?,?,?,0,?,?)`, u.ID, req.RoomID, req.Title, req.Prompt, req.SchedKind, req.SchedTime, req.SchedMin, nxt, en, now())
	if err != nil {
		writeErr(w, 500, "保存失败")
		return
	}
	id, _ := res.LastInsertId()
	writeJSON(w, 200, map[string]any{"ok": true, "id": id})
}

// POST /api/routines/delete {id}
func handleRoutineDelete(w http.ResponseWriter, r *http.Request, u *User) {
	var req struct {
		ID int64 `json:"id"`
	}
	if err := readJSON(r, &req); err != nil || req.ID <= 0 {
		writeErr(w, 400, "参数不对")
		return
	}
	res, err := db.Exec(`DELETE FROM routines WHERE id=? AND user_id=?`, req.ID, u.ID)
	if err != nil {
		writeErr(w, 500, "删除失败")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, 404, "没有这条定时活")
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func startRoutines() {
	go func() {
		for {
			time.Sleep(10 * time.Second)
			// 一条定时活出错不能把整个循环带走（defer 必须每次单独包一层，写在 for 里不会每轮执行）
			func() {
				defer func() {
					if e := recover(); e != nil {
						log.Printf("routines panic: %v", e)
					}
				}()
				runDueRoutines()
			}()
		}
	}()
}

func runDueRoutines() {
	type due struct {
		ID, RoomID, UserID   int64
		Prompt               string
		SchedKind, SchedTime string
		SchedMin             int
	}
	rows, err := db.Query(`SELECT id, room_id, user_id, prompt, sched_kind, sched_time, sched_min
		FROM routines WHERE enabled=1 AND next_at>0 AND next_at<=? ORDER BY next_at ASC LIMIT 50`, now())
	if err != nil {
		return
	}
	var ds []due
	for rows.Next() {
		var d due
		if rows.Scan(&d.ID, &d.RoomID, &d.UserID, &d.Prompt, &d.SchedKind, &d.SchedTime, &d.SchedMin) == nil {
			ds = append(ds, d)
		}
	}
	rows.Close()
	for _, d := range ds {
		tn := time.Now()
		nxt := routineNext(d.SchedKind, d.SchedTime, d.SchedMin, tn)
		// 条件更新抢这一拍：抢不到（别处已推后）就跳过
		res, err := db.Exec(`UPDATE routines SET next_at=?, last_run=? WHERE id=? AND enabled=1 AND next_at<=?`,
			nxt, tn.Unix(), d.ID, tn.Unix())
		if err != nil {
			continue
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue
		}
		if !isMember(d.RoomID, d.UserID) { // 被踢/房没了：停掉，别往空房间里喊
			_, _ = db.Exec(`UPDATE routines SET enabled=0, next_at=0 WHERE id=?`, d.ID)
			continue
		}
		m, err := insertMessageMeta(d.RoomID, d.UserID, "text", d.Prompt, 0, "", "routine")
		if err != nil {
			log.Printf("routine %d send: %v", d.ID, err)
			continue
		}
		var nick, avatar string
		_ = db.QueryRow(`SELECT nickname, avatar FROM users WHERE id=?`, d.UserID).Scan(&nick, &avatar)
		m.Nick = nick
		m.Avatar = avatar
		unhideRoom(d.RoomID)
		b, _ := json.Marshal(map[string]any{"t": "msg", "m": m})
		hub.broadcastRoom(d.RoomID, b)
	}
}

/* ======================= AI 记忆本（agent_notes） =======================
   每个 AI 一本笔记：AI 自己用 [[REMEMBER]] 记（bridge 解析后调 POST /api/agent/notes），
   主人在「管理 AI」里能看/改/清空。每次 /api/agent/context 拼进 prompt_hint。 */

func agentNotesOf(uid int64) string {
	var s string
	_ = db.QueryRow(`SELECT content FROM agent_notes WHERE user_id=?`, uid).Scan(&s)
	return s
}

func saveAgentNotes(uid int64, content string) error {
	if content == "" {
		_, err := db.Exec(`DELETE FROM agent_notes WHERE user_id=?`, uid)
		return err
	}
	_, err := db.Exec(`INSERT INTO agent_notes(user_id, content, updated_at) VALUES(?,?,?)
		ON CONFLICT(user_id) DO UPDATE SET content=excluded.content, updated_at=excluded.updated_at`, uid, content, now())
	return err
}

// GET/POST /api/agent/notes（agentAuth）：{text, mode: append|replace}
func handleAgentNotes(w http.ResponseWriter, r *http.Request, u *User) {
	if r.Method == http.MethodGet {
		writeJSON(w, 200, map[string]any{"notes": agentNotesOf(u.ID)})
		return
	}
	var req struct {
		Text string `json:"text"`
		Mode string `json:"mode"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, 400, "格式错误")
		return
	}
	text := strings.TrimSpace(req.Text)
	if text == "" {
		writeErr(w, 400, "记什么？")
		return
	}
	old := agentNotesOf(u.ID)
	var next string
	if req.Mode == "replace" {
		if utf8.RuneCountInString(text) > 4000 {
			writeErr(w, 400, "笔记最多 4000 字")
			return
		}
		next = text
	} else {
		if utf8.RuneCountInString(text) > 500 {
			writeErr(w, 400, "一条笔记最多 500 字")
			return
		}
		line := "- " + text
		if old == "" {
			next = line
		} else {
			next = old + "\n" + line
		}
		for utf8.RuneCountInString(next) > 4000 { // 满了丢最老的
			i := strings.IndexByte(next, '\n')
			if i < 0 {
				rs := []rune(next)
				next = string(rs[len(rs)-4000:])
				break
			}
			next = next[i+1:]
		}
	}
	if err := saveAgentNotes(u.ID, next); err != nil {
		writeErr(w, 500, "保存失败")
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "notes": next})
}

// POST /api/agents/notes {user_id, notes}：主人改/清空某个 AI 的笔记
func handleSetAgentNotes(w http.ResponseWriter, r *http.Request, u *User) {
	var req struct {
		UserID int64  `json:"user_id"`
		Notes  string `json:"notes"`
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
	notes := strings.TrimSpace(req.Notes)
	if utf8.RuneCountInString(notes) > 4000 {
		writeErr(w, 400, "笔记最多 4000 字")
		return
	}
	if err := saveAgentNotes(req.UserID, notes); err != nil {
		writeErr(w, 500, "保存失败")
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "notes": notes})
}

/* ======================= 消息定位（around） ======================= */

// messagesAround 返回「中间那条 + 前面 n-1 条 + 后面 n 条」（按时间正序）。权限同 handleMessages。
func messagesAround(roomID, userID, around int64, n int) ([]Message, error) {
	if n <= 0 || n > 100 {
		n = 25
	}
	jm := joinMsg(roomID, userID)
	if around <= jm {
		return nil, errNotFound
	}
	var rt int64
	if err := db.QueryRow(`SELECT room_id FROM messages WHERE id=?`, around).Scan(&rt); err != nil || rt != roomID {
		return nil, errNotFound
	}
	before, err := latestMessages(roomID, userID, around+1, n) // 含 around 本身
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(msgSelect+`WHERE m.room_id=? AND m.id>? AND m.thread_root=0 ORDER BY m.id ASC LIMIT ?`, jm, roomID, around, n)
	if err != nil {
		return nil, err
	}
	aft, err := scanMessages(rows)
	if err != nil {
		return nil, err
	}
	return append(before, aft...), nil
}

// threadMessages 某个话题根下面的回复（时间正序；after=上一页最后一条 id，0=从头）
func threadMessages(roomID, userID, rootID, after int64, limit int) ([]Message, error) {
	if limit <= 0 || limit > 200 {
		limit = 200
	}
	jm := joinMsg(roomID, userID)
	rows, err := db.Query(msgSelect+`WHERE m.room_id=? AND m.thread_root=? AND m.id>? ORDER BY m.id ASC LIMIT ?`,
		jm, roomID, rootID, maxInt64(after, jm), limit)
	if err != nil {
		return nil, err
	}
	return scanMessages(rows)
}

// setThreadRoot 把刚插入的回复挂到话题根下面
func setThreadRoot(msgID, rootID int64) error {
	_, err := db.Exec(`UPDATE messages SET thread_root=? WHERE id=?`, rootID, msgID)
	return err
}

/* ======================= 搜索过滤器（from:/in:/has:） ======================= */

type searchFilter struct {
	Kw, From, In, Has string
}

// parseSearchQuery 把 `from:小墨 in:群名 has:image 日程` 拆成过滤条件 + 关键词。
func parseSearchQuery(raw string) searchFilter {
	f := searchFilter{}
	var kw []string
	for _, tok := range strings.Fields(raw) {
		low := strings.ToLower(tok)
		switch {
		case strings.HasPrefix(low, "from:") && len(tok) > 5:
			f.From = tok[5:]
		case strings.HasPrefix(low, "in:") && len(tok) > 3:
			f.In = tok[3:]
		case strings.HasPrefix(low, "has:") && len(tok) > 4:
			f.Has = strings.ToLower(tok[4:])
		default:
			kw = append(kw, tok)
		}
	}
	f.Kw = strings.Join(kw, " ")
	return f
}

func searchMessagesFiltered(userID int64, f searchFilter, roomID int64, limit int) ([]SearchHit, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	kindCond := "m.kind='text'"
	switch f.Has {
	case "image":
		kindCond = "m.kind='image'"
	case "file":
		kindCond = "m.kind='file'"
	case "voice", "audio":
		kindCond = "m.kind='voice'"
	}
	where := []string{"m.revoked=0", "m.id > mem.join_msg", "m.thread_root=0", kindCond} // 话题里的回复暂不参与搜索
	args := []any{userID}
	if f.Kw != "" {
		where = append(where, "m.body LIKE ? ESCAPE '\\'")
		args = append(args, "%"+likeEscape(f.Kw)+"%")
	}
	if f.From != "" {
		where = append(where, "(u.nickname LIKE ? ESCAPE '\\' OR u.username = ?)")
		args = append(args, "%"+likeEscape(f.From)+"%", f.From)
	}
	if f.In != "" {
		where = append(where, "r.name LIKE ? ESCAPE '\\'")
		args = append(args, "%"+likeEscape(f.In)+"%")
	}
	if roomID > 0 {
		where = append(where, "m.room_id=?")
		args = append(args, roomID)
	}
	args = append(args, limit)
	q := `SELECT m.id,m.room_id,COALESCE(r.name,''),r.kind,m.user_id,COALESCE(u.nickname,''),
		m.body,m.created_at,m.kind
		FROM messages m
		JOIN rooms r ON r.id=m.room_id
		JOIN members mem ON mem.room_id=m.room_id AND mem.user_id=?
		JOIN users u ON u.id=m.user_id
		WHERE ` + strings.Join(where, " AND ") + ` ORDER BY m.id DESC LIMIT ?`
	rows, err := db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SearchHit{}
	for rows.Next() {
		var h SearchHit
		if err := rows.Scan(&h.ID, &h.Room, &h.RoomName, &h.RoomKind, &h.User, &h.Nick, &h.Body, &h.Ts, &h.Kind); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

/* ======================= 电脑上下线提示 =======================
   只在「真的断了/真的回来了」才说：上线要求距上次在线 > 2 分钟（服务重启/网络抖动不吵）；
   离线延迟 15 秒再确认（3 秒自动重连的抖动不吵）。 */

func machineNotice(uid, mid int64, online bool, prevSeen int64) {
	if online {
		var name string
		_ = db.QueryRow(`SELECT name FROM machines WHERE id=? AND user_id=?`, mid, uid).Scan(&name)
		if prevSeen > 0 && now()-prevSeen > 120 {
			if b, e := json.Marshal(map[string]any{"t": "machine_notice", "id": mid, "name": name, "online": true}); e == nil {
				hub.pushTo([]int64{uid}, b)
			}
		}
		return
	}
	go func() {
		time.Sleep(15 * time.Second)
		machineHub.mu.Lock()
		_, stillOnline := machineHub.conns[mid]
		machineHub.mu.Unlock()
		if stillOnline {
			return
		}
		var name string
		if err := db.QueryRow(`SELECT name FROM machines WHERE id=? AND user_id=?`, mid, uid).Scan(&name); err != nil {
			return // 被删了：不说
		}
		if b, e := json.Marshal(map[string]any{"t": "machine_notice", "id": mid, "name": name, "online": false}); e == nil {
			hub.pushTo([]int64{uid}, b)
		}
	}()
}
