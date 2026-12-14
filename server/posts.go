package main

import (
	"encoding/json"
	"log"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"
)

// 动态（好友圈）：一条帖子 = 文字 + 最多 9 张图，可点赞、可评论、可回复评论。
// 设计照 kingwrcy/moments（Go 后端的极简朋友圈）：posts / post_likes / post_comments 三张表，
// 文字与图片同表、评论表带 reply_to；区别是加了可见性（friends 默认 / public / self）——
// QQ 空间是「好友可见」，墨聊本来就有好友关系，直接用它当圈子。
// 图片直接复用 /api/upload（只认 /uploads/YYYYMM/xxx.ext 形态的地址，防止外链/路径穿越）。

const (
	postBodyMax    = 2000
	postCommentMax = 500
	postImagesMax  = 9
	postFeedPage   = 20
	postFeedMax    = 50
	postCommentsN  = 100 // 每条动态最多带回来这么多条评论
)

type postLike struct {
	ID   int64  `json:"id"`
	Nick string `json:"nick"`
}

type postComment struct {
	ID        int64  `json:"id"`
	User      int64  `json:"user"`
	Nick      string `json:"nick"`
	Avatar    string `json:"avatar"`
	Role      string `json:"role"`
	Body      string `json:"body"`
	ReplyTo   int64  `json:"reply_to,omitempty"`
	ReplyNick string `json:"reply_nick,omitempty"`
	CreatedAt int64  `json:"created_at"`
}

type postItem struct {
	ID           int64         `json:"id"`
	User         int64         `json:"user"`
	Nick         string        `json:"nick"`
	Avatar       string        `json:"avatar"`
	Role         string        `json:"role"`
	Body         string        `json:"body"`
	Images       []string      `json:"images"`
	Visibility   string        `json:"visibility"`
	CreatedAt    int64         `json:"created_at"`
	Mine         bool          `json:"mine"`
	Liked        bool          `json:"liked"`
	LikeCount    int           `json:"like_count"`
	Likes        []postLike    `json:"likes"`
	CommentCount int           `json:"comment_count"`
	Comments     []postComment `json:"comments"`
}

func normVisibility(v string) string {
	switch v {
	case "public", "self", "friends":
		return v
	}
	return "friends"
}

// canSeePost 谁能看这条动态：本人永远能看；public 所有登录用户；friends 只有作者的好友；self 只有本人。
func canSeePost(viewer, author int64, vis string) bool {
	if viewer == author {
		return true
	}
	switch vis {
	case "public":
		return true
	case "friends":
		return areFriends(viewer, author)
	}
	return false
}

// postViewers 这条动态的变化该推给谁（不含全员广播那种 public）。
func postViewers(author int64, vis string) []int64 {
	ids := []int64{author}
	if vis == "friends" {
		if fs, err := listFriends(author); err == nil {
			for _, f := range fs {
				ids = append(ids, f.ID)
			}
		}
	}
	return ids
}

// pushMoment 只推一个「有事发生」的信号（不带内容）；客户端收到后自己拉最新。
// public 走全员广播；friends 只推作者 + 作者好友；self 只推作者自己。
func pushMoment(author int64, vis string, act string, id int64) {
	data, err := json.Marshal(map[string]any{"t": "moment", "act": act, "id": id})
	if err != nil {
		return
	}
	if vis == "public" {
		hub.push(bcastMsg{all: true, data: data})
		return
	}
	hub.pushTo(postViewers(author, vis), data)
}

// --- 内部小结构（只给权限判断用） ---

type postMeta struct {
	User  int64
	Vis   string
	Found bool
}

func postMetaOf(id int64) postMeta {
	var m postMeta
	// 作者被软删除的动态等于没了：列表里看不到，也不许再点赞/评论
	err := db.QueryRow(`SELECT p.user_id, p.visibility FROM posts p
		JOIN users u ON u.id = p.user_id
		WHERE p.id=? AND p.revoked=0 AND u.deleted=0`, id).
		Scan(&m.User, &m.Vis)
	m.Found = err == nil
	return m
}

// fillPostExtras 给一条动态补上点赞、评论、我喜欢没喜欢。
// 注意：所有 db 查询都要等上一个 rows 关掉再做（SetMaxOpenConns(1)）。
func fillPostExtras(p *postItem, viewer int64) {
	if p.Images == nil {
		p.Images = []string{}
	}
	if p.Likes == nil {
		p.Likes = []postLike{}
	}
	p.Comments = []postComment{}

	lrows, err := db.Query(`SELECT u.id, u.nickname FROM post_likes l
		JOIN users u ON u.id = l.user_id
		WHERE l.post_id = ? ORDER BY l.created_at, u.id`, p.ID)
	if err == nil {
		for lrows.Next() {
			var lk postLike
			if lrows.Scan(&lk.ID, &lk.Nick) == nil {
				p.Likes = append(p.Likes, lk)
				if lk.ID == viewer {
					p.Liked = true
				}
			}
		}
		lrows.Close()
	}
	p.LikeCount = len(p.Likes)

	crows, err := db.Query(`SELECT c.id, c.user_id, c.reply_to, c.body, c.created_at,
			u.nickname, COALESCE(u.avatar,''), COALESCE(u.role,'user'), COALESCE(ru.nickname,'')
		FROM post_comments c
		JOIN users u ON u.id = c.user_id
		LEFT JOIN users ru ON ru.id = c.reply_to
		WHERE c.post_id = ? ORDER BY c.id LIMIT ?`, p.ID, postCommentsN)
	if err == nil {
		for crows.Next() {
			var cm postComment
			if crows.Scan(&cm.ID, &cm.User, &cm.ReplyTo, &cm.Body, &cm.CreatedAt,
				&cm.Nick, &cm.Avatar, &cm.Role, &cm.ReplyNick) == nil {
				p.Comments = append(p.Comments, cm)
			}
		}
		crows.Close()
	}
	p.CommentCount = len(p.Comments)
}

// friendsSub 好友关系存在 friends 表里，a_id < b_id 是规范化的；用 EXISTS 判断两头都行。
// 返回的 SQL 片段里 3 个 ? 依次是：viewer, viewer, viewer（对 p.user_id 好友关系）。
const friendsOfViewerSQL = `EXISTS (SELECT 1 FROM friends f
	WHERE f.status='accepted'
	  AND ((f.a_id = ? AND f.b_id = p.user_id) OR (f.b_id = ? AND f.a_id = p.user_id)))`

// GET /api/posts?before=<id>&limit=20
func handlePosts(w http.ResponseWriter, r *http.Request, u *User) {
	q := r.URL.Query()
	before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
	if q.Get("before") != "" && before <= 0 {
		writeErr(w, 400, "参数不对")
		return
	}
	if before <= 0 {
		before = 1 << 62
	}
	limit := postFeedPage
	if v, err := strconv.Atoi(q.Get("limit")); err == nil && v > 0 {
		limit = v
	}
	if limit > postFeedMax {
		limit = postFeedMax
	}

	rows, err := db.Query(`SELECT p.id, p.user_id, p.body, p.images, p.visibility, p.created_at,
			u.nickname, COALESCE(u.avatar,''), COALESCE(u.role,'user')
		FROM posts p JOIN users u ON u.id = p.user_id
		WHERE p.revoked = 0 AND u.deleted = 0 AND p.id < ?
		  AND (p.user_id = ?
		    OR p.visibility = 'public'
		    OR (p.visibility = 'friends' AND `+friendsOfViewerSQL+`))
		ORDER BY p.id DESC LIMIT ?`, before, u.ID, u.ID, u.ID, limit+1)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	out := []postItem{}
	for rows.Next() {
		var p postItem
		var rawImgs string
		if err := rows.Scan(&p.ID, &p.User, &p.Body, &rawImgs, &p.Visibility, &p.CreatedAt,
			&p.Nick, &p.Avatar, &p.Role); err != nil {
			rows.Close()
			writeErr(w, 500, err.Error())
			return
		}
		if json.Unmarshal([]byte(rawImgs), &p.Images) != nil || p.Images == nil {
			p.Images = []string{}
		}
		out = append(out, p)
	}
	rows.Close()

	hasMore := false
	if len(out) > limit {
		out = out[:limit]
		hasMore = true
	}
	for i := range out {
		out[i].Mine = out[i].User == u.ID
		fillPostExtras(&out[i], u.ID)
	}
	writeJSON(w, 200, map[string]any{"posts": out, "has_more": hasMore})
}

// POST /api/posts  {body, images:[url], visibility}
func handlePostCreate(w http.ResponseWriter, r *http.Request, u *User) {
	var in struct {
		Body       string   `json:"body"`
		Images     []string `json:"images"`
		Visibility string   `json:"visibility"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, "参数不对")
		return
	}
	body := strings.TrimSpace(in.Body)
	if utf8.RuneCountInString(body) > postBodyMax {
		writeErr(w, 400, "太长了（最多 2000 字）")
		return
	}
	if len(in.Images) > postImagesMax {
		writeErr(w, 400, "图片最多 9 张")
		return
	}
	imgs := make([]string, 0, len(in.Images))
	for _, s := range in.Images {
		s = strings.TrimSpace(s)
		// 和头像同一条规矩：必须是本站 /uploads/YYYYMM/xxx.ext，挡外链、挡路径穿越
		if !avatarPathRe.MatchString(s) {
			writeErr(w, 400, "图片地址不对（只能是刚上传的图）")
			return
		}
		imgs = append(imgs, s)
	}
	if body == "" && len(imgs) == 0 {
		writeErr(w, 400, "写点什么，或者选张图片吧")
		return
	}
	vis := normVisibility(in.Visibility)
	raw, _ := json.Marshal(imgs)
	res, err := db.Exec(`INSERT INTO posts(user_id, body, images, visibility, created_at) VALUES(?,?,?,?,?)`,
		u.ID, body, string(raw), vis, now())
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	id, _ := res.LastInsertId()
	pushMoment(u.ID, vis, "post", id)
	writeJSON(w, 200, map[string]any{"id": id})
}

// POST /api/posts/delete  {id}
func handlePostDelete(w http.ResponseWriter, r *http.Request, u *User) {
	var in struct {
		ID int64 `json:"id"`
	}
	if err := readJSON(r, &in); err != nil || in.ID <= 0 {
		writeErr(w, 400, "参数不对")
		return
	}
	m := postMetaOf(in.ID)
	if !m.Found {
		writeErr(w, 404, "没有这条动态")
		return
	}
	if m.User != u.ID && !u.IsAdmin() {
		writeErr(w, 403, "只能删自己的动态")
		return
	}
	if _, err := db.Exec(`UPDATE posts SET revoked=1 WHERE id=?`, in.ID); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	pushMoment(m.User, m.Vis, "del", in.ID)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// POST /api/posts/like  {id}  —— 点一下赞，再点取消
func handlePostLike(w http.ResponseWriter, r *http.Request, u *User) {
	var in struct {
		ID int64 `json:"id"`
	}
	if err := readJSON(r, &in); err != nil || in.ID <= 0 {
		writeErr(w, 400, "参数不对")
		return
	}
	m := postMetaOf(in.ID)
	if !m.Found || !canSeePost(u.ID, m.User, m.Vis) {
		writeErr(w, 404, "没有这条动态") // 看不见的和不存在的回一样的，别泄漏
		return
	}
	var exists int
	_ = db.QueryRow(`SELECT COUNT(*) FROM post_likes WHERE post_id=? AND user_id=?`, in.ID, u.ID).Scan(&exists)
	liked := exists == 0
	if liked {
		if _, err := db.Exec(`INSERT OR IGNORE INTO post_likes(post_id, user_id, created_at) VALUES(?,?,?)`,
			in.ID, u.ID, now()); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	} else {
		if _, err := db.Exec(`DELETE FROM post_likes WHERE post_id=? AND user_id=?`, in.ID, u.ID); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	var cnt int
	_ = db.QueryRow(`SELECT COUNT(*) FROM post_likes WHERE post_id=?`, in.ID).Scan(&cnt)
	pushMoment(m.User, m.Vis, "like", in.ID)
	writeJSON(w, 200, map[string]any{"liked": liked, "like_count": cnt})
}

// POST /api/posts/comment  {id, body, reply_to?}
func handlePostComment(w http.ResponseWriter, r *http.Request, u *User) {
	var in struct {
		ID      int64  `json:"id"`
		Body    string `json:"body"`
		ReplyTo int64  `json:"reply_to"`
	}
	if err := readJSON(r, &in); err != nil || in.ID <= 0 {
		writeErr(w, 400, "参数不对")
		return
	}
	body := strings.TrimSpace(in.Body)
	n := utf8.RuneCountInString(body)
	if n == 0 {
		writeErr(w, 400, "评论不能是空的")
		return
	}
	if n > postCommentMax {
		writeErr(w, 400, "评论太长了（最多 500 字）")
		return
	}
	m := postMetaOf(in.ID)
	if !m.Found || !canSeePost(u.ID, m.User, m.Vis) {
		writeErr(w, 404, "没有这条动态")
		return
	}
	if in.ReplyTo < 0 {
		writeErr(w, 400, "参数不对")
		return
	}
	replyTo := in.ReplyTo
	if replyTo > 0 {
		// 只能回复「同一条动态下已经评论过的人」：否则随便填个 id 就能把别人的昵称套出来
		var one int
		if db.QueryRow(`SELECT 1 FROM post_comments WHERE post_id=? AND user_id=? LIMIT 1`, in.ID, replyTo).Scan(&one) != nil {
			replyTo = 0
		}
	}
	res, err := db.Exec(`INSERT INTO post_comments(post_id, user_id, reply_to, body, created_at) VALUES(?,?,?,?,?)`,
		in.ID, u.ID, replyTo, body, now())
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	id, _ := res.LastInsertId()
	pushMoment(m.User, m.Vis, "comment", in.ID)
	writeJSON(w, 200, map[string]any{
		"id": id, "user": u.ID, "nick": u.Nickname, "avatar": u.Avatar, "role": u.Role,
		"body": body, "reply_to": replyTo, "created_at": now(),
	})
}

// countUnseenMoments 我还没看过的动态数（好友的 friends / 所有人的 public，不算我自己的）
func countUnseenMoments(u *User) int {
	var seen int64
	_ = db.QueryRow(`SELECT COALESCE(moments_seen,0) FROM users WHERE id=?`, u.ID).Scan(&seen)
	var cnt int
	_ = db.QueryRow(`SELECT COUNT(*) FROM posts p JOIN users u ON u.id = p.user_id
		WHERE p.revoked = 0 AND u.deleted = 0 AND p.user_id <> ? AND p.created_at > ?
		  AND (p.visibility = 'public' OR (p.visibility = 'friends' AND `+friendsOfViewerSQL+`))`,
		u.ID, seen, u.ID, u.ID).Scan(&cnt)
	return cnt
}

// GET /api/posts/unread
func handlePostsUnread(w http.ResponseWriter, r *http.Request, u *User) {
	writeJSON(w, 200, map[string]any{"count": countUnseenMoments(u)})
}

// POST /api/posts/seen —— 打开动态页时调用，把未读清零
func handlePostsSeen(w http.ResponseWriter, r *http.Request, u *User) {
	if _, err := db.Exec(`UPDATE users SET moments_seen=? WHERE id=?`, now(), u.ID); err != nil {
		log.Printf("posts seen: %v", err)
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"count": 0})
}
