package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// ---- 用户列表（带在线状态） ----

func handleUsers(w http.ResponseWriter, r *http.Request, u *User) {
	users, err := allUsers()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	// 给每个人带上"我和他什么关系"：friend 已经是好友 / in 他申请了我 / out 我申请了他 / 空 没关系
	rel := myFriendRows(u.ID)
	type item struct {
		User
		Rel     string `json:"rel"`
		CanChat bool   `json:"can_chat"` // 我能不能直接开聊
		IsAdmin bool   `json:"is_admin"`
	}
	out := make([]item, 0, len(users))
	for _, x := range users {
		if x.ID == u.ID {
			continue
		}
		// AI 不进"其他人"列表：我自己的在 /api/agents 里单独一块，
		// 别人的私有 AI 我根本看不到（默认就是私有的）
		if x.IsAgent() {
			continue
		}
		it := item{User: x, Rel: rel[x.ID], CanChat: canDM(u, &x), IsAdmin: x.IsAdmin()}
		out = append(out, it)
	}
	writeJSON(w, 200, map[string]any{
		"users": out, "online": hub.onlineUsers(), "me_admin": u.IsAdmin(),
	})
}

// ---- 好友 ----

func handleFriends(w http.ResponseWriter, r *http.Request, u *User) {
	friends, err := listFriends(u.ID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	reqs, err := listFriendRequests(u.ID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"friends": friends, "requests": reqs, "admin": u.IsAdmin()})
}

func friendTarget(w http.ResponseWriter, r *http.Request, u *User) (*User, bool) {
	var req struct {
		UserID int64 `json:"user_id"`
	}
	if err := readJSON(r, &req); err != nil || req.UserID <= 0 {
		writeErr(w, 400, "参数错误")
		return nil, false
	}
	if req.UserID == u.ID {
		writeErr(w, 400, "不能加自己")
		return nil, false
	}
	peer, err := userByID(req.UserID)
	if err != nil {
		writeErr(w, 404, "用户不存在")
		return nil, false
	}
	return peer, true
}

func handleFriendRequest(w http.ResponseWriter, r *http.Request, u *User) {
	peer, ok := friendTarget(w, r, u)
	if !ok {
		return
	}
	st, err := requestFriend(u.ID, peer.ID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if b, e := json.Marshal(map[string]any{"t": "friends_changed"}); e == nil {
		hub.pushTo([]int64{peer.ID}, b)
		if st == "accepted" {
			hub.pushTo([]int64{u.ID}, b)
		}
	}
	writeJSON(w, 200, map[string]any{"status": st})
}

func handleFriendAccept(w http.ResponseWriter, r *http.Request, u *User) {
	peer, ok := friendTarget(w, r, u)
	if !ok {
		return
	}
	if err := acceptFriend(u.ID, peer.ID); err != nil {
		writeErr(w, 404, "没有待处理的申请")
		return
	}
	if b, e := json.Marshal(map[string]any{"t": "friends_changed"}); e == nil {
		hub.pushTo([]int64{u.ID, peer.ID}, b)
	}
	writeJSON(w, 200, map[string]any{"status": "accepted"})
}

func handleFriendReject(w http.ResponseWriter, r *http.Request, u *User) {
	peer, ok := friendTarget(w, r, u)
	if !ok {
		return
	}
	// 只能拒绝"别人申请我的"，不能拿这个接口删好友
	st, by := friendState(u.ID, peer.ID)
	if st != "pending" || by == u.ID {
		writeErr(w, 404, "没有待处理的申请")
		return
	}
	_ = dropFriend(u.ID, peer.ID)
	if b, e := json.Marshal(map[string]any{"t": "friends_changed"}); e == nil {
		hub.pushTo([]int64{peer.ID}, b)
	}
	writeJSON(w, 200, map[string]any{"status": "rejected"})
}

func handleFriendRemove(w http.ResponseWriter, r *http.Request, u *User) {
	peer, ok := friendTarget(w, r, u)
	if !ok {
		return
	}
	_ = dropFriend(u.ID, peer.ID)
	if b, e := json.Marshal(map[string]any{"t": "friends_changed"}); e == nil {
		hub.pushTo([]int64{peer.ID}, b)
	}
	writeJSON(w, 200, map[string]any{"status": "removed"})
}

// ---- 房间 ----

func handleRooms(w http.ResponseWriter, r *http.Request, u *User) {
	rooms, err := userRooms(u.ID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"rooms": rooms})
}

func handleDMRoom(w http.ResponseWriter, r *http.Request, u *User) {
	var req struct {
		UserID int64 `json:"user_id"`
	}
	if err := readJSON(r, &req); err != nil || req.UserID == 0 || req.UserID == u.ID {
		writeErr(w, 400, "参数错误")
		return
	}
	peer, err := userByID(req.UserID)
	if err != nil {
		writeErr(w, 404, "用户不存在")
		return
	}
	// AI 不能主动找人：只有人来找它，它在房间里回话
	if u.IsAgent() {
		writeErr(w, 403, "AI 不能主动发起私聊")
		return
	}
	key := dmRoomKey(u.ID, peer.ID)
	if id, err := findRoomByDMKey(key); err == nil {
		// 已存在：确保我在成员里
		if !isMember(id, u.ID) {
			_, _ = db.Exec(`INSERT OR IGNORE INTO members(room_id,user_id,last_read) VALUES(?,?,0)`, id, u.ID)
		}
		writeJSON(w, 200, map[string]any{"room_id": id, "existing": true})
		return
	}
	// 没有现成房间才校验权限：已有房间说明本来就在聊，不能把人锁在外面
	if !canDM(u, peer) {
		writeErr(w, 403, "你们还不是好友，先发好友申请")
		return
	}
	rm, err := createRoom(peer.Nickname, "dm", key, u.ID, []int64{u.ID, peer.ID})
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	b, _ := json.Marshal(map[string]any{"t": "room_new", "room_id": rm.ID, "name": u.Nickname, "kind": "dm", "peer_id": u.ID})
	hub.pushTo([]int64{peer.ID}, b)
	writeJSON(w, 200, map[string]any{"room_id": rm.ID, "existing": false})
}

func handleGroupRoom(w http.ResponseWriter, r *http.Request, u *User) {
	var req struct {
		Name    string  `json:"name"`
		Members []int64 `json:"members"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, 400, "格式错误")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if n := utf8.RuneCountInString(req.Name); n < 1 || n > 30 {
		writeErr(w, 400, "群名 1-30 个字")
		return
	}
	ids := []int64{u.ID}
	for _, id := range req.Members {
		if id == 0 || id == u.ID {
			continue
		}
		peer, err := userByID(id)
		if err != nil {
			continue
		}
		if !canContact(u, peer) {
			writeErr(w, 403, "只能把好友或 AI 拉进群："+peer.Nickname)
			return
		}
		ids = append(ids, id)
	}
	rm, err := createRoom(req.Name, "group", "", u.ID, ids)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	b, _ := json.Marshal(map[string]any{"t": "room_new", "room_id": rm.ID, "name": rm.Name, "kind": "group"})
	hub.pushTo(ids, b)
	writeJSON(w, 200, map[string]any{"room_id": rm.ID})
}

// POST /api/rooms/route  {room_id, enabled} —— 群选项「自主回复」（默认关；文案照 agentes-chat「他何时回复」）
//
// 开着时：群里没人 @ 的消息，bridge 会先让小模型打分判断要不要叫某个 AI 来答（≥0.5 才叫）。
// 群主 / 群管理员（未开「仅群主可改设置」时）/ 站管理员能改；改完广播 room_route，各端刷新房间列表。
func handleRoomRoute(w http.ResponseWriter, r *http.Request, u *User) {
	var req struct {
		RoomID  int64 `json:"room_id"`
		Enabled bool  `json:"enabled"`
	}
	if err := readJSON(r, &req); err != nil || req.RoomID <= 0 {
		writeErr(w, 400, "参数错误")
		return
	}
	rm, err := roomByID(req.RoomID)
	if err != nil {
		writeErr(w, 404, "群不存在")
		return
	}
	if rm.Kind != "group" {
		writeErr(w, 400, "只有群聊有这个选项")
		return
	}
	if !isMember(rm.ID, u.ID) {
		writeErr(w, 403, "你不在这个群里")
		return
	}
	if !canEditRoom(rm, u) {
		writeErr(w, 403, "只有群主或群管理员能改这个设置")
		return
	}
	v := 0
	if req.Enabled {
		v = 1
	}
	// 权限写进 WHERE 里再判一次：群主刚开「仅群主可改设置」时，群管理员这里的并发写会落空而不是绕过
	if u.IsAdmin() {
		_, err = db.Exec(`UPDATE rooms SET auto_route=? WHERE id=?`, v, rm.ID)
	} else {
		var res sql.Result
		res, err = db.Exec(`UPDATE rooms SET auto_route=? WHERE id=?
			AND (owner=? OR (owner_only=0 AND EXISTS(SELECT 1 FROM members m
				WHERE m.room_id=rooms.id AND m.user_id=? AND m.is_admin=1)))`, v, rm.ID, u.ID, u.ID)
		if err == nil {
			if n, _ := res.RowsAffected(); n == 0 {
				writeErr(w, 403, "只有群主或群管理员能改这个设置")
				return
			}
		}
	}
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if b, err := json.Marshal(map[string]any{"t": "room_route", "room": rm.ID, "auto_route": req.Enabled}); err == nil {
		hub.broadcastRoom(rm.ID, b)
	}
	writeJSON(w, 200, map[string]any{"room_id": rm.ID, "auto_route": req.Enabled})
}

// POST /api/rooms/settings —— 群设置（照 tailchat 群组详情「配置」+ agentes-chat 频道详情）：
// 群名称 / 群描述（agentes「频道描述」）/ 仅群主可改设置 / 慢速模式（tailchat SlowModeSettings）。
// 字段都可选，只改传了的那些。改完广播 room_meta，各端刷新房间信息。
func handleRoomSettings(w http.ResponseWriter, r *http.Request, u *User) {
	var req struct {
		RoomID       int64   `json:"room_id"`
		Name         *string `json:"name"`
		Description  *string `json:"description"`
		OwnerOnly    *bool   `json:"owner_only"`
		SlowInterval *int    `json:"slow_interval"`
		SlowMax      *int    `json:"slow_max"`
	}
	if err := readJSON(r, &req); err != nil || req.RoomID <= 0 {
		writeErr(w, 400, "参数错误")
		return
	}
	rm, err := roomByID(req.RoomID)
	if err != nil {
		writeErr(w, 404, "群不存在")
		return
	}
	if rm.Kind != "group" {
		writeErr(w, 400, "只有群聊有这个选项")
		return
	}
	if !isMember(rm.ID, u.ID) {
		writeErr(w, 403, "你不在这个群里")
		return
	}
	tx, err := db.Begin()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	// 权限和旧值都在事务里重新读一遍：不然群主刚打开「仅群主可改设置」，
	// 群管理员拿着旧快照提交描述时会把 owner_only 一起写回 0（权限绕过）。
	var name, desc string
	var ownerOnly, slowInt, slowMax int
	var owner int64
	var admins int
	if err := tx.QueryRow(`SELECT owner, name, description, owner_only, slow_interval, slow_max FROM rooms WHERE id=?`, rm.ID).
		Scan(&owner, &name, &desc, &ownerOnly, &slowInt, &slowMax); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	_ = tx.QueryRow(`SELECT COUNT(*) FROM members WHERE room_id=? AND user_id=? AND is_admin=1`, rm.ID, u.ID).Scan(&admins)
	if !(u.IsAdmin() || owner == u.ID || (ownerOnly == 0 && admins > 0)) {
		if ownerOnly != 0 {
			writeErr(w, 403, "群主开启了「仅群主可改设置」")
		} else {
			writeErr(w, 403, "只有群主或群管理员能改这个设置")
		}
		return
	}
	if req.OwnerOnly != nil && owner != u.ID && !u.IsAdmin() {
		writeErr(w, 403, "只有群主能改「仅群主可改设置」")
		return
	}
	// 只把请求里带了的列写回去，别的列保持原样
	sets := []string{}
	args := []any{}
	if req.Name != nil {
		v := strings.TrimSpace(*req.Name)
		if n := utf8.RuneCountInString(v); n < 1 || n > 30 {
			writeErr(w, 400, "群名 1-30 个字")
			return
		}
		name = v
		sets = append(sets, "name=?")
		args = append(args, name)
	}
	if req.Description != nil {
		v := strings.TrimSpace(*req.Description)
		if utf8.RuneCountInString(v) > 120 {
			writeErr(w, 400, "群描述最多 120 个字")
			return
		}
		desc = v
		sets = append(sets, "description=?")
		args = append(args, desc)
	}
	if req.OwnerOnly != nil {
		ownerOnly = 0
		if *req.OwnerOnly {
			ownerOnly = 1
		}
		sets = append(sets, "owner_only=?")
		args = append(args, ownerOnly)
	}
	// 慢速模式：interval<=0 就是关掉（max 一起清 0）；只传 interval 时沿用旧 max
	if req.SlowInterval != nil {
		slowInt = *req.SlowInterval
		if slowInt < 0 {
			slowInt = 0
		}
		if slowInt > 3600 {
			writeErr(w, 400, "慢速模式间隔最长 60 分钟")
			return
		}
		if slowInt == 0 {
			slowMax = 0
		} else if slowMax == 0 && req.SlowMax == nil {
			slowMax = 1 // 刚打开：默认每分钟 1 条（照 tailchat 默认 60 秒 1 条）
		}
		if req.SlowMax != nil {
			slowMax = *req.SlowMax
		}
	} else if req.SlowMax != nil && slowInt > 0 {
		slowMax = *req.SlowMax
	}
	if (req.SlowInterval != nil || req.SlowMax != nil) && slowInt > 0 && (slowMax < 1 || slowMax > 100) {
		writeErr(w, 400, "慢速模式：每段时间最多发 1-100 条")
		return
	}
	if req.SlowInterval != nil || (req.SlowMax != nil && slowInt > 0) {
		sets = append(sets, "slow_interval=?", "slow_max=?")
		args = append(args, slowInt, slowMax)
	}
	if len(sets) == 0 {
		writeErr(w, 400, "没有要改的内容")
		return
	}
	args = append(args, rm.ID)
	if _, err := tx.Exec("UPDATE rooms SET "+strings.Join(sets, ", ")+" WHERE id=?", args...); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if err := tx.Commit(); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if b, err := json.Marshal(map[string]any{"t": "room_meta", "room": rm.ID}); err == nil {
		hub.broadcastRoom(rm.ID, b)
	}
	writeJSON(w, 200, map[string]any{
		"room_id": rm.ID, "name": name, "description": desc,
		"owner_only": ownerOnly != 0, "slow_interval": slowInt, "slow_max": slowMax,
	})
}

// broadcastMembersChanged：房间成员变了（加人/踢人/设管理员），让各端刷新房间列表和群设置面板
func broadcastMembersChanged(roomID int64) {
	if ids, err := roomMemberIDs(roomID); err == nil {
		if b, e := json.Marshal(map[string]any{"t": "members_changed", "room": roomID}); e == nil {
			hub.pushTo(ids, b)
		}
	}
}

// POST /api/rooms/admin  {room_id, user_id, admin} —— 设/取消群管理员（只有群主和站管理员能操作）
func handleRoomAdmin(w http.ResponseWriter, r *http.Request, u *User) {
	var req struct {
		RoomID int64 `json:"room_id"`
		UserID int64 `json:"user_id"`
		Admin  bool  `json:"admin"`
	}
	if err := readJSON(r, &req); err != nil || req.RoomID <= 0 || req.UserID <= 0 {
		writeErr(w, 400, "参数错误")
		return
	}
	rm, err := roomByID(req.RoomID)
	if err != nil {
		writeErr(w, 404, "群不存在")
		return
	}
	if rm.Kind != "group" {
		writeErr(w, 400, "只有群聊有管理员")
		return
	}
	if !isMember(rm.ID, u.ID) {
		writeErr(w, 403, "你不在这个群里")
		return
	}
	if rm.Owner != u.ID && !u.IsAdmin() {
		writeErr(w, 403, "只有群主能设管理员")
		return
	}
	if req.UserID == rm.Owner {
		writeErr(w, 400, "群主不用设管理员")
		return
	}
	if req.UserID == u.ID {
		writeErr(w, 400, "不能设自己")
		return
	}
	if !isMember(rm.ID, req.UserID) {
		writeErr(w, 400, "对方不在群里")
		return
	}
	target, err := userByID(req.UserID)
	if err != nil {
		writeErr(w, 404, "用户不存在")
		return
	}
	if target.IsAgent() {
		writeErr(w, 400, "管理员只能由真人担任")
		return
	}
	v := 0
	if req.Admin {
		v = 1
	}
	if _, err := db.Exec(`UPDATE members SET is_admin=? WHERE room_id=? AND user_id=?`, v, rm.ID, req.UserID); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	broadcastMembersChanged(rm.ID)
	writeJSON(w, 200, map[string]any{"room_id": rm.ID, "user_id": req.UserID, "admin": req.Admin})
}

// POST /api/rooms/kick  {room_id, user_id} —— 把成员移出群（群主 / 群管理员能管普通成员，站管理员不限）。
// 移完在群里留一条系统消息，并给被移的人推 kicked 事件让他把会话从列表里拿掉。
func handleRoomKick(w http.ResponseWriter, r *http.Request, u *User) {
	var req struct {
		RoomID int64 `json:"room_id"`
		UserID int64 `json:"user_id"`
	}
	if err := readJSON(r, &req); err != nil || req.RoomID <= 0 || req.UserID <= 0 {
		writeErr(w, 400, "参数错误")
		return
	}
	rm, err := roomByID(req.RoomID)
	if err != nil {
		writeErr(w, 404, "群不存在")
		return
	}
	if rm.Kind != "group" {
		writeErr(w, 400, "只有群聊能移出成员")
		return
	}
	if !isMember(rm.ID, u.ID) {
		writeErr(w, 403, "你不在这个群里")
		return
	}
	if !canManageMember(rm, u, req.UserID) {
		writeErr(w, 403, "你没有权限移出这个成员")
		return
	}
	if !isMember(rm.ID, req.UserID) {
		writeErr(w, 404, "对方不在群里")
		return
	}
	target, err := userByID(req.UserID)
	if err != nil {
		writeErr(w, 404, "用户不存在")
		return
	}
	if _, err := db.Exec(`DELETE FROM members WHERE room_id=? AND user_id=?`, rm.ID, req.UserID); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	// 群里留一条系统消息（照 addMembers 的写法）
	var sysMsg *Message
	body := u.Nickname + " 把 " + target.Nickname + " 移出了群聊"
	if m, err := insertMessageMeta(rm.ID, u.ID, "system", body, 0, "", "system"); err == nil {
		m.Nick = u.Nickname
		m.Avatar = u.Avatar
		sysMsg = m
		unhideRoom(rm.ID)
	}
	// 被移出的人：前端收到 kicked 就刷新列表（当前正看着这个群的话退回列表）
	if b, e := json.Marshal(map[string]any{"t": "kicked", "room": rm.ID, "name": rm.Name, "by": u.Nickname}); e == nil {
		hub.pushTo([]int64{req.UserID}, b)
	}
	all, _ := roomMemberIDs(rm.ID)
	if sysMsg != nil {
		if b, e := json.Marshal(map[string]any{"t": "msg", "m": sysMsg}); e == nil {
			hub.pushTo(all, b)
		}
	}
	broadcastMembersChanged(rm.ID)
	writeJSON(w, 200, map[string]any{"room_id": rm.ID, "user_id": req.UserID})
}

// POST /api/rooms/hide  {room_id}   —— 删除聊天（只影响我自己，来新消息会回来）
func handleHideRoom(w http.ResponseWriter, r *http.Request, u *User) {
	var req struct {
		RoomID int64 `json:"room_id"`
	}
	if err := readJSON(r, &req); err != nil || req.RoomID <= 0 {
		writeErr(w, 400, "参数错误")
		return
	}
	if !isMember(req.RoomID, u.ID) {
		writeErr(w, 403, "你不在这个房间里")
		return
	}
	if err := hideRoom(req.RoomID, u.ID); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// 中途把人拉进群
func handleAddMembers(w http.ResponseWriter, r *http.Request, u *User) {
	var req struct {
		RoomID int64   `json:"room_id"`
		Users  []int64 `json:"users"`
	}
	if err := readJSON(r, &req); err != nil || req.RoomID <= 0 || len(req.Users) == 0 {
		writeErr(w, 400, "参数错误")
		return
	}
	rm, err := roomByID(req.RoomID)
	if err != nil {
		writeErr(w, 404, "群不存在")
		return
	}
	if rm.Kind != "group" {
		writeErr(w, 400, "只有群聊能加人")
		return
	}
	if !isMember(rm.ID, u.ID) {
		writeErr(w, 403, "你不在这个群里")
		return
	}
	if len(req.Users) > 50 {
		writeErr(w, 400, "一次最多拉 50 个人")
		return
	}

	ids := []int64{}
	names := []string{}
	for _, id := range req.Users {
		if id == u.ID || isMember(rm.ID, id) {
			continue
		}
		peer, err := userByID(id)
		if err != nil {
			continue
		}
		// 普通用户只能拉好友或 agent，管理员不限
		if !canContact(u, peer) {
			writeErr(w, 403, "只能把好友或 AI 拉进群："+peer.Nickname)
			return
		}
		ids = append(ids, id)
		names = append(names, peer.Nickname)
	}
	if len(ids) == 0 {
		writeErr(w, 400, "没有可以加的人")
		return
	}
	added, err := addRoomMembers(rm.ID, ids)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if len(added) == 0 {
		writeErr(w, 400, "没有可以加的人")
		return
	}

	// 群里留一条系统消息
	body := u.Nickname + " 邀请 " + strings.Join(names, "、") + " 加入了群聊"
	var sysMsg *Message
	if m, err := insertMessageMeta(rm.ID, u.ID, "system", body, 0, "", "system"); err == nil {
		m.Nick = u.Nickname
		m.Avatar = u.Avatar
		sysMsg = m
		unhideRoom(rm.ID) // 被"删除聊天"的人也该看到这条系统消息
	}

	// 新成员：把群推给他们
	nb, _ := json.Marshal(map[string]any{"t": "room_new", "room_id": rm.ID, "name": rm.Name, "kind": "group"})
	hub.pushTo(added, nb)

	// 全群：广播系统消息 + 让人刷新成员列表
	all, _ := roomMemberIDs(rm.ID)
	if sysMsg != nil {
		if b, e := json.Marshal(map[string]any{"t": "msg", "m": sysMsg}); e == nil {
			hub.pushTo(all, b)
		}
	}
	if b, e := json.Marshal(map[string]any{"t": "members_changed", "room": rm.ID}); e == nil {
		hub.pushTo(all, b)
	}
	// 被拉的人自己也要收到 members_changed（他们刚进群，before 也收得到）
	if b, e := json.Marshal(map[string]any{"t": "members_changed", "room": rm.ID}); e == nil {
		hub.pushTo(added, b)
	}
	writeJSON(w, 200, map[string]any{"added": added, "count": len(added)})
}

// ---- 消息 ----

func handleMessages(w http.ResponseWriter, r *http.Request, u *User) {
	q := r.URL.Query()
	roomID, _ := strconv.ParseInt(q.Get("room"), 10, 64)
	if roomID == 0 || !isMember(roomID, u.ID) {
		writeErr(w, 403, "无权访问")
		return
	}
	before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
	after, _ := strconv.ParseInt(q.Get("after"), 10, 64)
	limit := 50
	if n, err := strconv.Atoi(q.Get("limit")); err == nil && n > 0 && n <= 200 {
		limit = n
	}
	// thread：某个话题下面的回复（不含根消息本身；根从 root 字段单独给）
	if root, _ := strconv.ParseInt(q.Get("thread"), 10, 64); root > 0 {
		_, rroom, _, rrev, rerr := messageOwner(root)
		if rerr != nil || rroom != roomID || rrev != 0 || root <= joinMsg(roomID, u.ID) {
			writeErr(w, 404, "没有这个话题")
			return
		}
		after, _ := strconv.ParseInt(q.Get("after"), 10, 64)
		ms, err := threadMessages(roomID, u.ID, root, after, 200)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		out := map[string]any{"messages": ms, "has_more": len(ms) == 200}
		if after == 0 {
			rm, _ := messageByID(root)
			out["root"] = rm
		}
		writeJSON(w, 200, out)
		return
	}
	if after > 0 {
		ms, err := messagesAfter(roomID, u.ID, after)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		writeJSON(w, 200, map[string]any{"messages": ms})
		return
	}
	// around：永久链接定位用 —— 给「中间这条 + 前后各一段」
	if around, _ := strconv.ParseInt(q.Get("around"), 10, 64); around > 0 {
		ms, err := messagesAround(roomID, u.ID, around, 25)
		if err != nil {
			writeErr(w, 404, "这条消息不在你能看的历史里")
			return
		}
		writeJSON(w, 200, map[string]any{"messages": ms})
		return
	}
	ms, err := latestMessages(roomID, u.ID, before, limit)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"messages": ms})
}

// ---- 搜索 ----

func handleSearch(w http.ResponseWriter, r *http.Request, u *User) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeErr(w, 400, "搜点什么")
		return
	}
	if utf8.RuneCountInString(q) > 100 {
		writeErr(w, 400, "关键词太长")
		return
	}
	// 过滤器（照 Slack/Element 的 from:/in:/has:）：from:昵称 in:群名 has:image|file|voice + 关键词
	f := parseSearchQuery(q)
	if f.Has != "" && f.Has != "image" && f.Has != "file" && f.Has != "voice" && f.Has != "audio" {
		writeErr(w, 400, "has: 只支持 image / file / voice")
		return
	}
	if utf8.RuneCountInString(f.Kw) > 50 {
		writeErr(w, 400, "关键词太长")
		return
	}
	if f.Kw == "" && f.From == "" && f.In == "" && f.Has == "" {
		writeErr(w, 400, "搜点什么")
		return
	}
	roomID, _ := strconv.ParseInt(r.URL.Query().Get("room"), 10, 64)
	hits, err := searchMessagesFiltered(u.ID, f, roomID, 100)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"hits": hits, "q": q})
}

// ---- 上传 ----

var imageExt = map[string]string{
	"image/jpeg": ".jpg",
	"image/png":  ".png",
	"image/gif":  ".gif",
	"image/webp": ".webp",
}

// maxUploadBytes 单个附件上限（图片和文件共用），由 -max-file-mb 决定。
// 用函数而不是常量，方便按机器规格调：2G 内存的小机器给 20-30MB 更稳。
func maxUploadBytes() int64 { return int64(*maxFileMB) << 20 }

// fileExtAllow 是「发文件」的白名单：只有这些后缀能存下来。
//
// 刻意排除的几类（他要的是"严格限定后缀"）：
//   - 服务端脚本：.asp .aspx .php .jsp .cgi .pl .py .rb .sh …
//   - 可执行：.exe .dll .msi .scr .bat .cmd .com .jar .war .so .ps1 .vbs .apk
//   - 浏览器里会执行的：.html .htm .xhtml .svg .swf .xml 里的 XSLT
//   - 图片：图片走上面那套内容嗅探，不从这里过
//
// 说明：文件存成随机名 + 只以 attachment 下发，Go 也不会执行它们；
// 白名单是第二道闸，避免各种奇怪东西进来。
var fileExtAllow = map[string]bool{
	".pdf": true, ".doc": true, ".docx": true, ".xls": true, ".xlsx": true,
	".ppt": true, ".pptx": true, ".txt": true, ".md": true, ".csv": true,
	".rtf": true, ".odt": true, ".ods": true, ".odp": true,
	".zip": true, ".7z": true, ".rar": true, ".tar": true, ".gz": true,
	".bz2": true, ".xz": true,
	".json": true, ".yaml": true, ".yml": true, ".log": true, ".ini": true, ".conf": true,
	".mp3": true, ".wav": true, ".m4a": true, ".flac": true, ".ogg": true,
	".mp4": true, ".mov": true, ".mkv": true, ".webm": true, ".avi": true,
}

// safeFileName 只留给人看的名字：去掉路径、控制字符和 Windows 非法字符，限长。
func safeFileName(s string) string {
	s = strings.ReplaceAll(s, "\\", "/")
	if k := strings.LastIndex(s, "/"); k >= 0 {
		s = s[k+1:]
	}
	s = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 || strings.ContainsRune(`/\\:*?"<>|`, r) {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if s == "" {
		s = "文件"
	}
	if r := []rune(s); len(r) > 80 {
		s = string(r[:80])
	}
	return s
}

// safeExt 从原文件名取扩展名，只接受短的字母数字（".tar.gz" 只取 ".gz"）
func safeExt(name string) string {
	k := strings.LastIndex(name, ".")
	if k < 0 {
		return ""
	}
	e := strings.ToLower(name[k:])
	if len(e) > 8 {
		return ""
	}
	for _, r := range e[1:] {
		if !(r >= 'a' && r <= 'z') && !(r >= '0' && r <= '9') {
			return ""
		}
	}
	return e
}

func handleUpload(w http.ResponseWriter, r *http.Request, u *User) {
	lim := maxUploadBytes()
	r.Body = http.MaxBytesReader(w, r.Body, lim+1<<20)
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		writeErr(w, 400, fmt.Sprintf("文件太大（上限 %dMB）", *maxFileMB))
		return
	}
	f, fh, err := r.FormFile("file")
	if err != nil {
		writeErr(w, 400, "没有收到文件")
		return
	}
	defer f.Close()

	orig := safeFileName(fh.Filename)

	// 嗅探内容类型：认识的是图片就按图片存（能内嵌显示），其他一律当普通文件
	head := make([]byte, 512)
	n, _ := io.ReadFull(f, head)
	ct := http.DetectContentType(head[:n])
	ext, isImage := imageExt[ct]
	if !isImage {
		ext = safeExt(orig)
		if ext == "" {
			writeErr(w, 415, "文件要有扩展名（支持的：pdf、office、压缩包、音视频等）")
			return
		}
		// 内容是文本却叫 .png：不悄悄改名，直接拒——要么就是图片，要么老实改扩展名
		if inlineExt[ext] {
			writeErr(w, 415, "这个文件不是真图片（内容和扩展名对不上）")
			return
		}
		if !fileExtAllow[ext] {
			writeErr(w, 415, "不支持的文件类型："+ext+"（可发 pdf、office 文档、压缩包、音视频）")
			return
		}
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		writeErr(w, 500, "读取失败")
		return
	}
	// 校验都过了才扣额度：被拒的文件不该占配额
	if !uploadQuota.take(u.ID, fh.Size, uploadDailyLimit) {
		writeErr(w, 429, "今天的上传额度用完了（每人每天 500MB）")
		return
	}
	// 全站磁盘总闸：人多起来光靠按人限还是会撑爆
	if !uploadsGuard.reserve(fh.Size) {
		uploadQuota.refund(u.ID, fh.Size)
		writeErr(w, 507, "服务器存储空间不足，请联系管理员清理")
		return
	}

	buf := make([]byte, 6)
	_, _ = rand.Read(buf)
	month := time.Now().Format("200601")
	dir := filepath.Join(*dataDir, "uploads", month)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		writeErr(w, 500, "存储失败")
		return
	}
	name := fmt.Sprintf("%d_%s%s", time.Now().UnixNano(), hex.EncodeToString(buf), ext)
	dst, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		uploadsGuard.refund(fh.Size)
		writeErr(w, 500, "存储失败")
		return
	}
	defer dst.Close()
	size, err := io.Copy(dst, io.LimitReader(f, lim))
	if err != nil {
		uploadsGuard.refund(fh.Size)
		_ = os.Remove(filepath.Join(dir, name))
		writeErr(w, 500, "写入失败")
		return
	}

	out := map[string]any{
		"url":   "/uploads/" + month + "/" + name,
		"type":  ct,
		"name":  orig,
		"size":  size,
		"image": isImage,
	}
	if !isImage {
		out["type"] = "application/octet-stream"
	}
	writeJSON(w, 200, out)
}
