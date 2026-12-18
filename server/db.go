package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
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
  role         TEXT NOT NULL DEFAULT 'user',
  agent_token  TEXT NOT NULL DEFAULT '',
  agent_owner  INTEGER NOT NULL DEFAULT 0,   -- agent 属于谁：默认只有归属者能看到和使用
  agent_public INTEGER NOT NULL DEFAULT 0,   -- 0 私有（默认）/ 1 对所有人开放
  deleted      INTEGER NOT NULL DEFAULT 0,   -- 软删除
  agent_style  TEXT NOT NULL DEFAULT '',     -- AI 回复风格：''/simple 白话（默认） | technical 技术化（照 agentes-chat 0147）
  agent_prompt TEXT NOT NULL DEFAULT '',     -- AI 的人设 / 设定（agent 自己的固定提示词；/api/agent/context 注入）
  created_at   INTEGER NOT NULL
);
-- 好友关系：a_id < b_id 保证一对人只有一行，避免正反两条重复
CREATE TABLE IF NOT EXISTS friends (
  a_id       INTEGER NOT NULL,
  b_id       INTEGER NOT NULL,
  status     TEXT NOT NULL DEFAULT 'pending',  -- pending | accepted
  req_by     INTEGER NOT NULL,                 -- 谁发起的申请
  created_at INTEGER NOT NULL,
  PRIMARY KEY (a_id, b_id)
);
CREATE INDEX IF NOT EXISTS idx_friends_b ON friends(b_id);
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
  auto_route INTEGER NOT NULL DEFAULT 0,  -- 群选项：没人 @ 时也让 AI 判断要不要接话（默认关）
  description   TEXT NOT NULL DEFAULT '',    -- 群描述（照 agentes-chat「频道描述」，≤120 字）
  owner_only    INTEGER NOT NULL DEFAULT 0,  -- 群选项：仅群主可改设置（默认关 = 群主和群管理员都能改）
  slow_interval INTEGER NOT NULL DEFAULT 0,  -- 群选项：慢速模式窗口秒数（照 tailchat SlowModeSettings），0 = 关
  slow_max      INTEGER NOT NULL DEFAULT 0,  -- 群选项：窗口内最多发几条，0 = 关
  created_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_rooms_dm ON rooms(dm_key) WHERE dm_key <> '';
CREATE TABLE IF NOT EXISTS members (
  room_id    INTEGER NOT NULL,
  user_id    INTEGER NOT NULL,
  last_read  INTEGER NOT NULL DEFAULT 0,
  join_msg   INTEGER NOT NULL DEFAULT 0,  -- 进群那一刻房间的最大消息 id，之前的看不到
  pinned     INTEGER NOT NULL DEFAULT 0,  -- 我这边置顶了没（每个人各自的状态）
  pinned_at  INTEGER NOT NULL DEFAULT 0,  -- 置顶时间，用来排先后
  hidden     INTEGER NOT NULL DEFAULT 0,  -- 我"删除了聊天"：先从列表里藏起来，来新消息再冒出来
  is_admin   INTEGER NOT NULL DEFAULT 0,  -- 群管理员（群主记在 rooms.owner 上）
  PRIMARY KEY (room_id, user_id)
);
CREATE TABLE IF NOT EXISTS messages (
  file_name  TEXT NOT NULL DEFAULT '',
  file_size  INTEGER NOT NULL DEFAULT 0,
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  room_id    INTEGER NOT NULL,
  user_id    INTEGER NOT NULL,
  kind       TEXT NOT NULL,
  body       TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  revoked    INTEGER NOT NULL DEFAULT 0,
  revoked_at INTEGER NOT NULL DEFAULT 0,
  edited_at  INTEGER NOT NULL DEFAULT 0,
  reply_to   INTEGER NOT NULL DEFAULT 0,
  file_expired INTEGER NOT NULL DEFAULT 0   -- 附件已过保留期被清理
);
CREATE INDEX IF NOT EXISTS idx_messages_room ON messages(room_id, id);
-- 选择卡/审批卡的待答状态：一条卡消息一行。首答生效靠条件 UPDATE
-- （state='open' → 'answered'，0 行受影响就是别人先答了）。
CREATE TABLE IF NOT EXISTS cards (
  msg_id        INTEGER PRIMARY KEY,
  room_id       INTEGER NOT NULL,
  kind          TEXT NOT NULL DEFAULT '',      -- ask | stretch | confirm | choice …
  question      TEXT NOT NULL DEFAULT '',
  state         TEXT NOT NULL DEFAULT 'open',  -- open | answered
  answered_by   INTEGER NOT NULL DEFAULT 0,
  answered_at   INTEGER NOT NULL DEFAULT 0,
  answer_msg_id INTEGER NOT NULL DEFAULT 0,
  expires_at    INTEGER NOT NULL DEFAULT 0   -- 过期时间（unix 秒，0 = 不过期）；过期后不收答案
);
-- 动态（好友圈）：帖子 + 点赞 + 评论。可见性 friends(默认) | public | self
CREATE TABLE IF NOT EXISTS posts (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  user_id    INTEGER NOT NULL,
  body       TEXT NOT NULL DEFAULT '',
  images     TEXT NOT NULL DEFAULT '[]',        -- JSON 字符串数组：/uploads/… 最多 9 张
  visibility TEXT NOT NULL DEFAULT 'friends',
  created_at INTEGER NOT NULL,
  revoked    INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_posts_id ON posts(id DESC);
CREATE TABLE IF NOT EXISTS post_likes (
  post_id    INTEGER NOT NULL,
  user_id    INTEGER NOT NULL,
  created_at INTEGER NOT NULL,
  PRIMARY KEY (post_id, user_id)
);
CREATE TABLE IF NOT EXISTS post_comments (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  post_id    INTEGER NOT NULL,
  user_id    INTEGER NOT NULL,
  reply_to   INTEGER NOT NULL DEFAULT 0,        -- 回复谁（users.id，0 = 直接评论）
  body       TEXT NOT NULL,
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_post_comments ON post_comments(post_id, id);
-- 无 @ 路由的决策记录：bridge 每次让小模型打分后记一笔（选了谁 / 分数 / 候选），方便查「刚才为啥没叫它」
CREATE TABLE IF NOT EXISTS routing_decisions (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  room_id    INTEGER NOT NULL,
  msg_id     INTEGER NOT NULL DEFAULT 0,
  agent_id   INTEGER NOT NULL DEFAULT 0,
  candidates TEXT NOT NULL DEFAULT '[]',
  picked     TEXT NOT NULL DEFAULT '',
  score      REAL NOT NULL DEFAULT 0,
  reason     TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_routing_room ON routing_decisions(room_id, id DESC);
-- 电脑（本机执行端，照 agentes ADR 0025 connected computers）：配对的机器 + 一次性配对码
CREATE TABLE IF NOT EXISTS machines (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  user_id    INTEGER NOT NULL,
  name       TEXT NOT NULL,
  dir        TEXT NOT NULL DEFAULT '',      -- 配对时 runner 报上来的工作目录（展示用；真正的白名单在 runner 端）
  host       TEXT NOT NULL DEFAULT '',
  token_hash TEXT NOT NULL,                 -- sha256(agm_ 机器 token)
  created_at INTEGER NOT NULL,
  last_seen  INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_machines_user ON machines(user_id);
CREATE TABLE IF NOT EXISTS machine_pairings (
  code_hash  TEXT PRIMARY KEY,              -- sha256(8 位配对码，大写无横杠)
  user_id    INTEGER NOT NULL,
  name       TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL
);
-- 定时活（v0.60）：到点服务端以主人身份往房间发一条普通文本消息
CREATE TABLE IF NOT EXISTS routines (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  user_id    INTEGER NOT NULL,
  room_id    INTEGER NOT NULL,
  title      TEXT NOT NULL DEFAULT '',
  prompt     TEXT NOT NULL,
  sched_kind TEXT NOT NULL DEFAULT 'daily', -- daily | every
  sched_time TEXT NOT NULL DEFAULT '',      -- daily 的 HH:MM
  sched_min  INTEGER NOT NULL DEFAULT 0,    -- every 的分钟数
  next_at    INTEGER NOT NULL DEFAULT 0,
  last_run   INTEGER NOT NULL DEFAULT 0,
  enabled    INTEGER NOT NULL DEFAULT 1,
  created_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_routines_due ON routines(enabled, next_at);
-- AI 记忆本（v0.60）：每个 AI 一本笔记，AI 自己记（[[REMEMBER]]），主人可看/改
CREATE TABLE IF NOT EXISTS agent_notes (
  user_id    INTEGER PRIMARY KEY,
  content    TEXT NOT NULL DEFAULT '',
  updated_at INTEGER NOT NULL DEFAULT 0
);
-- 接入引导（v0.62）：一次性接入码 + bridge 上报的在线状态
CREATE TABLE IF NOT EXISTS agent_pairings (
  code_hash  TEXT PRIMARY KEY,
  user_id    INTEGER NOT NULL,
  agent_id   INTEGER NOT NULL UNIQUE,      -- 一个 AI 同时只有一个有效接入码
  created_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS agent_bridges (
  agent_id   INTEGER PRIMARY KEY,
  status     TEXT NOT NULL DEFAULT '',     -- idle | busy
  cli        TEXT NOT NULL DEFAULT '',
  workdir    TEXT NOT NULL DEFAULT '',
  host       TEXT NOT NULL DEFAULT '',
  updated_at INTEGER NOT NULL DEFAULT 0
);
`

// ---- 模型 ----

type User struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	Nickname string `json:"nickname"`
	Avatar   string `json:"avatar"`
	Role     string `json:"role,omitempty"` // admin | user | agent（空 = user）

	AgentToken  string `json:"-"`                      // 只有 role=agent 才有，用于 HTTP 接口，别发给前端
	AgentOwner  int64  `json:"agent_owner,omitempty"`  // agent 的归属者：只有他能看到/使用
	AgentPublic int    `json:"agent_public,omitempty"` // 0=只有归属者可用（默认），1=公开
	AgentPrompt string `json:"-"`                      // AI 的设定（人设提示词），由 agentBrief 单独发给归属者
	Deleted     int    `json:"-"`                      // 软删除：从所有列表消失，保留历史消息
}

func (u *User) IsAdmin() bool { return u != nil && u.Role == "admin" }
func (u *User) IsAgent() bool { return u != nil && u.Role == "agent" }

type Room struct {
	ID           int64   `json:"id"`
	Name         string  `json:"name"`
	Kind         string  `json:"kind"` // group | dm
	Owner        int64   `json:"owner"`
	AutoRoute    bool    `json:"auto_route,omitempty"`    // 群选项：没人 @ 时也让 AI 判断要不要接话（默认关）
	Description  string  `json:"description,omitempty"`   // 群描述
	OwnerOnly    bool    `json:"owner_only,omitempty"`    // 群选项：仅群主可改设置
	SlowInterval int     `json:"slow_interval,omitempty"` // 群选项：慢速模式窗口秒数（0=关）
	SlowMax      int     `json:"slow_max,omitempty"`      // 群选项：窗口内最多几条
	Admins       []int64 `json:"admins,omitempty"`        // 群管理员 user id（不含群主）
	LastBody     string  `json:"last_body"`
	LastFile     string  `json:"last_file,omitempty"` // 最后一条是文件时，带上文件名
	LastKind     string  `json:"last_kind"`
	LastTs       int64   `json:"last_ts"`
	Unread       int64   `json:"unread"`
	PeerID       int64   `json:"peer_id,omitempty"`
	PeerNick     string  `json:"peer_nick,omitempty"`
	PeerAvatar   string  `json:"peer_avatar,omitempty"`
	Members      []User  `json:"members,omitempty"`
}

type Message struct {
	ID          int64  `json:"id"`
	Room        int64  `json:"room"`
	User        int64  `json:"user"`
	Kind        string `json:"kind"` // text | image | file | system
	Body        string `json:"body"`
	FileName    string `json:"file_name,omitempty"` // kind=file 时的原始文件名
	FileSize    int64  `json:"file_size,omitempty"` // kind=file 时的大小（字节）
	Ts          int64  `json:"ts"`
	Nick        string `json:"nick,omitempty"`
	Avatar      string `json:"avatar,omitempty"`
	Temp        string `json:"temp,omitempty"`
	Revoked     int    `json:"revoked,omitempty"`
	RevokedAt   int64  `json:"revoked_at,omitempty"`
	EditedAt    int64  `json:"edited_at,omitempty"`
	ReplyTo     int64  `json:"reply_to,omitempty"`
	FileExpired int    `json:"file_expired,omitempty"` // 附件已被清理（超过保留期）
	// 被引用那条的摘要（服务端补好，前端不用再查）
	ReplyBody string `json:"reply_body,omitempty"`
	ReplyNick string `json:"reply_nick,omitempty"`
	ReplyKind string `json:"reply_kind,omitempty"`
	ReplyGone int    `json:"reply_gone,omitempty"`
	// Meta 结构化附件信息（JSON 字符串）：选择卡片、审批卡都放这里
	// 例：{"type":"choice","options":[{"id":"go","label":"继续"}]}
	// 空字符串 = 普通消息。前端只有 meta 非空且 type 认识时才渲染额外 UI。
	Meta string `json:"meta,omitempty"`
	// Origin 这条消息是怎么来的（服务端写，客户端不可传）：
	// app=人在界面手打 | agent=AI 发的 | card=点了选择卡 | system=服务端生成。
	// 只有 app 的字算「本人要求」，其余在给模型的提示里只当资料。
	Origin string `json:"origin,omitempty"`
	// 话题（v0.61）：ThreadRoot>0 = 这条是那个根消息下面的话题回复（不进主聊天流）
	ThreadRoot int64 `json:"thread_root,omitempty"`
	// ThreadCount 只有根消息才有：这个话题下面有几条回复
	ThreadCount int `json:"thread_count,omitempty"`
}

// SearchHit 是搜索命中的一条消息（带房间信息，方便前端跳转）
type SearchHit struct {
	ID       int64  `json:"id"`
	Room     int64  `json:"room"`
	RoomName string `json:"room_name"`
	RoomKind string `json:"room_kind"`
	User     int64  `json:"user"`
	Nick     string `json:"nick"`
	Kind     string `json:"kind"`
	Body     string `json:"body"`
	Ts       int64  `json:"ts"`
}

func now() int64 { return time.Now().Unix() }

// migrate 给老库补列。项目没有迁移框架，靠 PRAGMA 看现有列、缺什么补什么，
// 重复执行无副作用（已有的列直接跳过）。
func migrate() error {
	have := map[string]bool{}
	rows, err := db.Query(`PRAGMA table_info(messages)`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var dflt any
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		have[name] = true
	}
	rows.Close()

	alter := []struct{ col, ddl string }{
		{"revoked", `ALTER TABLE messages ADD COLUMN revoked INTEGER NOT NULL DEFAULT 0`},
		{"revoked_at", `ALTER TABLE messages ADD COLUMN revoked_at INTEGER NOT NULL DEFAULT 0`},
		{"edited_at", `ALTER TABLE messages ADD COLUMN edited_at INTEGER NOT NULL DEFAULT 0`},
		{"reply_to", `ALTER TABLE messages ADD COLUMN reply_to INTEGER NOT NULL DEFAULT 0`},
		{"file_expired", `ALTER TABLE messages ADD COLUMN file_expired INTEGER NOT NULL DEFAULT 0`},
		{"meta", `ALTER TABLE messages ADD COLUMN meta TEXT NOT NULL DEFAULT ''`},
		{"origin", `ALTER TABLE messages ADD COLUMN origin TEXT NOT NULL DEFAULT 'app'`},
		{"thread_root", `ALTER TABLE messages ADD COLUMN thread_root INTEGER NOT NULL DEFAULT 0`},
	}
	for _, a := range alter {
		if have[a.col] {
			continue
		}
		if _, err := db.Exec(a.ddl); err != nil {
			return fmt.Errorf("migrate messages.%s: %w", a.col, err)
		}
		log.Printf("migrate: messages.%s 已补上", a.col)
	}
	// 话题回复计数子查询靠这个索引（老库补完列才能建）
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_messages_thread ON messages(thread_root, id)`); err != nil {
		return fmt.Errorf("migrate messages thread index: %w", err)
	}

	// users.role
	haveRole := false
	urows, err := db.Query(`PRAGMA table_info(users)`)
	if err != nil {
		return err
	}
	for urows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var dflt any
		if err := urows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			urows.Close()
			return err
		}
		if name == "role" {
			haveRole = true
		}
	}
	urows.Close()
	if !haveRole {
		if _, err := db.Exec(`ALTER TABLE users ADD COLUMN role TEXT NOT NULL DEFAULT 'user'`); err != nil {
			return fmt.Errorf("migrate users.role: %w", err)
		}
		log.Printf("migrate: users.role 已补上")
	}

	// members.pinned / pinned_at / hidden（置顶 / 删除聊天，都是每人各自的）
	for _, col := range []struct{ name, ddl string }{
		{"pinned", `ALTER TABLE members ADD COLUMN pinned INTEGER NOT NULL DEFAULT 0`},
		{"pinned_at", `ALTER TABLE members ADD COLUMN pinned_at INTEGER NOT NULL DEFAULT 0`},
		{"hidden", `ALTER TABLE members ADD COLUMN hidden INTEGER NOT NULL DEFAULT 0`},
	} {
		if !hasColumn("members", col.name) {
			if _, err := db.Exec(col.ddl); err != nil {
				return fmt.Errorf("migrate members.%s: %w", col.name, err)
			}
			log.Printf("migrate: members.%s 已补上", col.name)
		}
	}

	// messages.file_name / file_size（发文件用）
	for _, col := range []struct{ name, ddl string }{
		{"file_name", `ALTER TABLE messages ADD COLUMN file_name TEXT NOT NULL DEFAULT ''`},
		{"file_size", `ALTER TABLE messages ADD COLUMN file_size INTEGER NOT NULL DEFAULT 0`},
	} {
		if !hasColumn("messages", col.name) {
			if _, err := db.Exec(col.ddl); err != nil {
				return fmt.Errorf("migrate messages.%s: %w", col.name, err)
			}
			log.Printf("migrate: messages.%s 已补上", col.name)
		}
	}

	// users.agent_owner / agent_public / deleted
	for _, col := range []struct{ name, ddl string }{
		{"agent_owner", `ALTER TABLE users ADD COLUMN agent_owner INTEGER NOT NULL DEFAULT 0`},
		{"agent_public", `ALTER TABLE users ADD COLUMN agent_public INTEGER NOT NULL DEFAULT 0`},
		{"deleted", `ALTER TABLE users ADD COLUMN deleted INTEGER NOT NULL DEFAULT 0`},
	} {
		if !hasColumn("users", col.name) {
			if _, err := db.Exec(col.ddl); err != nil {
				return fmt.Errorf("migrate users.%s: %w", col.name, err)
			}
			log.Printf("migrate: users.%s 已补上", col.name)
		}
	}

	// 老数据修复：早期建的 agent 没有归属者（agent_owner=0），谁都看不见。
	// 统一归给最早的管理员，让它至少在管理者那里能出现、能改、能删。
	if res, err := db.Exec(`UPDATE users
		SET agent_owner = (SELECT id FROM users WHERE role='admin' ORDER BY id LIMIT 1)
		WHERE role='agent' AND agent_owner=0 AND deleted=0
		  AND EXISTS(SELECT 1 FROM users WHERE role='admin')`); err == nil {
		if n, _ := res.RowsAffected(); n > 0 {
			log.Printf("migrate: %d 个无主的 agent 归给了最早的管理员", n)
		}
	}

	// users.agent_token：给 agent 用户走 HTTP 接口用
	if !hasColumn("users", "agent_token") {
		if _, err := db.Exec(`ALTER TABLE users ADD COLUMN agent_token TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("migrate users.agent_token: %w", err)
		}
		log.Printf("migrate: users.agent_token 已补上")
	}

	// members.join_msg：中途被拉进群的人，看不到进群之前的聊天记录
	if !hasColumn("members", "join_msg") {
		if _, err := db.Exec(`ALTER TABLE members ADD COLUMN join_msg INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("migrate members.join_msg: %w", err)
		}
		log.Printf("migrate: members.join_msg 已补上")
	}

	// rooms.auto_route：群选项「自动应答」（没人 @ 时也让 AI 判断要不要接话），默认关
	if !hasColumn("rooms", "auto_route") {
		if _, err := db.Exec(`ALTER TABLE rooms ADD COLUMN auto_route INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("migrate rooms.auto_route: %w", err)
		}
		log.Printf("migrate: rooms.auto_route 已补上")
	}

	// 群设置扩展（照 tailchat 群组详情 + agentes-chat 频道详情）：
	// 群描述 / 仅群主可改设置 / 慢速模式 / 群管理员
	for _, c := range []struct{ table, col, ddl string }{
		{"rooms", "description", `ALTER TABLE rooms ADD COLUMN description TEXT NOT NULL DEFAULT ''`},
		{"rooms", "owner_only", `ALTER TABLE rooms ADD COLUMN owner_only INTEGER NOT NULL DEFAULT 0`},
		{"rooms", "slow_interval", `ALTER TABLE rooms ADD COLUMN slow_interval INTEGER NOT NULL DEFAULT 0`},
		{"rooms", "slow_max", `ALTER TABLE rooms ADD COLUMN slow_max INTEGER NOT NULL DEFAULT 0`},
		{"members", "is_admin", `ALTER TABLE members ADD COLUMN is_admin INTEGER NOT NULL DEFAULT 0`},
		{"cards", "expires_at", `ALTER TABLE cards ADD COLUMN expires_at INTEGER NOT NULL DEFAULT 0`},
		{"users", "agent_style", `ALTER TABLE users ADD COLUMN agent_style TEXT NOT NULL DEFAULT ''`},
		{"users", "agent_prompt", `ALTER TABLE users ADD COLUMN agent_prompt TEXT NOT NULL DEFAULT ''`},
	} {
		if !hasColumn(c.table, c.col) {
			if _, err := db.Exec(c.ddl); err != nil {
				return fmt.Errorf("migrate %s.%s: %w", c.table, c.col, err)
			}
			log.Printf("migrate: %s.%s 已补上", c.table, c.col)
		}
	}

	// users.moments_seen：动态的「看到哪了」（老库新列，默认 0 = 全部算新）
	if !hasColumn("users", "moments_seen") {
		if _, err := db.Exec(`ALTER TABLE users ADD COLUMN moments_seen INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("migrate users.moments_seen: %w", err)
		}
		log.Printf("migrate: users.moments_seen 已补上")
	}

	// 保证系统里至少有一个管理员：一个都没有就把最早注册的真人用户提上来。
	// 注意只挑 role='user' 的：agent 账号不能被提成管理员（否则建完 agent 重启就把 AI 提权了）
	var admins int
	if err := db.QueryRow(`SELECT COUNT(*) FROM users WHERE role='admin'`).Scan(&admins); err == nil && admins == 0 {
		var first int64
		if err := db.QueryRow(`SELECT id FROM users WHERE role='user' ORDER BY id LIMIT 1`).Scan(&first); err == nil {
			if _, err := db.Exec(`UPDATE users SET role='admin' WHERE id=?`, first); err == nil {
				log.Printf("migrate: 没有管理员，已把最早的用户 id=%d 提为管理员", first)
			}
		}
	}
	return nil
}

func hasColumn(table, col string) bool {
	rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var dflt any
		if rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk) != nil {
			return false
		}
		if name == col {
			return true
		}
	}
	return false
}

// ---- 好友 ----

func pairAB(x, y int64) (int64, int64) {
	if x < y {
		return x, y
	}
	return y, x
}

// friendState 返回 "accepted" / "pending" / ""（没关系），以及谁发起的
func friendState(x, y int64) (string, int64) {
	a, b := pairAB(x, y)
	var st string
	var by int64
	if err := db.QueryRow(`SELECT status,req_by FROM friends WHERE a_id=? AND b_id=?`, a, b).
		Scan(&st, &by); err != nil {
		return "", 0
	}
	return st, by
}

func areFriends(x, y int64) bool {
	st, _ := friendState(x, y)
	return st == "accepted"
}

// myFriendRows 返回 {对方id: friend|in|out}
func myFriendRows(me int64) map[int64]string {
	out := map[int64]string{}
	rows, err := db.Query(`SELECT a_id,b_id,status,req_by FROM friends WHERE a_id=? OR b_id=?`, me, me)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var a, b, by int64
		var st string
		if rows.Scan(&a, &b, &st, &by) != nil {
			continue
		}
		other := a
		if other == me {
			other = b
		}
		switch {
		case st == "accepted":
			out[other] = "friend"
		case by == me:
			out[other] = "out" // 我申请了，等对方同意
		default:
			out[other] = "in" // 对方申请了我，等我处理
		}
	}
	return out
}

// requestFriend 发好友申请；如果对方已经申请过我，直接成为好友
func requestFriend(from, to int64) (string, error) {
	if from == to {
		return "", errors.New("不能加自己")
	}
	st, by := friendState(from, to)
	switch st {
	case "accepted":
		return "accepted", nil
	case "pending":
		if by == to {
			if err := acceptFriend(from, to); err != nil {
				return "", err
			}
			return "accepted", nil
		}
		return "pending", nil
	}
	a, b := pairAB(from, to)
	_, err := db.Exec(`INSERT INTO friends(a_id,b_id,status,req_by,created_at) VALUES(?,?,'pending',?,?)`,
		a, b, from, now())
	return "pending", err
}

func acceptFriend(me, other int64) error {
	a, b := pairAB(me, other)
	// req_by 必须是对方：只能接受"别人申请我的"。
	// 缺这个条件的话，发起申请的 A 自己调 accept 就能把 B 拖成好友（B 从没同意过）。
	res, err := db.Exec(`UPDATE friends SET status='accepted' WHERE a_id=? AND b_id=? AND status='pending' AND req_by=?`, a, b, other)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errNotFound
	}
	return nil
}

// 拒绝/删除都只是删掉这条关系
func dropFriend(me, other int64) error {
	a, b := pairAB(me, other)
	_, err := db.Exec(`DELETE FROM friends WHERE a_id=? AND b_id=?`, a, b)
	return err
}

func listFriends(me int64) ([]User, error) {
	rows, err := db.Query(`SELECT u.id,u.username,u.nickname,u.avatar,u.role
		FROM friends f JOIN users u
		  ON u.id = CASE WHEN f.a_id=? THEN f.b_id ELSE f.a_id END
		WHERE f.status='accepted' AND (f.a_id=? OR f.b_id=?)
		ORDER BY u.nickname`, me, me, me)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.ID, &u.Username, &u.Nickname, &u.Avatar, &u.Role); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// listFriendRequests 别人申请加我、还没处理
func listFriendRequests(me int64) ([]User, error) {
	rows, err := db.Query(`SELECT u.id,u.username,u.nickname,u.avatar,u.role
		FROM friends f JOIN users u ON u.id=f.req_by
		WHERE f.status='pending' AND f.req_by<>? AND (f.a_id=? OR f.b_id=?)
		ORDER BY f.created_at DESC`, me, me, me)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.ID, &u.Username, &u.Nickname, &u.Avatar, &u.Role); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// canContact 是"能不能主动找这个人"的统一规则：
//   - agent 自己不能主动找人（只能在已经进去的房间里说话）
//   - 管理员：随便找谁（包括别人的 AI）
//   - 对方是 agent：只有归属者能找它；除非它被设成 public
//   - 其他情况：必须是好友
func canContact(me *User, peer *User) bool {
	if me == nil || peer == nil {
		return false
	}
	if me.IsAgent() {
		return false
	}
	if me.IsAdmin() {
		return true
	}
	if peer.IsAgent() {
		return peer.AgentOwner == me.ID || peer.AgentPublic == 1
	}
	return areFriends(me.ID, peer.ID)
}

// 兼容旧名字
func canDM(me *User, peer *User) bool { return canContact(me, peer) }

// ---- agent ----

func userByAgentToken(tok string) (*User, error) {
	if tok == "" {
		return nil, errNotFound
	}
	u := &User{}
	err := db.QueryRow(`SELECT id,username,nickname,avatar,role,agent_token,agent_owner,agent_public
		FROM users WHERE agent_token=? AND role='agent' AND deleted=0`, tok).
		Scan(&u.ID, &u.Username, &u.Nickname, &u.Avatar, &u.Role, &u.AgentToken,
			&u.AgentOwner, &u.AgentPublic)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNotFound
	}
	return u, err
}

// createAgent 建一个 agent 账号，返回 token（接口用）。owner 为归属者，只有他能看到和使用。
func createAgent(owner int64, nickname string) (*User, string, error) {
	var n int
	_ = db.QueryRow(`SELECT COUNT(*) FROM users WHERE role='agent' AND deleted=0`).Scan(&n)
	username := ""
	for i := 1; i <= 200; i++ {
		cand := "ai" + itoa(int64(n+i))
		if _, _, err := userAuthByName(cand); err != nil {
			username = cand
			break
		}
	}
	if username == "" {
		return nil, "", errors.New("找不到可用的 agent 用户名")
	}
	tok := randomToken()
	// 密码留空：agent 不能用账号密码登录网页，只能用 token 调接口
	res, err := db.Exec(`INSERT INTO users(username,nickname,pwd,avatar,role,agent_token,agent_owner,agent_public,created_at)
		VALUES(?,?,?,'','agent',?,?,0,?)`, username, nickname, "", tok, owner, now())
	if err != nil {
		return nil, "", err
	}
	id, _ := res.LastInsertId()
	return &User{ID: id, Username: username, Nickname: nickname, Role: "agent",
		AgentToken: tok, AgentOwner: owner}, tok, nil
}

// createAgentTx 事务里建一个 agent（导入 AI 包用：用户名扫描、插入、设定写入同一个事务，
// 中途失败整体回滚，也不会和并发导入抢到同一个用户名）。事务里必须只用 tx.*，不能碰 db.*（SetMaxOpenConns(1)）。
func createAgentTx(tx *sql.Tx, owner int64, nickname string) (*User, string, error) {
	var n int
	_ = tx.QueryRow(`SELECT COUNT(*) FROM users WHERE role='agent' AND deleted=0`).Scan(&n)
	username := ""
	for i := 1; i <= 200; i++ {
		cand := "ai" + itoa(int64(n+i))
		var c int
		_ = tx.QueryRow(`SELECT COUNT(*) FROM users WHERE username=?`, cand).Scan(&c)
		if c == 0 {
			username = cand
			break
		}
	}
	if username == "" {
		return nil, "", errors.New("找不到可用的 agent 用户名")
	}
	tok := randomToken()
	res, err := tx.Exec(`INSERT INTO users(username,nickname,pwd,avatar,role,agent_token,agent_owner,agent_public,created_at)
		VALUES(?,?,?,'','agent',?,?,0,?)`, username, nickname, "", tok, owner, now())
	if err != nil {
		return nil, "", err
	}
	id, _ := res.LastInsertId()
	return &User{ID: id, Username: username, Nickname: nickname, Role: "agent",
		AgentToken: tok, AgentOwner: owner}, tok, nil
}

// myAgents 我建的 AI（软删除的不算）
func myAgents(owner int64) ([]User, error) {
	rows, err := db.Query(`SELECT id,username,nickname,avatar,role,agent_token,agent_owner,agent_public,agent_prompt,created_at
		FROM users WHERE role='agent' AND deleted=0 AND agent_owner=? ORDER BY id`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		var u User
		var created int64
		if err := rows.Scan(&u.ID, &u.Username, &u.Nickname, &u.Avatar, &u.Role,
			&u.AgentToken, &u.AgentOwner, &u.AgentPublic, &u.AgentPrompt, &created); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// agentPromptOf 一个 AI 的设定（人设提示词）；不是 agent 或没设就是空串
func agentPromptOf(agentID int64) string {
	var p string
	_ = db.QueryRow(`SELECT COALESCE(agent_prompt,'') FROM users WHERE id=? AND role='agent'`, agentID).Scan(&p)
	return strings.TrimSpace(p)
}

// ownsAgent 校验这个 agent 是不是我建的
func ownsAgent(me, agentID int64) (*User, error) {
	ag, err := userByID(agentID)
	if err != nil || !ag.IsAgent() || ag.AgentOwner != me || ag.Deleted != 0 {
		return nil, errNotFound
	}
	return ag, nil
}

func renameAgent(me, agentID int64, nickname string) error {
	if _, err := ownsAgent(me, agentID); err != nil {
		return err
	}
	_, err := db.Exec(`UPDATE users SET nickname=? WHERE id=?`, nickname, agentID)
	return err
}

// deleteAgent 软删除：从所有列表消失、token 失效、退出所有房间，但历史消息保留
func deleteAgent(me, agentID int64) error {
	if _, err := ownsAgent(me, agentID); err != nil {
		return err
	}
	if _, err := db.Exec(`UPDATE users SET deleted=1, agent_token='' WHERE id=?`, agentID); err != nil {
		return err
	}
	_, _ = db.Exec(`DELETE FROM members WHERE user_id=?`, agentID)
	_, _ = db.Exec(`DELETE FROM friends WHERE a_id=? OR b_id=?`, agentID, agentID)
	return nil
}

// regenerateAgentToken 换一个 token（旧 token 立刻失效）
func regenerateAgentToken(me, userID int64) (string, error) {
	if _, err := ownsAgent(me, userID); err != nil {
		return "", err
	}
	tok := randomToken()
	res, err := db.Exec(`UPDATE users SET agent_token=? WHERE id=? AND role='agent'`, tok, userID)
	if err != nil {
		return "", err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return "", errNotFound
	}
	return tok, nil
}

func listAgents() ([]User, error) {
	rows, err := db.Query(`SELECT id,username,nickname,avatar,role,agent_token FROM users
		WHERE role='agent' ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.ID, &u.Username, &u.Nickname, &u.Avatar, &u.Role, &u.AgentToken); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// agentFeed 是给 agent 的消息流：只含它所在房间、进群之后、没撤回的消息
type agentMsg struct {
	ID       int64  `json:"id"`
	Room     int64  `json:"room"`
	RoomName string `json:"room_name"`
	RoomKind string `json:"room_kind"`
	User     int64  `json:"user"`
	Nick     string `json:"nick"`
	Role     string `json:"role"`
	Kind     string `json:"kind"`
	Body     string `json:"body"`
	Ts       int64  `json:"ts"`
	Mine     bool   `json:"mine"`
	ReplyTo  int64  `json:"reply_to"` // 引用的是哪条（卡片按钮点击会带）
	Origin   string `json:"origin"`   // app | agent | card | system（见 Message.Origin）
	// 从 meta 里摘出来的两个标记（给 bridge / context 用）
	ReadOutside bool   `json:"read_outside,omitempty"` // 这条是读过外网的 AI 说的
	ViaAgent    string `json:"via_agent,omitempty"`    // 被哪个 agent @ 来的
	Meta        string `json:"-"`                      // 原始 meta JSON，只用来解析上面两个
}

// parseAgentMeta 从 messages.meta 里取 read_outside / via_agent 两个布尔/字符串标记。
// read_outside 兼容 true / 1 / "1" 三种写法（bridge 发的可能是 1）。
func parseAgentMeta(raw string) (readOutside bool, via string) {
	if raw == "" {
		return
	}
	var mm map[string]any
	if json.Unmarshal([]byte(raw), &mm) != nil {
		return
	}
	switch v := mm["read_outside"].(type) {
	case bool:
		readOutside = v
	case float64:
		readOutside = v == 1
	case string:
		readOutside = v == "1" || v == "true"
	}
	if s, ok := mm["via_agent"].(string); ok {
		via = s
	}
	return
}

func agentFeed(userID, after int64, limit int) ([]agentMsg, int64) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	rows, err := db.Query(`SELECT m.id,m.room_id,COALESCE(r.name,''),r.kind,m.user_id,
		COALESCE(u.nickname,''),COALESCE(u.role,'user'),m.kind,m.body,m.created_at,m.reply_to,m.origin,m.meta
		FROM messages m
		JOIN rooms r ON r.id=m.room_id
		JOIN members mem ON mem.room_id=m.room_id AND mem.user_id=?
		JOIN users u ON u.id=m.user_id
		WHERE m.id>? AND m.id>mem.join_msg AND m.revoked=0 AND m.thread_root=0
		  AND m.meta NOT LIKE '%"trace":%'
		ORDER BY m.id ASC LIMIT ?`, userID, after, limit)
	if err != nil {
		return nil, after
	}
	defer rows.Close()
	out := []agentMsg{}
	maxID := after
	for rows.Next() {
		var a agentMsg
		if rows.Scan(&a.ID, &a.Room, &a.RoomName, &a.RoomKind, &a.User, &a.Nick,
			&a.Role, &a.Kind, &a.Body, &a.Ts, &a.ReplyTo, &a.Origin, &a.Meta) != nil {
			continue
		}
		a.Mine = a.User == userID
		a.ReadOutside, a.ViaAgent = parseAgentMeta(a.Meta)
		if a.ID > maxID {
			maxID = a.ID
		}
		out = append(out, a)
	}
	return out, maxID
}

// recentMessages 取某房间最近 n 条文本消息，按时间正序返回。
// 和 agentFeed 的区别：那个是「游标之后的新消息」，这个是「进来之前的旧消息」，
// 给 agent 补上下文用（它看不到入群前的聊天，得靠这个）。
//
// afterID 是成员加入时的 join_msg 边界：**必须带上**，否则新拉进群的 AI 能读到
// 它入群之前别人聊的内容 —— 普通用户受 join_msg 限制、AI 不受，就是越权（渗透测试
// 在 0.41 上报的中危）。传 0 表示不限制，只给"从最初就在群里"的人用。
func recentMessages(roomID int64, n int, afterID int64) []agentMsg {
	if n <= 0 || n > 50 {
		n = 15
	}
	rows, err := db.Query(`SELECT m.id,m.room_id,COALESCE(r.name,''),r.kind,m.user_id,
		COALESCE(u.nickname,''),COALESCE(u.role,'user'),m.kind,m.body,m.created_at,m.reply_to,m.origin,m.meta
		FROM messages m
		JOIN rooms r ON r.id=m.room_id
		JOIN users u ON u.id=m.user_id
		WHERE m.room_id=? AND m.kind IN ('text','voice') AND m.revoked=0 AND m.thread_root=0 AND m.id>?
		  AND m.meta NOT LIKE '%"trace":%'
		ORDER BY m.id DESC LIMIT ?`, roomID, afterID, n)
	if err != nil {
		return nil
	}
	defer rows.Close()
	tmp := []agentMsg{}
	for rows.Next() {
		var a agentMsg
		if rows.Scan(&a.ID, &a.Room, &a.RoomName, &a.RoomKind, &a.User, &a.Nick,
			&a.Role, &a.Kind, &a.Body, &a.Ts, &a.ReplyTo, &a.Origin, &a.Meta) != nil {
			continue
		}
		a.ReadOutside, a.ViaAgent = parseAgentMeta(a.Meta)
		tmp = append(tmp, a)
	}
	out := make([]agentMsg, 0, len(tmp))
	for i := len(tmp) - 1; i >= 0; i-- { // 翻成正序：旧的在前
		out = append(out, tmp[i])
	}
	return out
}

// backupDB 不停服热备份：VACUUM INTO 生成一个完整、已合并 WAL 的单文件库
func backupDB(dst string) error {
	if _, err := os.Stat(dst); err == nil {
		return fmt.Errorf("目标已存在，换个文件名: %s", dst)
	}
	_, err := db.Exec(`VACUUM INTO ?`, dst)
	return err
}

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
	if err = migrate(); err != nil {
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
	return &User{ID: id, Username: username, Nickname: nickname, Role: "user"}, nil
}

func userByID(id int64) (*User, error) {
	u := &User{}
	err := db.QueryRow(`SELECT id,username,nickname,avatar,role,agent_owner,agent_public,deleted
		FROM users WHERE id=?`, id).
		Scan(&u.ID, &u.Username, &u.Nickname, &u.Avatar, &u.Role,
			&u.AgentOwner, &u.AgentPublic, &u.Deleted)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNotFound
	}
	return u, err
}

func userAuthByName(username string) (*User, string, error) {
	u := &User{}
	var pwd string
	err := db.QueryRow(`SELECT id,username,nickname,avatar,role,pwd FROM users WHERE username=?`, username).
		Scan(&u.ID, &u.Username, &u.Nickname, &u.Avatar, &u.Role, &pwd)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", errNotFound
	}
	return u, pwd, err
}

func allUsers() ([]User, error) {
	rows, err := db.Query(`SELECT id,username,nickname,avatar,role,agent_owner,agent_public
		FROM users WHERE deleted=0 ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.ID, &u.Username, &u.Nickname, &u.Avatar, &u.Role,
			&u.AgentOwner, &u.AgentPublic); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// agentStyleOf 用户的 AI 回复风格：'' = simple（默认）；technical = 要技术化的回答。
func agentStyleOf(userID int64) string {
	var v string
	_ = db.QueryRow(`SELECT agent_style FROM users WHERE id=?`, userID).Scan(&v)
	if v == "technical" {
		return "technical"
	}
	return "simple"
}

// technicalMembers 房间里选择了「技术化回答」的真人成员昵称（prompt_hint 用）
func technicalMembers(roomID int64) []string {
	rows, err := db.Query(`SELECT u.nickname FROM members m JOIN users u ON u.id=m.user_id
		WHERE m.room_id=? AND u.role<>'agent' AND u.deleted=0 AND u.agent_style='technical' ORDER BY u.id`, roomID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var n string
		if rows.Scan(&n) == nil && n != "" {
			out = append(out, n)
		}
	}
	return out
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
	err := db.QueryRow(`SELECT u.id,u.username,u.nickname,u.avatar,u.role FROM sessions s
		JOIN users u ON u.id=s.user_id WHERE s.token=? AND s.last_seen >= ?`, token, now()-sessionTTL).
		Scan(&u.ID, &u.Username, &u.Nickname, &u.Avatar, &u.Role)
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

// addRoomMembers 把一批人加进群（已在群里的自动跳过）。
// 新成员的 join_msg 设为房间当前最大 id：进群前的聊天记录他们看不到。
func addRoomMembers(roomID int64, ids []int64) ([]int64, error) {
	var cur int64
	_ = db.QueryRow(`SELECT COALESCE(MAX(id),0) FROM messages WHERE room_id=?`, roomID).Scan(&cur)
	added := []int64{}
	for _, id := range ids {
		res, err := db.Exec(`INSERT OR IGNORE INTO members(room_id,user_id,last_read,join_msg) VALUES(?,?,?,?)`,
			roomID, id, cur, cur)
		if err != nil {
			return added, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			added = append(added, id)
		}
	}
	return added, nil
}

func isMember(roomID, userID int64) bool {
	var n int
	_ = db.QueryRow(`SELECT COUNT(*) FROM members WHERE room_id=? AND user_id=?`, roomID, userID).Scan(&n)
	return n > 0
}

func roomMembers(roomID int64) ([]User, error) {
	rows, err := db.Query(`SELECT u.id,u.username,u.nickname,u.avatar,u.role FROM members m
		JOIN users u ON u.id=m.user_id WHERE m.room_id=? AND u.deleted=0 ORDER BY u.id`, roomID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.ID, &u.Username, &u.Nickname, &u.Avatar, &u.Role); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// roomMemberIDs 返回房间成员；查询失败必须把错误传出去，
// 调用方不能把"查不到"当成"发给所有人"。
type roomInfo struct {
	ID        int64
	Name      string
	Kind      string
	Owner     int64
	OwnerOnly bool // 群选项：仅群主可改设置
	AutoRoute bool
}

func roomByID(id int64) (*roomInfo, error) {
	r := &roomInfo{}
	var oo, ar int
	err := db.QueryRow(`SELECT id,name,kind,owner,owner_only,auto_route FROM rooms WHERE id=?`, id).
		Scan(&r.ID, &r.Name, &r.Kind, &r.Owner, &oo, &ar)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	r.OwnerOnly = oo != 0
	r.AutoRoute = ar != 0
	return r, nil
}

// isRoomAdmin：是不是这个群的「群管理员」（群主记在 rooms.owner，不在 members.is_admin）
func isRoomAdmin(roomID, userID int64) bool {
	var n int
	_ = db.QueryRow(`SELECT COUNT(*) FROM members WHERE room_id=? AND user_id=? AND is_admin=1`, roomID, userID).Scan(&n)
	return n > 0
}

// roomAdmins：群管理员列表（不含群主）
func roomAdmins(roomID int64) []int64 {
	rows, err := db.Query(`SELECT user_id FROM members WHERE room_id=? AND is_admin=1 ORDER BY user_id`, roomID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := []int64{}
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			out = append(out, id)
		}
	}
	return out
}

// canEditRoom：能不能改这个群的设置（群名/群描述/群选项）。
// 站管理员和群主永远可以；群管理员只有在没开「仅群主可改设置」时可以。
func canEditRoom(rm *roomInfo, u *User) bool {
	if u == nil || rm == nil {
		return false
	}
	if u.IsAdmin() || rm.Owner == u.ID {
		return true
	}
	if rm.OwnerOnly {
		return false
	}
	return isRoomAdmin(rm.ID, u.ID)
}

// canManageMember：u 能不能把 target 移出群 / 设成管理员之类。
// 站管理员不限；群主可管除自己外所有人；群管理员只能管普通成员（动不了群主和其他管理员）。
func canManageMember(rm *roomInfo, u *User, targetID int64) bool {
	if u == nil || rm == nil || targetID == u.ID {
		return false
	}
	if u.IsAdmin() || rm.Owner == u.ID {
		return targetID != rm.Owner
	}
	if isRoomAdmin(rm.ID, u.ID) {
		return targetID != rm.Owner && !isRoomAdmin(rm.ID, targetID)
	}
	return false
}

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
	q := `SELECT r.id, r.name, r.kind, r.owner, r.auto_route, r.description, r.owner_only, r.slow_interval, r.slow_max,
	  COALESCE((SELECT CASE WHEN m.revoked<>0 THEN '消息已撤回' WHEN m.kind='voice' THEN '[语音]' ELSE m.body END FROM messages m WHERE m.room_id=r.id AND m.id>mem.join_msg AND m.thread_root=0 ORDER BY m.id DESC LIMIT 1),'') AS last_body,
	  COALESCE((SELECT m.file_name FROM messages m WHERE m.room_id=r.id AND m.id>mem.join_msg AND m.thread_root=0 ORDER BY m.id DESC LIMIT 1),'') AS last_file,
	  COALESCE((SELECT m.kind  FROM messages m WHERE m.room_id=r.id AND m.id>mem.join_msg AND m.thread_root=0 ORDER BY m.id DESC LIMIT 1),'') AS last_kind,
	  COALESCE((SELECT m.created_at FROM messages m WHERE m.room_id=r.id AND m.id>mem.join_msg AND m.thread_root=0 ORDER BY m.id DESC LIMIT 1),0) AS last_ts,
	  (SELECT COUNT(*) FROM messages m WHERE m.room_id=r.id AND m.id > mem.last_read AND m.id > mem.join_msg AND m.user_id<>? AND m.thread_root=0) AS unread
	FROM rooms r JOIN members mem ON mem.room_id=r.id AND mem.user_id=?
	WHERE mem.hidden=0
	ORDER BY last_ts DESC, r.id DESC`
	rows, err := db.Query(q, userID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Room{}
	for rows.Next() {
		var r Room
		var autoRoute, ownerOnly int
		if err := rows.Scan(&r.ID, &r.Name, &r.Kind, &r.Owner, &autoRoute, &r.Description, &ownerOnly,
			&r.SlowInterval, &r.SlowMax, &r.LastBody, &r.LastFile,
			&r.LastKind, &r.LastTs, &r.Unread); err != nil {
			return nil, err
		}
		r.AutoRoute = autoRoute != 0
		r.OwnerOnly = ownerOnly != 0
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
		if adm := roomAdmins(out[i].ID); len(adm) > 0 {
			out[i].Admins = adm
		}
	}
	return out, nil
}

// hideRoom 相当于微信的"删除聊天"：
// 从我的列表里藏起来，并把旧消息划到视线之外（join_msg 推到最新）。
// 这个房间再收到新消息时会自动冒回来（unhideRoom）。
func hideRoom(roomID, userID int64) error {
	var cur int64
	_ = db.QueryRow(`SELECT COALESCE(MAX(id),0) FROM messages WHERE room_id=?`, roomID).Scan(&cur)
	_, err := db.Exec(`UPDATE members SET hidden=1, join_msg=?, last_read=?, pinned=0, pinned_at=0
		WHERE room_id=? AND user_id=?`, cur, cur, roomID, userID)
	return err
}

// unhideRoom 有新消息了：把藏起来的成员重新放回列表
func unhideRoom(roomID int64) {
	_, _ = db.Exec(`UPDATE members SET hidden=0 WHERE room_id=? AND hidden=1`, roomID)
}

func markRead(roomID, userID, lastID int64) {
	_, _ = db.Exec(`UPDATE members SET last_read=? WHERE room_id=? AND user_id=? AND last_read<?`,
		lastID, roomID, userID, lastID)
}

// ---- 消息 ----

func insertMessageFull(roomID, userID int64, kind, body, fileName string, fileSize int64, replyTo int64) (*Message, error) {
	ts := now()
	res, err := db.Exec(`INSERT INTO messages(room_id,user_id,kind,body,file_name,file_size,created_at,reply_to)
		VALUES(?,?,?,?,?,?,?,?)`, roomID, userID, kind, body, fileName, fileSize, ts, replyTo)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return &Message{ID: id, Room: roomID, User: userID, Kind: kind, Body: body,
		FileName: fileName, FileSize: fileSize, Ts: ts, ReplyTo: replyTo, Origin: "app"}, nil
}

func insertMessage(roomID, userID int64, kind, body string, replyTo int64) (*Message, error) {
	return insertMessageMeta(roomID, userID, kind, body, replyTo, "", "app")
}

// insertMessageMeta 带结构化 meta 的消息（选择卡/审批卡）。meta 传空串等价于普通消息。
// origin 由调用方给：agent 接口传 "agent"，点卡片的回复传 "card"，服务端生成的传 "system"。
func insertMessageMeta(roomID, userID int64, kind, body string, replyTo int64, meta, origin string) (*Message, error) {
	ts := now()
	res, err := db.Exec(`INSERT INTO messages(room_id,user_id,kind,body,created_at,reply_to,meta,origin) VALUES(?,?,?,?,?,?,?,?)`,
		roomID, userID, kind, body, ts, replyTo, meta, origin)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return messageByID(id)
}

func messageByID(id int64) (*Message, error) {
	rows, err := db.Query(msgSelect+`WHERE m.id=?`, 0, id)
	if err != nil {
		return nil, err
	}
	ms, err := scanMessages(rows)
	if err != nil {
		return nil, err
	}
	if len(ms) == 0 {
		return nil, errNotFound
	}
	return &ms[0], nil
}

// messageOwner 返回消息的作者和房间，用于校验"只能动自己的消息"
func messageOwner(msgID int64) (owner, room int64, kind string, revoked int, err error) {
	err = db.QueryRow(`SELECT user_id,room_id,kind,revoked FROM messages WHERE id=?`, msgID).
		Scan(&owner, &room, &kind, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		err = errNotFound
	}
	return
}

// editMessage 只能改自己的、未被撤回的文本消息
func editMessage(msgID, userID int64, body string) (*Message, error) {
	res, err := db.Exec(`UPDATE messages SET body=?, edited_at=?
		WHERE id=? AND user_id=? AND revoked=0 AND kind='text'`, body, now(), msgID, userID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, errNotFound
	}
	return messageByID(msgID)
}

// revokeMessage 撤回：标记 + 清空正文（撤回后正文不该还能被读到）
func revokeMessage(msgID, userID int64) (*Message, error) {
	res, err := db.Exec(`UPDATE messages SET revoked=1, revoked_at=?, body=''
		WHERE id=? AND user_id=? AND revoked=0`, now(), msgID, userID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, errNotFound
	}
	return messageByID(msgID)
}

// likeEscape 把用户输入里的 % _ \ 转义，避免 LIKE 变成通配
func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// searchMessages 只搜自己所在房间、未被撤回的消息
func searchMessages(userID int64, q string, roomID int64, limit int) ([]SearchHit, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	sqlStr := `SELECT m.id,m.room_id,COALESCE(r.name,''),r.kind,m.user_id,COALESCE(u.nickname,''),
		m.body,m.created_at,m.kind
		FROM messages m
		JOIN rooms r ON r.id=m.room_id
		JOIN members mem ON mem.room_id=m.room_id AND mem.user_id=?
		JOIN users u ON u.id=m.user_id
		WHERE m.revoked=0 AND m.kind='text' AND m.id > mem.join_msg AND m.body LIKE ? ESCAPE '\'`
	args := []any{userID, "%" + likeEscape(q) + "%"}
	if roomID > 0 {
		sqlStr += ` AND m.room_id=?`
		args = append(args, roomID)
	}
	sqlStr += ` ORDER BY m.id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := db.Query(sqlStr, args...)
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

const msgSelect = `SELECT m.id,m.room_id,m.user_id,m.kind,m.body,m.file_name,m.file_size,m.created_at,
m.revoked,m.revoked_at,m.edited_at,m.reply_to,m.file_expired,m.meta,m.origin,
u.nickname,u.avatar,
	COALESCE(rq.body,''),COALESCE(rqu.nickname,''),COALESCE(rq.kind,''),COALESCE(rq.revoked,0),
	m.thread_root,
	(SELECT COUNT(*) FROM messages t WHERE t.thread_root=m.id AND t.revoked=0)
	FROM messages m JOIN users u ON u.id=m.user_id
	LEFT JOIN messages rq ON rq.id=m.reply_to AND rq.id>?
	LEFT JOIN users rqu ON rqu.id=rq.user_id `

func scanMessages(rows *sql.Rows) ([]Message, error) {
	defer rows.Close()
	out := []Message{}
	for rows.Next() {
		var m Message
		if err := rows.Scan(&m.ID, &m.Room, &m.User, &m.Kind, &m.Body, &m.FileName, &m.FileSize, &m.Ts,
			&m.Revoked, &m.RevokedAt, &m.EditedAt, &m.ReplyTo, &m.FileExpired, &m.Meta, &m.Origin,
			&m.Nick, &m.Avatar, &m.ReplyBody, &m.ReplyNick, &m.ReplyKind, &m.ReplyGone,
			&m.ThreadRoot, &m.ThreadCount); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// joinMsg 返回这个人在这个房间"进群时"的消息 id（0 = 从最初就在，能看全部）
func joinMsg(roomID, userID int64) int64 {
	var id int64
	_ = db.QueryRow(`SELECT join_msg FROM members WHERE room_id=? AND user_id=?`, roomID, userID).Scan(&id)
	return id
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func latestMessages(roomID, userID int64, before int64, limit int) ([]Message, error) {
	jm := joinMsg(roomID, userID)
	if before <= 0 {
		rows, err := db.Query(msgSelect+`WHERE m.room_id=? AND m.id>? AND m.thread_root=0 ORDER BY m.id DESC LIMIT ?`, jm, roomID, jm, limit)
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
	rows, err := db.Query(msgSelect+`WHERE m.room_id=? AND m.id<? AND m.id>? AND m.thread_root=0 ORDER BY m.id DESC LIMIT ?`, jm, roomID, before, jm, limit)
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

func messagesAfter(roomID, userID int64, after int64) ([]Message, error) {
	jm := joinMsg(roomID, userID)
	after = maxInt64(after, jm)
	rows, err := db.Query(msgSelect+`WHERE m.room_id=? AND m.id>? AND m.thread_root=0 ORDER BY m.id ASC LIMIT 200`, jm, roomID, after)
	if err != nil {
		return nil, err
	}
	return scanMessages(rows)
}

func lastMessageOf(roomID int64) (*Message, error) {
	rows, err := db.Query(msgSelect+`WHERE m.room_id=? ORDER BY m.id DESC LIMIT 1`, 0, roomID)
	if err != nil {
		return nil, err
	}
	ms, err := scanMessages(rows)
	if err != nil || len(ms) == 0 {
		return nil, err
	}
	return &ms[0], nil
}
