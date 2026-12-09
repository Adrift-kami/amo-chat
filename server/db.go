package main

import (
	"database/sql"
	"errors"
	"log"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

var db *sql.DB

var errNotFound = errors.New("not found")

// 会话 30 天不用就作废（滑动过期：每次带 token 的请求都会刷新 last_seen）
const sessionTTL = int64(30 * 24 * 3600)

const schemaSQL = `
CREATE TABLE IF NOT EXISTS users (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  username   TEXT UNIQUE NOT NULL,
  nickname   TEXT NOT NULL,
  pwd        TEXT NOT NULL,
  avatar     TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS invites (
  code       TEXT PRIMARY KEY,
  used_by    INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS sessions (
  token      TEXT PRIMARY KEY,
  user_id    INTEGER NOT NULL,
  created_at INTEGER NOT NULL,
  last_seen  INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS rooms (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  name       TEXT NOT NULL,
  kind       TEXT NOT NULL,
  dm_key     TEXT NOT NULL DEFAULT '',
  owner      INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_rooms_dm ON rooms(dm_key) WHERE dm_key <> '';
CREATE TABLE IF NOT EXISTS members (
  room_id    INTEGER NOT NULL,
  user_id    INTEGER NOT NULL,
  last_read  INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (room_id, user_id)
);
CREATE TABLE IF NOT EXISTS messages (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  room_id    INTEGER NOT NULL,
  user_id    INTEGER NOT NULL,
  kind       TEXT NOT NULL,
  body       TEXT NOT NULL,
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_messages_room ON messages(room_id, id);
`

// ---- 模型 ----

type User struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	Nickname string `json:"nickname"`
	Avatar   string `json:"avatar"`
}

type Room struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Kind       string `json:"kind"` // group | dm
	Owner      int64  `json:"owner"`
	LastBody   string `json:"last_body"`
	LastKind   string `json:"last_kind"`
	LastTs     int64  `json:"last_ts"`
	Unread     int64  `json:"unread"`
	PeerID     int64  `json:"peer_id,omitempty"`
	PeerNick   string `json:"peer_nick,omitempty"`
	PeerAvatar string `json:"peer_avatar,omitempty"`
	Members    []User `json:"members,omitempty"`
}

type Message struct {
	ID     int64  `json:"id"`
	Room   int64  `json:"room"`
	User   int64  `json:"user"`
	Kind   string `json:"kind"` // text | image | system
	Body   string `json:"body"`
	Ts     int64  `json:"ts"`
	Nick   string `json:"nick,omitempty"`
	Avatar string `json:"avatar,omitempty"`
	Temp   string `json:"temp,omitempty"`
}

func now() int64 { return time.Now().Unix() }

func openDB(path string) error {
	var err error
	// 纯 Go 驱动（modernc.org/sqlite）：不需要 cgo，任意平台一条命令交叉编译。
	// 参数从 mattn 的 _busy_timeout/_journal_mode 改成 modernc 的 _pragma=xxx(yyy)。
	// 路径里的 # ? % 必须转义，否则 SQLite 会把 # 之后当片段、? 之后当查询参数，
	// 可能打开到错误的位置。（注意别用 url.URL.String()，它会拼成 file://C:/...，
	// 冒号会被当成 host，modernc 直接报 out of memory。）
	esc := strings.NewReplacer("%", "%25", "#", "%23", "?", "%3f").Replace(filepath.ToSlash(path))
	db, err = sql.Open("sqlite", "file:"+esc+
		"?_pragma=journal_mode(WAL)"+
		"&_pragma=busy_timeout(5000)"+
		"&_pragma=synchronous(NORMAL)"+
		"&_pragma=foreign_keys(on)")
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(schemaSQL); err != nil {
		return err
	}
	return db.Ping()
}

// ---- 用户 ----

func createUser(username, nickname, pwdHash string) (*User, error) {
	ts := now()
	res, err := db.Exec(`INSERT INTO users(username,nickname,pwd,created_at) VALUES(?,?,?,?)`,
		username, nickname, pwdHash, ts)
	_ = res
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return &User{ID: id, Username: username, Nickname: nickname}, nil
}

func userByID(id int64) (*User, error) {
	u := &User{}
	err := db.QueryRow(`SELECT id,username,nickname,avatar FROM users WHERE id=?`, id).
		Scan(&u.ID, &u.Username, &u.Nickname, &u.Avatar)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNotFound
	}
	return u, err
}

func userAuthByName(username string) (*User, string, error) {
	u := &User{}
	var pwd string
	err := db.QueryRow(`SELECT id,username,nickname,avatar,pwd FROM users WHERE username=?`, username).
		Scan(&u.ID, &u.Username, &u.Nickname, &u.Avatar, &pwd)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", errNotFound
	}
	return u, pwd, err
}

func allUsers() ([]User, error) {
	rows, err := db.Query(`SELECT id,username,nickname,avatar FROM users ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.ID, &u.Username, &u.Nickname, &u.Avatar); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// ---- 会话 ----

func createSession(userID int64, token string) error {
	_, err := db.Exec(`INSERT INTO sessions(token,user_id,created_at,last_seen) VALUES(?,?,?,?)`,
		token, userID, now(), now())
	return err
}

func userByToken(token string) (*User, error) {
	if token == "" {
		return nil, errNotFound
	}
	u := &User{}
	err := db.QueryRow(`SELECT u.id,u.username,u.nickname,u.avatar FROM sessions s
		JOIN users u ON u.id=s.user_id WHERE s.token=? AND s.last_seen >= ?`, token, now()-sessionTTL).
		Scan(&u.ID, &u.Username, &u.Nickname, &u.Avatar)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	_, _ = db.Exec(`UPDATE sessions SET last_seen=? WHERE token=?`, now(), token)
	return u, nil
}

// ---- 邀请码 ----

func newInvite(code string) error {
	_, err := db.Exec(`INSERT OR IGNORE INTO invites(code,created_at) VALUES(?,?)`, code, now())
	return err
}

// consumeInvite 原子占用邀请码
func consumeInvite(code string, userID int64) (bool, error) {
	res, err := db.Exec(`UPDATE invites SET used_by=? WHERE code=? AND used_by=0`, userID, code)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

func inviteExists(code string) bool {
	var n int
	_ = db.QueryRow(`SELECT COUNT(*) FROM invites WHERE code=?`, code).Scan(&n)
	return n > 0
}

// ---- 房间 ----

func isMember(roomID, userID int64) bool {
	var n int
	_ = db.QueryRow(`SELECT COUNT(*) FROM members WHERE room_id=? AND user_id=?`, roomID, userID).Scan(&n)
	return n > 0
}

func roomMembers(roomID int64) ([]User, error) {
	rows, err := db.Query(`SELECT u.id,u.username,u.nickname,u.avatar FROM members m
		JOIN users u ON u.id=m.user_id WHERE m.room_id=? ORDER BY u.id`, roomID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.ID, &u.Username, &u.Nickname, &u.Avatar); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// roomMemberIDs 返回房间成员；查询失败必须把错误传出去，
// 调用方不能把"查不到"当成"发给所有人"。
func roomMemberIDs(roomID int64) ([]int64, error) {
	rows, err := db.Query(`SELECT user_id FROM members WHERE room_id=?`, roomID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// latestMessageID 房间最后一条消息的 id（没有就是 0）
func latestMessageID(roomID int64) int64 {
	var id int64
	_ = db.QueryRow(`SELECT COALESCE(MAX(id),0) FROM messages WHERE room_id=?`, roomID).Scan(&id)
	return id
}

// pruneSessions 清掉过期的会话，避免 sessions 表无限长
func pruneSessions() {
	if _, err := db.Exec(`DELETE FROM sessions WHERE last_seen < ?`, now()-sessionTTL); err != nil {
		log.Printf("pruneSessions: %v", err)
	}
}

func createRoom(name, kind, dmKey string, owner int64, memberIDs []int64) (*Room, error) {
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO rooms(name,kind,dm_key,owner,created_at) VALUES(?,?,?,?,?)`,
		name, kind, dmKey, owner, now())
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	seen := map[int64]bool{}
	for _, uid := range memberIDs {
		if seen[uid] {
			continue
		}
		seen[uid] = true
		if _, err := tx.Exec(`INSERT OR IGNORE INTO members(room_id,user_id,last_read) VALUES(?,?,0)`, id, uid); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &Room{ID: id, Name: name, Kind: kind, Owner: owner}, nil
}

func dmRoomKey(a, b int64) string {
	if a > b {
		a, b = b, a
	}
	return itoa(a) + ":" + itoa(b)
}

func findRoomByDMKey(key string) (int64, error) {
	var id int64
	err := db.QueryRow(`SELECT id FROM rooms WHERE dm_key=?`, key).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, errNotFound
	}
	return id, err
}

// userRooms 返回带未读数和最后一条消息的房间列表
func userRooms(userID int64) ([]Room, error) {
	q := `SELECT r.id, r.name, r.kind, r.owner,
	  COALESCE((SELECT m.body  FROM messages m WHERE m.room_id=r.id ORDER BY m.id DESC LIMIT 1),'') AS last_body,
	  COALESCE((SELECT m.kind  FROM messages m WHERE m.room_id=r.id ORDER BY m.id DESC LIMIT 1),'') AS last_kind,
	  COALESCE((SELECT m.created_at FROM messages m WHERE m.room_id=r.id ORDER BY m.id DESC LIMIT 1),0) AS last_ts,
	  (SELECT COUNT(*) FROM messages m WHERE m.room_id=r.id AND m.id > mem.last_read AND m.user_id<>?) AS unread
	FROM rooms r JOIN members mem ON mem.room_id=r.id AND mem.user_id=?
	ORDER BY last_ts DESC, r.id DESC`
	rows, err := db.Query(q, userID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Room{}
	for rows.Next() {
		var r Room
		if err := rows.Scan(&r.ID, &r.Name, &r.Kind, &r.Owner, &r.LastBody, &r.LastKind, &r.LastTs, &r.Unread); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// dm 房间补上对方信息，群房间带上成员（前端要显示"N 人在线"）
	for i := range out {
		ms, _ := roomMembers(out[i].ID)
		if out[i].Kind == "dm" {
			for _, u := range ms {
				if u.ID != userID {
					out[i].PeerID = u.ID
					out[i].PeerNick = u.Nickname
					out[i].PeerAvatar = u.Avatar
				}
			}
			continue
		}
		out[i].Members = ms
	}
	return out, nil
}

func markRead(roomID, userID, lastID int64) {
	_, _ = db.Exec(`UPDATE members SET last_read=? WHERE room_id=? AND user_id=? AND last_read<?`,
		lastID, roomID, userID, lastID)
}

// ---- 消息 ----

func insertMessage(roomID, userID int64, kind, body string) (*Message, error) {
	ts := now()
	res, err := db.Exec(`INSERT INTO messages(room_id,user_id,kind,body,created_at) VALUES(?,?,?,?,?)`,
		roomID, userID, kind, body, ts)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return &Message{ID: id, Room: roomID, User: userID, Kind: kind, Body: body, Ts: ts}, nil
}

const msgSelect = `SELECT m.id,m.room_id,m.user_id,m.kind,m.body,m.created_at,u.nickname,u.avatar
	FROM messages m JOIN users u ON u.id=m.user_id `

func scanMessages(rows *sql.Rows) ([]Message, error) {
	defer rows.Close()
	out := []Message{}
	for rows.Next() {
		var m Message
		if err := rows.Scan(&m.ID, &m.Room, &m.User, &m.Kind, &m.Body, &m.Ts, &m.Nick, &m.Avatar); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func latestMessages(roomID int64, before int64, limit int) ([]Message, error) {
	if before <= 0 {
		rows, err := db.Query(msgSelect+`WHERE m.room_id=? ORDER BY m.id DESC LIMIT ?`, roomID, limit)
		if err != nil {
			return nil, err
		}
		ms, err := scanMessages(rows)
		if err != nil {
			return nil, err
		}
		// 反转为时间正序
		for i, j := 0, len(ms)-1; i < j; i, j = i+1, j-1 {
			ms[i], ms[j] = ms[j], ms[i]
		}
		return ms, nil
	}
	rows, err := db.Query(msgSelect+`WHERE m.room_id=? AND m.id<? ORDER BY m.id DESC LIMIT ?`, roomID, before, limit)
	if err != nil {
		return nil, err
	}
	ms, err := scanMessages(rows)
	if err != nil {
		return nil, err
	}
	for i, j := 0, len(ms)-1; i < j; i, j = i+1, j-1 {
		ms[i], ms[j] = ms[j], ms[i]
	}
	return ms, nil
}

func messagesAfter(roomID int64, after int64) ([]Message, error) {
	rows, err := db.Query(msgSelect+`WHERE m.room_id=? AND m.id>? ORDER BY m.id ASC LIMIT 200`, roomID, after)
	if err != nil {
		return nil, err
	}
	return scanMessages(rows)
}

func lastMessageOf(roomID int64) (*Message, error) {
	rows, err := db.Query(msgSelect+`WHERE m.room_id=? ORDER BY m.id DESC LIMIT 1`, roomID)
	if err != nil {
		return nil, err
	}
	ms, err := scanMessages(rows)
	if err != nil || len(ms) == 0 {
		return nil, err
	}
	return &ms[0], nil
}
