package main

// machine.go —— 电脑（本机执行端，照 agentes-chat ADR 0025 §5「connected computers & runner」的简化版）。
//
// 思路：
//   1. 用户在墨聊里点「添加电脑」→ 服务端发一个一次性配对码 XXXX-XXXX（10 分钟有效，只存 sha256）。
//   2. 本机跑：python agent_bridge.py --pair XXXX-XXXX --dir D:\some\dir --server https://…
//      → POST /api/machines/pair 换一台机器 token（agm_…，只存 sha256）+ 记下工作目录（白名单根）。
//   3. runner 用这台机器的 token 主动连：GET /api/machines/connect（WebSocket，首帧 hello 带 token）
//      → 服务端就能往这台电脑下发 op：exec / read_file / write_file / list_files（都在那个目录里，runner 端强制）。
//   4. 路径白名单在 **runner 端** 执行（服务端只是转发）：.. / 越界绝对路径 / 跑出去的符号链接一律拒。
//
// 和 agentes 的差别：没有每 agent 一个 OS 用户、没有 systemd slice、没有浏览器隔离、没有文件 push/pull 的一次性 URL；
// 先把「配对码 → 机器 token → 反向 WS → 目录白名单」这条主干做对。

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"
)

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func newMachineToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return "agm_" + base64.RawURLEncoding.EncodeToString(b)
}

// newPairingCode 8 位配对码（XXXX-XXXX），字母表去掉了 I/O/0/1 这种容易看错的
func newPairingCode() string {
	const al = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	out := make([]byte, 0, 9)
	for i := 0; i < 8; i++ {
		if i == 4 {
			out = append(out, '-')
		}
		out = append(out, al[int(b[i])%len(al)])
	}
	return string(out)
}

// normalizeMachineCode 大小写/横杠/空格都容忍：abcd1234 / AB-CD-1234 都认
func normalizeMachineCode(s string) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, "-", "")
	s = strings.ReplaceAll(s, " ", "")
	return s
}

const machinePairingTTL = 600 // 配对码 10 分钟（照 agentes）

// ---- 内存里的连接表 ----

type machineConn struct {
	id   int64
	uid  int64
	conn *websocket.Conn
	wmu  sync.Mutex // gorilla 只允许一个 writer
}

func (c *machineConn) writeJSON(v any) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_ = c.conn.SetWriteDeadline(time.Now().Add(writeWait))
	return c.conn.WriteJSON(v)
}

func (c *machineConn) ping() error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_ = c.conn.SetWriteDeadline(time.Now().Add(writeWait))
	return c.conn.WriteMessage(websocket.PingMessage, nil)
}

// machinePending 一个在等回包的 op：记着「该哪台机器回」——别的机器就算猜到 id 也冒充不了
type machinePending struct {
	mid int64
	ch  chan map[string]any
}

type machineHubT struct {
	mu      sync.Mutex
	conns   map[int64]*machineConn
	pending map[string]*machinePending
	seq     int64
}

var machineHub = &machineHubT{
	conns:   map[int64]*machineConn{},
	pending: map[string]*machinePending{},
}

func (h *machineHubT) isOnline(id int64) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, ok := h.conns[id]
	return ok
}

var errMachineOffline = errors.New("电脑不在线")

// callMachine 给某台电脑发一个 op 并等它的 op_result（超时/掉线就报错）
func callMachine(mid int64, payload map[string]any, timeout time.Duration) (map[string]any, error) {
	h := machineHub
	h.mu.Lock()
	mc := h.conns[mid]
	if mc == nil {
		h.mu.Unlock()
		return nil, errMachineOffline
	}
	h.seq++
	rb := make([]byte, 6)
	_, _ = rand.Read(rb)
	opID := "op" + itoa(h.seq) + "-" + hex.EncodeToString(rb)
	ch := make(chan map[string]any, 1)
	h.pending[opID] = &machinePending{mid: mid, ch: ch}
	h.mu.Unlock()
	payload["t"] = "op"
	payload["id"] = opID
	if err := mc.writeJSON(payload); err != nil {
		h.mu.Lock()
		delete(h.pending, opID)
		h.mu.Unlock()
		return nil, errMachineOffline
	}
	select {
	case res := <-ch:
		return res, nil
	case <-time.After(timeout):
		h.mu.Lock()
		delete(h.pending, opID)
		h.mu.Unlock()
		return nil, errors.New("电脑没有在时限内回话")
	}
}

func notifyMachineOwner(uid, mid int64, online bool) {
	notifyMachineOwnerSeen(uid, mid, online, 0)
}

// notifyMachineOwnerSeen 同 notifyMachineOwner，prevSeen 是这次连上之前库里的 last_seen
// （上线提示靠它判断「是不是真的断了很久才回来」——所以必须在 UPDATE last_seen 之前读）
func notifyMachineOwnerSeen(uid, mid int64, online bool, prevSeen int64) {
	if b, e := json.Marshal(map[string]any{"t": "machine", "id": mid, "online": online}); e == nil {
		hub.pushTo([]int64{uid}, b)
	}
	machineNotice(uid, mid, online, prevSeen) // 真断/真回来才给主人弹一句提示（有去抖，见 extras.go）
}

// ---- HTTP：配对管理（登录用户） ----

// POST /api/machines/pairing {name} —— 生成一次性配对码
func handleMachinePairing(w http.ResponseWriter, r *http.Request, u *User) {
	var req struct {
		Name string `json:"name"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, 400, "参数错误")
		return
	}
	name := strings.TrimSpace(req.Name)
	if n := utf8.RuneCountInString(name); n < 1 || n > 30 {
		writeErr(w, 400, "电脑名字 1-30 个字")
		return
	}
	var cnt int
	_ = db.QueryRow(`SELECT COUNT(*) FROM machines WHERE user_id=?`, u.ID).Scan(&cnt)
	if cnt >= 20 {
		writeErr(w, 400, "最多 20 台电脑")
		return
	}
	// 一个用户同时只留一个还没用的码
	_, _ = db.Exec(`DELETE FROM machine_pairings WHERE user_id=?`, u.ID)
	code := newPairingCode()
	exp := now() + machinePairingTTL
	if _, err := db.Exec(`INSERT INTO machine_pairings(code_hash,user_id,name,created_at,expires_at) VALUES(?,?,?,?,?)`,
		sha256Hex(normalizeMachineCode(code)), u.ID, name, now(), exp); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"code": code, "expires_at": exp})
}

// POST /api/machines/pair {code, dir, host} —— runner 拿配对码换机器 token（不要登录）
func handleMachinePair(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code string `json:"code"`
		Dir  string `json:"dir"`
		Host string `json:"host"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, 400, "参数错误")
		return
	}
	code := normalizeMachineCode(req.Code)
	if len(code) != 8 {
		writeErr(w, 404, "配对码不对或已经用过了")
		return
	}
	h := sha256Hex(code)
	var uid int64
	var name string
	var exp int64
	err := db.QueryRow(`SELECT user_id,name,expires_at FROM machine_pairings WHERE code_hash=?`, h).Scan(&uid, &name, &exp)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, 404, "配对码不对或已经用过了")
		return
	}
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if exp < now() {
		_, _ = db.Exec(`DELETE FROM machine_pairings WHERE code_hash=?`, h)
		writeErr(w, 404, "配对码过期了，回墨聊重新生成")
		return
	}
	// 一次性：删得掉才算抢到（两个人同时用同一个码只有一个成功）
	res, err := db.Exec(`DELETE FROM machine_pairings WHERE code_hash=? AND expires_at>?`, h, now())
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, 404, "配对码不对或已经用过了")
		return
	}
	dir := strings.TrimSpace(req.Dir)
	if utf8.RuneCountInString(dir) > 300 {
		dir = string([]rune(dir)[:300])
	}
	host := strings.TrimSpace(req.Host)
	if utf8.RuneCountInString(host) > 64 {
		host = string([]rune(host)[:64])
	}
	tok := newMachineToken()
	ins, err := db.Exec(`INSERT INTO machines(user_id,name,dir,host,token_hash,created_at) VALUES(?,?,?,?,?,?)`,
		uid, name, dir, host, sha256Hex(tok), now())
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	mid, _ := ins.LastInsertId()
	writeJSON(w, 200, map[string]any{"machine_id": mid, "name": name, "token": tok})
}

// GET /api/machines —— 我的电脑（带在线状态）
func handleMachines(w http.ResponseWriter, r *http.Request, u *User) {
	rows, err := db.Query(`SELECT id,name,dir,host,created_at,last_seen FROM machines WHERE user_id=? ORDER BY id`, u.ID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, created, seen int64
		var name, dir, host string
		if rows.Scan(&id, &name, &dir, &host, &created, &seen) != nil {
			continue
		}
		out = append(out, map[string]any{
			"id": id, "name": name, "dir": dir, "host": host,
			"online": machineHub.isOnline(id), "last_seen": seen, "created_at": created,
		})
	}
	writeJSON(w, 200, map[string]any{"machines": out})
}

// POST /api/machines/delete {id} —— 删掉一台电脑（token 立刻失效、连接立刻断）
func handleMachineDelete(w http.ResponseWriter, r *http.Request, u *User) {
	var req struct {
		ID int64 `json:"id"`
	}
	if err := readJSON(r, &req); err != nil || req.ID <= 0 {
		writeErr(w, 400, "参数错误")
		return
	}
	res, err := db.Exec(`DELETE FROM machines WHERE id=? AND user_id=?`, req.ID, u.ID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, 404, "没有这台电脑")
		return
	}
	machineHub.mu.Lock()
	if mc := machineHub.conns[req.ID]; mc != nil {
		delete(machineHub.conns, req.ID)
		_ = mc.conn.WriteControl(websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.CloseNormalClosure, "电脑已被删除"), time.Now().Add(time.Second))
		_ = mc.conn.Close() // 光发 Close 帧不够：不配合的客户端会继续把连接留着
	}
	for opID, p := range machineHub.pending { // 这台机器在途的 op 不会再有回包了，直接丢掉（调用方会等到超时，但不会拿到假结果）
		if p.mid == req.ID {
			delete(machineHub.pending, opID)
		}
	}
	machineHub.mu.Unlock()
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---- WebSocket：runner 主动连进来 ----

func handleMachineConnect(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	// 首帧必须是 hello（10 秒内）：照 agentes「第一次 hello 带 token，10 秒没收到就关」
	conn.SetReadLimit(1 << 20)
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	var hello struct {
		T     string `json:"t"`
		Token string `json:"token"`
	}
	if err := conn.ReadJSON(&hello); err != nil || hello.T != "hello" || hello.Token == "" {
		_ = conn.Close()
		return
	}
	var mid, uid int64
	var name string
	err = db.QueryRow(`SELECT id,user_id,name FROM machines WHERE token_hash=?`, sha256Hex(strings.TrimSpace(hello.Token))).Scan(&mid, &uid, &name)
	if err != nil {
		_ = conn.WriteJSON(map[string]any{"t": "error", "msg": "机器 token 不对，回墨聊重新添加这台电脑"})
		_ = conn.Close()
		return
	}
	mc := &machineConn{id: mid, uid: uid, conn: conn}
	machineHub.mu.Lock()
	old := machineHub.conns[mid]
	machineHub.conns[mid] = mc
	machineHub.mu.Unlock()
	if old != nil { // 同一台电脑重连：顶掉旧的
		_ = old.conn.WriteControl(websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.CloseNormalClosure, "同一台电脑有新连接"), time.Now().Add(time.Second))
		_ = old.conn.Close()
	}
	var prevSeen int64
	_ = db.QueryRow(`SELECT last_seen FROM machines WHERE id=?`, mid).Scan(&prevSeen)
	_, _ = db.Exec(`UPDATE machines SET last_seen=? WHERE id=?`, now(), mid)
	_ = conn.SetReadDeadline(time.Now().Add(pongWait))
	conn.SetPongHandler(func(string) error {
		_ = conn.SetReadDeadline(time.Now().Add(pongWait))
		return nil
	})
	_ = mc.writeJSON(map[string]any{"t": "welcome", "id": mid, "name": name, "now": now()})
	notifyMachineOwnerSeen(uid, mid, true, prevSeen)
	log.Printf("电脑连上：machine=%d(%s) user=%d", mid, name, uid)

	stop := make(chan struct{})
	go func() { // 服务端主动 ping（25 秒一次），像 agentes 那样
		tk := time.NewTicker(25 * time.Second)
		defer tk.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tk.C:
				if err := mc.ping(); err != nil {
					return
				}
			}
		}
	}()

	for {
		var msg map[string]any
		if err := conn.ReadJSON(&msg); err != nil {
			break
		}
		_ = conn.SetReadDeadline(time.Now().Add(pongWait))
		switch fmt.Sprint(msg["t"]) {
		case "op_result":
			id, _ := msg["id"].(string)
			machineHub.mu.Lock()
			p := machineHub.pending[id]
			var ch chan map[string]any
			if p != nil && p.mid == mid { // 只认「受理这个 op 的那台机器」的回包
				ch = p.ch
				delete(machineHub.pending, id)
			}
			machineHub.mu.Unlock()
			if ch != nil {
				select {
				case ch <- msg:
				default:
				}
			}
		case "ping":
			_ = mc.writeJSON(map[string]any{"t": "pong"})
		}
	}
	close(stop)
	machineHub.mu.Lock()
	if machineHub.conns[mid] == mc {
		delete(machineHub.conns, mid)
		notifyMachineOwner(uid, mid, false)
		log.Printf("电脑断开：machine=%d(%s) user=%d", mid, name, uid)
	}
	machineHub.mu.Unlock()
	_, _ = db.Exec(`UPDATE machines SET last_seen=? WHERE id=?`, now(), mid)
	_ = conn.Close()
}

// ---- agent 侧：让 AI 的 CLI 能调到主人电脑上的执行端 ----

// pickMachineForAgent 这台电脑的归属者的电脑里挑一台在线的（机器 id 指定了就用指定的）
func pickMachineForAgent(agent *User, wantID int64) (int64, error) {
	if agent == nil || agent.AgentOwner <= 0 {
		return 0, errors.New("这个 AI 没有归属者")
	}
	if wantID > 0 {
		var n int
		_ = db.QueryRow(`SELECT COUNT(*) FROM machines WHERE id=? AND user_id=?`, wantID, agent.AgentOwner).Scan(&n)
		if n == 0 {
			return 0, errors.New("没有这台电脑（或不是你的）")
		}
		if !machineHub.isOnline(wantID) {
			return 0, errMachineOffline
		}
		return wantID, nil
	}
	rows, err := db.Query(`SELECT id FROM machines WHERE user_id=? ORDER BY id`, agent.AgentOwner)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	ids := []int64{}
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	for _, id := range ids {
		if machineHub.isOnline(id) {
			return id, nil
		}
	}
	return 0, errMachineOffline
}

// GET /api/agent/machines —— 主人有哪些电脑、哪些在线
func handleAgentMachines(w http.ResponseWriter, r *http.Request, u *User) {
	rows, err := db.Query(`SELECT id,name,dir,host FROM machines WHERE user_id=? ORDER BY id`, u.AgentOwner)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id int64
		var name, dir, host string
		if rows.Scan(&id, &name, &dir, &host) == nil {
			out = append(out, map[string]any{"id": id, "name": name, "dir": dir, "host": host, "online": machineHub.isOnline(id)})
		}
	}
	writeJSON(w, 200, map[string]any{"machines": out})
}

func agentMachineCall(w http.ResponseWriter, agent *User, wantID int64, payload map[string]any, timeout time.Duration) {
	mid, err := pickMachineForAgent(agent, wantID)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	res, err := callMachine(mid, payload, timeout)
	if err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	if ok, _ := res["ok"].(bool); !ok {
		msg := fmt.Sprint(res["error"])
		if msg == "" || msg == "<nil>" {
			msg = "电脑那边说不行"
		}
		writeJSON(w, 200, map[string]any{"ok": false, "error": msg})
		return
	}
	out := map[string]any{"ok": true}
	for k, v := range res {
		if k == "t" || k == "id" || k == "ok" {
			continue
		}
		out[k] = v
	}
	out["machine_id"] = mid
	writeJSON(w, 200, out)
}

// POST /api/agent/exec {cmd, timeout?, cwd?, machine_id?} —— 在主人电脑的那个目录里跑一条 shell 命令
func handleAgentExec(w http.ResponseWriter, r *http.Request, u *User) {
	var req struct {
		Cmd       string `json:"cmd"`
		Timeout   int    `json:"timeout"`
		Cwd       string `json:"cwd"`
		MachineID int64  `json:"machine_id"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, 400, "参数错误")
		return
	}
	cmd := strings.TrimSpace(req.Cmd)
	if cmd == "" || utf8.RuneCountInString(cmd) > 4000 {
		writeErr(w, 400, "cmd 不能为空、也不能超过 4000 字")
		return
	}
	to := req.Timeout
	if to <= 0 {
		to = 30
	}
	if to > 120 {
		to = 120
	}
	agentMachineCall(w, u, req.MachineID, map[string]any{
		"op": "exec", "cmd": cmd, "timeout": to, "cwd": strings.TrimSpace(req.Cwd),
	}, time.Duration(to+10)*time.Second)
}

// POST /api/agent/fs/read {path, machine_id?}
func handleAgentFSRead(w http.ResponseWriter, r *http.Request, u *User) {
	var req struct {
		Path      string `json:"path"`
		MachineID int64  `json:"machine_id"`
	}
	if err := readJSON(r, &req); err != nil || strings.TrimSpace(req.Path) == "" {
		writeErr(w, 400, "参数错误")
		return
	}
	agentMachineCall(w, u, req.MachineID, map[string]any{"op": "read_file", "path": strings.TrimSpace(req.Path)}, 15*time.Second)
}

// POST /api/agent/fs/write {path, content, machine_id?}
func handleAgentFSWrite(w http.ResponseWriter, r *http.Request, u *User) {
	var req struct {
		Path      string `json:"path"`
		Content   string `json:"content"`
		MachineID int64  `json:"machine_id"`
	}
	if err := readJSON(r, &req); err != nil || strings.TrimSpace(req.Path) == "" {
		writeErr(w, 400, "参数错误")
		return
	}
	if len(req.Content) > 1<<20 {
		writeErr(w, 400, "content 太大（上限 1MB）")
		return
	}
	agentMachineCall(w, u, req.MachineID, map[string]any{"op": "write_file", "path": strings.TrimSpace(req.Path), "content": req.Content}, 15*time.Second)
}

// POST /api/agent/fs/list {path?, machine_id?}
func handleAgentFSList(w http.ResponseWriter, r *http.Request, u *User) {
	var req struct {
		Path      string `json:"path"`
		MachineID int64  `json:"machine_id"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, 400, "参数错误")
		return
	}
	agentMachineCall(w, u, req.MachineID, map[string]any{"op": "list_files", "path": strings.TrimSpace(req.Path)}, 15*time.Second)
}
