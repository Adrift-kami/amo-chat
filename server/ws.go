package main

import (
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"
)

var upgrader = websocket.Upgrader{
	ReadBufferSize:  4096,
	WriteBufferSize: 4096,
	CheckOrigin:     func(r *http.Request) bool { return true },
}

const (
	writeWait  = 10 * time.Second
	pongWait   = 70 * time.Second
	pingPeriod = 50 * time.Second
	maxMsgSize = 128 << 10
)

type wsIn struct {
	T    string `json:"t"`
	Room int64  `json:"room"`
	Kind string `json:"kind"`
	Body string `json:"body"`
	Temp string `json:"temp"`
	ID   int64  `json:"id"`
}

type Client struct {
	hub  *Hub
	u    *User
	conn *websocket.Conn
	send chan []byte
}

type Hub struct {
	mu      sync.RWMutex
	clients map[*Client]bool
	reg     chan *Client
	unreg   chan *Client
	bcast   chan bcastMsg
}

// bcastMsg.users 为空表示广播给所有人
type bcastMsg struct {
	users  []int64
	data   []byte
	except *Client
}

func newHub() *Hub {
	return &Hub{
		clients: map[*Client]bool{},
		reg:     make(chan *Client, 64),
		unreg:   make(chan *Client, 64),
		bcast:   make(chan bcastMsg, 512),
	}
}

func (h *Hub) run() {
	for {
		select {
		case c := <-h.reg:
			h.mu.Lock()
			h.clients[c] = true
			h.mu.Unlock()
			h.sendPresence(c.u.ID, true)
		case c := <-h.unreg:
			h.mu.Lock()
			if h.clients[c] {
				delete(h.clients, c)
				close(c.send)
			}
			stillOnline := h.userOnlineLocked(c.u.ID)
			h.mu.Unlock()
			if !stillOnline {
				h.sendPresence(c.u.ID, false)
			}
		case m := <-h.bcast:
			h.mu.RLock()
			for c := range h.clients {
				if m.except != nil && c == m.except {
					continue
				}
				if len(m.users) > 0 && !containsID(m.users, c.u.ID) {
					continue
				}
				select {
				case c.send <- m.data:
				default: // 慢客户端直接丢帧，别拖累别人
				}
			}
			h.mu.RUnlock()
		}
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
	return out
}

func (h *Hub) sendPresence(uid int64, online bool) {
	data, _ := json.Marshal(map[string]any{"t": "presence", "user": uid, "online": online})
	h.push(bcastMsg{data: data})
}

func (h *Hub) push(m bcastMsg) {
	select {
	case h.bcast <- m:
	default:
	}
}

// broadcastRoom 发给该房间所有在线成员
func (h *Hub) broadcastRoom(room int64, data []byte) {
	h.push(bcastMsg{users: roomMemberIDs(room), data: data})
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
	c := &Client{hub: hub, u: u, conn: conn, send: make(chan []byte, 64)}
	hub.reg <- c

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
		c.hub.unreg <- c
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
		var in wsIn
		if json.Unmarshal(data, &in) != nil {
			continue
		}
		switch in.T {
		case "send":
			c.onSend(in)
		case "read":
			if in.Room > 0 && isMember(in.Room, c.u.ID) {
				markRead(in.Room, c.u.ID, in.ID)
				ack, _ := json.Marshal(map[string]any{"t": "read", "room": in.Room, "user": c.u.ID, "id": in.ID})
				c.hub.push(bcastMsg{users: roomMemberIDs(in.Room), data: ack, except: c})
			}
		case "typing":
			if in.Room > 0 && isMember(in.Room, c.u.ID) {
				b, _ := json.Marshal(map[string]any{"t": "typing", "room": in.Room, "user": c.u.ID, "nick": c.u.Nickname})
				c.hub.push(bcastMsg{users: roomMemberIDs(in.Room), data: b, except: c})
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
	if kind != "text" && kind != "image" {
		return
	}
	body := strings.TrimSpace(in.Body)
	if body == "" || utf8.RuneCountInString(body) > 4000 {
		return
	}
	if kind == "image" && !strings.HasPrefix(body, "/uploads/") {
		return
	}
	m, err := insertMessage(in.Room, c.u.ID, kind, body)
	if err != nil {
		log.Printf("insert message: %v", err)
		return
	}
	m.Nick = c.u.Nickname
	m.Avatar = c.u.Avatar
	m.Temp = in.Temp
	b, _ := json.Marshal(map[string]any{"t": "msg", "m": m})
	c.hub.broadcastRoom(in.Room, b)
}
