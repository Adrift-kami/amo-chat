package main

import (
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"
)

var upgrader = websocket.Upgrader{
	ReadBufferSize:  4096,
	WriteBufferSize: 4096,
	// 只放行同源页面建连：防止恶意网站借用浏览器里的 cookie 做跨站 WS 劫持（CSWSH）。
	// 不带 Origin 的客户端（我们的机器人、脚本、App）照常放行。
	CheckOrigin: func(r *http.Request) bool {
		origin := r.Header.Get("Origin")
		if origin == "" {
			return true
		}
		u, err := url.Parse(origin)
		if err != nil {
			return false
		}
		if !strings.EqualFold(u.Host, r.Host) {
			return false
		}
		// 连协议也要对上：https 页面不该被 http://同域 的 Origin 冒充
		want := "http"
		if isHTTPS(r) {
			want = "https"
		}
		return strings.EqualFold(u.Scheme, want)
	},
}

const (
	writeWait  = 10 * time.Second
	pongWait   = 70 * time.Second
	pingPeriod = 50 * time.Second
	maxMsgSize = 128 << 10
	maxBodyLen = 4000
)

type wsIn struct {
	T        string `json:"t"`
	Room     int64  `json:"room"`
	Kind     string `json:"kind"`
	Body     string `json:"body"`
	Temp     string `json:"temp"`
	ID       int64  `json:"id"`
	ReplyTo  int64  `json:"reply_to"`
	FileName string `json:"file_name"`
	FileSize int64  `json:"file_size"`
	Duration int    `json:"duration"` // 语音时长（毫秒，只对 kind=voice 有意义）
	Wave     string `json:"wave"`     // 语音波形：JSON 数组字符串，48 个 0-100 的整数
	Thread   int64  `json:"thread"`   // 发到哪个话题下面（根消息 id；0=主聊天流）
}

// 语音消息的附件只能是这些音频后缀（前端上传的就是 webm/ogg/m4a，其余是兜底）
var voiceExtAllow = map[string]bool{".webm": true, ".ogg": true, ".m4a": true, ".mp3": true, ".wav": true, ".opus": true}

func voiceBodyOK(body string) bool {
	i := strings.LastIndexByte(body, '.')
	if i < 0 {
		return false
	}
	if !voiceExtAllow[strings.ToLower(body[i:])] || strings.ContainsAny(body, "\\?#") || strings.Contains(body, "..") || strings.Contains(body, "//") {
		return false
	}
	return strings.HasPrefix(body, "/uploads/")
}

// parseVoiceWave 解析并校验波形：1–64 个 0–100 的数（小数四舍五入），别的都算不合法
func parseVoiceWave(raw string) ([]int, bool) {
	var f []float64
	if err := json.Unmarshal([]byte(raw), &f); err != nil || len(f) == 0 || len(f) > 64 {
		return nil, false
	}
	out := make([]int, 0, len(f))
	for _, v := range f {
		if v != v || v < 0 || v > 100 {
			return nil, false
		}
		out = append(out, int(v+0.5))
	}
	return out, true
}

type Client struct {
	hub  *Hub
	u    *User
	tok  string
	conn *websocket.Conn
	send chan []byte
	pace *msgPace // 灌消息闸：每条连接最多 40 条 / 10 秒
}

type Hub struct {
	mu        sync.RWMutex
	clients   map[*Client]bool
	bcast     chan bcastMsg
	agentSeen map[int64]int64 // agent 用户 id -> 最近一次调接口的时间戳（agent 不走 WS，靠这个算在线）
}

// agentOnlineWindow：agent 多久没动静算离线。poll 是 25 秒一轮，留足余量。
const agentOnlineWindow = 75

// bcastMsg：all=true 才是全员广播。users 为空只代表"没有接收者"，
// 绝不能理解成全员——否则成员查询失败时会把消息泄给所有人。
type bcastMsg struct {
	users  []int64
	data   []byte
	except *Client
	all    bool
}

func newHub() *Hub {
	return &Hub{
		clients:   map[*Client]bool{},
		bcast:     make(chan bcastMsg, 512),
		agentSeen: map[int64]int64{},
	}
}

func (h *Hub) run() {
	for m := range h.bcast {
		h.mu.RLock()
		for c := range h.clients {
			if m.except != nil && c == m.except {
				continue
			}
			if !m.all {
				// 定向广播：接收者为空就没人收，绝不能退化成全员
				if len(m.users) == 0 || !containsID(m.users, c.u.ID) {
					continue
				}
			}
			select {
			case c.send <- m.data:
			default: // 慢客户端直接丢帧，别拖累别人
			}
		}
		h.mu.RUnlock()
	}
}

// register 同步注册：先登记再启动读写协程，避免 reg/unreg 两个通道被乱序处理，
// 导致已断开的连接永久留在 clients 里（用户永远显示在线）。
// countUser 这个账号当前开了几条 WS
func (h *Hub) countUser(id int64) int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	n := 0
	for c := range h.clients {
		if c.u.ID == id {
			n++
		}
	}
	return n
}

func (h *Hub) register(c *Client) {
	h.mu.Lock()
	h.clients[c] = true
	h.mu.Unlock()
	h.sendPresence(c.u.ID, true)
}

func (h *Hub) unregister(c *Client) {
	h.mu.Lock()
	if !h.clients[c] {
		h.mu.Unlock()
		return
	}
	delete(h.clients, c)
	close(c.send)
	stillOnline := h.userOnlineLocked(c.u.ID)
	h.mu.Unlock()
	if !stillOnline {
		h.sendPresence(c.u.ID, false)
	}
}

// kickUser 登出时把这个用户的连接断开（其他设备的连接会带着自己的 token 重连）
func (h *Hub) kickUser(uid int64) {
	h.mu.RLock()
	victims := make([]*Client, 0, 2)
	for c := range h.clients {
		if c.u.ID == uid {
			victims = append(victims, c)
		}
	}
	h.mu.RUnlock()
	for _, c := range victims {
		_ = c.conn.Close()
	}
}

func containsID(ids []int64, id int64) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

func (h *Hub) userOnlineLocked(uid int64) bool {
	for c := range h.clients {
		if c.u.ID == uid {
			return true
		}
	}
	return false
}

func (h *Hub) onlineUsers() []int64 {
	h.mu.RLock()
	defer h.mu.RUnlock()
	seen := map[int64]bool{}
	out := []int64{}
	for c := range h.clients {
		if !seen[c.u.ID] {
			seen[c.u.ID] = true
			out = append(out, c.u.ID)
		}
	}
	// agent 走 HTTP 不用 WS：最近调过接口就算在线
	now := time.Now().Unix()
	for id, ts := range h.agentSeen {
		if !seen[id] && now-ts <= agentOnlineWindow {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// touchAgent 记一次 agent 活动；从"离线"变成"在线"时广播 presence
func (h *Hub) touchAgent(uid int64) {
	now := time.Now().Unix()
	h.mu.Lock()
	prev, ok := h.agentSeen[uid]
	h.agentSeen[uid] = now
	wasOffline := !ok || now-prev > agentOnlineWindow
	h.mu.Unlock()
	if wasOffline {
		h.sendPresence(uid, true)
	}
}

// sweepAgents 定期把没动静的 agent 标成离线（机器人挂了要能看出来）
func (h *Hub) sweepAgents() {
	now := time.Now().Unix()
	gone := []int64{}
	h.mu.Lock()
	for id, ts := range h.agentSeen {
		if now-ts > agentOnlineWindow {
			delete(h.agentSeen, id)
			gone = append(gone, id)
		}
	}
	h.mu.Unlock()
	for _, id := range gone {
		h.sendPresence(id, false)
	}
}

func (h *Hub) sendPresence(uid int64, online bool) {
	data, _ := json.Marshal(map[string]any{"t": "presence", "user": uid, "online": online})
	h.push(bcastMsg{data: data, all: true})
}

func (h *Hub) push(m bcastMsg) {
	select {
	case h.bcast <- m:
	default:
	}
}

// broadcastRoom 发给该房间所有在线成员；成员查不到就不发（宁可不发，不可发错人）
func (h *Hub) broadcastRoom(room int64, data []byte) {
	ids, err := roomMemberIDs(room)
	if err != nil {
		log.Printf("roomMemberIDs(%d): %v", room, err)
		return
	}
	h.push(bcastMsg{users: ids, data: data})
}

func (h *Hub) pushTo(ids []int64, data []byte) {
	h.push(bcastMsg{users: ids, data: data})
}

// ---- 连接 ----

func handleWS(w http.ResponseWriter, r *http.Request) {
	u, err := userByToken(tokenOf(r))
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	// 同一个账号最多 8 条 WS：脚本开几千条就是这几行挡住的
	if hub.countUser(u.ID) >= 8 {
		_ = conn.Close()
		return
	}
	c := &Client{hub: hub, u: u, tok: tokenOf(r), conn: conn,
		send: make(chan []byte, 64), pace: newMsgPace(40, 10*time.Second)}
	hub.register(c)
	// 记一条连接日志：手机后台服务连没连上，就靠这行判断（ua 区分 App 服务和网页）
	_ = r.URL.Query().Get("v")
	log.Printf("WS 连上: user=%d(%s) v=%s ua=%q 该用户现有 %d 条",
		u.ID, u.Username, r.URL.Query().Get("v"), clipUA(r.UserAgent()), hub.countUser(u.ID))

	rooms, _ := userRooms(u.ID)

	hello, _ := json.Marshal(map[string]any{
		"t":      "hello",
		"user":   u,
		"rooms":  rooms,
		"online": hub.onlineUsers(),
		"ts":     now(),
	})
	c.enqueue(hello)

	go c.writePump()
	go c.readPump()
}

func (c *Client) enqueue(b []byte) {
	select {
	case c.send <- b:
	default:
	}
}

func (c *Client) writePump() {
	ticker := time.NewTicker(pingPeriod)
	defer func() {
		ticker.Stop()
		_ = c.conn.Close()
	}()
	for {
		select {
		case b, ok := <-c.send:
			_ = c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if !ok {
				_ = c.conn.WriteMessage(websocket.CloseMessage, []byte{})
				return
			}
			if err := c.conn.WriteMessage(websocket.TextMessage, b); err != nil {
				return
			}
		case <-ticker.C:
			_ = c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}

func (c *Client) readPump() {
	defer func() {
		c.hub.unregister(c)
		_ = c.conn.Close()
	}()
	c.conn.SetReadLimit(maxMsgSize)
	_ = c.conn.SetReadDeadline(time.Now().Add(pongWait))
	c.conn.SetPongHandler(func(string) error {
		return c.conn.SetReadDeadline(time.Now().Add(pongWait))
	})
	for {
		_, data, err := c.conn.ReadMessage()
		if err != nil {
			return
		}
		// 灌消息直接断开：正常手打 10 秒发不了 40 条，脚本几秒就撞墙
		if !c.pace.allow() {
			log.Printf("user %d 发消息过快，断开连接", c.u.ID)
			_ = c.conn.WriteControl(websocket.CloseMessage,
				websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "发得太快了"), time.Now().Add(time.Second))
			return
		}
		var in wsIn
		if json.Unmarshal(data, &in) != nil {
			continue
		}
		switch in.T {
		case "send":
			c.onSend(in)
		case "read":
			// 只接受本房间里真实存在、且不超过最新一条的消息 id，
			// 否则成员可以把 last_read 顶到未来，未读数永远归零。
			if in.Room > 0 && in.ID > 0 && isMember(in.Room, c.u.ID) && in.ID <= latestMessageID(in.Room) {
				markRead(in.Room, c.u.ID, in.ID)
				ack, _ := json.Marshal(map[string]any{"t": "read", "room": in.Room, "user": c.u.ID, "id": in.ID})
				if ids, err := roomMemberIDs(in.Room); err == nil {
					c.hub.push(bcastMsg{users: ids, data: ack, except: c})
				}
			}
		case "edit":
			// 只能改自己的文本消息，且必须在本房间里
			if in.Room <= 0 || in.ID <= 0 || !isMember(in.Room, c.u.ID) {
				continue
			}
			body := strings.TrimSpace(in.Body)
			if body == "" || utf8.RuneCountInString(body) > maxBodyLen {
				continue
			}
			owner, room, kind, revoked, err := messageOwner(in.ID)
			if err != nil || owner != c.u.ID || room != in.Room || kind != "text" || revoked != 0 {
				continue
			}
			m, err := editMessage(in.ID, c.u.ID, body)
			if err != nil {
				continue
			}
			b, _ := json.Marshal(map[string]any{"t": "patch", "m": m})
			c.hub.broadcastRoom(in.Room, b)
		case "revoke":
			if in.Room <= 0 || in.ID <= 0 || !isMember(in.Room, c.u.ID) {
				continue
			}
			owner, room, _, revoked, err := messageOwner(in.ID)
			if err != nil || owner != c.u.ID || room != in.Room || revoked != 0 {
				continue
			}
			m, err := revokeMessage(in.ID, c.u.ID)
			if err != nil {
				continue
			}
			b, _ := json.Marshal(map[string]any{"t": "patch", "m": m})
			c.hub.broadcastRoom(in.Room, b)
		case "typing":
			if in.Room > 0 && isMember(in.Room, c.u.ID) {
				b, _ := json.Marshal(map[string]any{"t": "typing", "room": in.Room, "user": c.u.ID, "nick": c.u.Nickname})
				if ids, err := roomMemberIDs(in.Room); err == nil {
					c.hub.push(bcastMsg{users: ids, data: b, except: c})
				}
			}
		case "ping":
			b, _ := json.Marshal(map[string]any{"t": "pong"})
			c.enqueue(b)
		}
	}
}

func (c *Client) onSend(in wsIn) {
	if in.Room <= 0 {
		return
	}
	if !isMember(in.Room, c.u.ID) {
		return
	}
	kind := strings.TrimSpace(in.Kind)
	if kind == "" {
		kind = "text"
	}
	if kind != "text" && kind != "image" && kind != "file" && kind != "voice" {
		return
	}
	body := strings.TrimSpace(in.Body)
	if body == "" || utf8.RuneCountInString(body) > maxBodyLen {
		return
	}
	if (kind == "image" || kind == "file") && !strings.HasPrefix(body, "/uploads/") {
		return
	}
	var voiceMetaStr string
	if kind == "voice" {
		// 语音：body 只能是 /uploads/ 下的音频文件；时长 1ms–10 分钟；波形必须是 0-100 的数
		// （照 agentes 0100：时长另存毫秒，读不出元数据的播放器也能用）
		if !voiceBodyOK(body) || in.Duration <= 0 || in.Duration > 600000 {
			return
		}
		wave, ok := parseVoiceWave(in.Wave)
		if !ok {
			return
		}
		mj, err := json.Marshal(map[string]any{"voice": map[string]any{"ms": in.Duration, "wave": wave}})
		if err != nil {
			return
		}
		voiceMetaStr = string(mj)
	}
	// 话题：只能挂在本房间、自己看得到的「根消息」下面（根不能在话题里，也不认入群前的）
	threadRoot := int64(0)
	if in.Thread > 0 {
		_, trom, _, trev, terr := messageOwner(in.Thread)
		var tparent int64
		if terr == nil {
			_ = db.QueryRow(`SELECT thread_root FROM messages WHERE id=?`, in.Thread).Scan(&tparent)
		}
		if terr != nil || trom != in.Room || trev != 0 || tparent != 0 || in.Thread <= joinMsg(in.Room, c.u.ID) {
			return
		}
		threadRoot = in.Thread
	}
	// 按人限速（跨连接）：msgPace 是每条连接的，重连就清零；
	// 这道按 user id 算，换成重连也绕不过去。
	if !userMsgLimiter.allow("u:"+itoa(c.u.ID), 150, time.Minute) {
		_ = c.conn.WriteControl(websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.CloseTryAgainLater, "发得太频繁，歇一会儿"), time.Now().Add(time.Second))
		return
	}
	// 引用：只能引用同一个房间里、且自己入群之后的消息。
	// 少了 join_msg 这个下界，新成员可以引用入群前的旧消息，把原文从回复里带出来。
	replyTo := int64(0)
	if in.ReplyTo > 0 {
		if _, room, _, _, err := messageOwner(in.ReplyTo); err == nil && room == in.Room && in.ReplyTo > joinMsg(in.Room, c.u.ID) {
			replyTo = in.ReplyTo
		}
	}
	// 群选项「慢速模式」（照 tailchat SlowModeSettings）：普通成员按 (房间, 人) 独立计数，
	// 群主/群管理员/站管理员/机器人不受限制。放在卡作答之前：被限时直接 send_fail，
	// 不会出现「卡认领了但消息没发出去」的半截状态。
	if blocked, msg := slowModeBlocked(in.Room, c.u); blocked {
		b, _ := json.Marshal(map[string]any{"t": "send_fail", "temp": in.Temp, "msg": msg})
		c.enqueue(b)
		return
	}
	// 选择卡作答：这条消息引用着某张还开着的卡，且正文正好是卡上某个选项的文字。
	// 「首答生效」靠条件 UPDATE（claimCard）—— 抢不到就直接告诉客户端这条没发出去；
	// 抢到了答案消息带 meta{question,label}，卡片 meta 写 picked 并广播 patch（按钮置灰）。
	if replyTo > 0 && kind == "text" {
		if card, ok := cardOf(replyTo, in.Room); ok {
			if optID, matched := cardOptionMatch(replyTo, body); matched {
				if card.expired(now()) {
					b, _ := json.Marshal(map[string]any{"t": "send_fail", "temp": in.Temp,
						"msg": "这张卡已经过期了，等对方重新问吧"})
					c.enqueue(b)
					return
				}
				if card.State != "open" || !claimCard(replyTo, c.u.ID) {
					// 抢不到：如果是刚好在点下去那刻过期的，提示过期而不是「别人答过了」
					msg := "这张卡已经有人答过了"
					if c2, ok2 := cardOf(replyTo, in.Room); ok2 && c2.expired(now()) && c2.State == "open" {
						msg = "这张卡已经过期了，等对方重新问吧"
					}
					b, _ := json.Marshal(map[string]any{"t": "send_fail", "temp": in.Temp, "msg": msg})
					c.enqueue(b)
					return
				}
				m, err := insertMessageMeta(in.Room, c.u.ID, kind, body, replyTo,
					choiceAnswerMeta(card.Question, body), "card")
				if err != nil {
					reopenCard(replyTo) // 没存下来就把卡还回去
					log.Printf("insert message: %v", err)
					return
				}
				setCardAnswerMsgID(replyTo, m.ID)
				setCardPicked(replyTo, in.Room, optID)
				m.Nick = c.u.Nickname
				m.Avatar = c.u.Avatar
				m.Temp = in.Temp
				unhideRoom(in.Room)
				raw, _ := json.Marshal(map[string]any{"t": "msg", "m": m})
				c.hub.broadcastRoom(in.Room, raw)
				return
			}
		}
	}
	// 文件消息带上原始文件名和大小（文件名要清过，别让奇怪字符进库）
	var fileName string
	var fileSize int64
	if kind == "file" {
		fileName = safeFileName(in.FileName)
		fileSize = in.FileSize
		if fileSize < 0 || fileSize > maxUploadBytes() {
			fileSize = 0
		}
	}
	var m *Message
	var err error
	if kind == "voice" {
		m, err = insertMessageMeta(in.Room, c.u.ID, "voice", body, replyTo, voiceMetaStr, "app")
	} else {
		m, err = insertMessageFull(in.Room, c.u.ID, kind, body, fileName, fileSize, replyTo)
	}
	if err != nil {
		log.Printf("insert message: %v", err)
		return
	}
	m.Nick = c.u.Nickname
	m.Avatar = c.u.Avatar
	m.Temp = in.Temp
	if threadRoot > 0 {
		_ = setThreadRoot(m.ID, threadRoot)
		m.ThreadRoot = threadRoot
	}
	unhideRoom(in.Room) // 被我"删除聊天"的房间，来新消息要冒回来
	b, _ := json.Marshal(map[string]any{"t": "msg", "m": m})
	c.hub.broadcastRoom(in.Room, b)
}
