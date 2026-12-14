package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
)

var usernameRe = regexp.MustCompile(`^[a-zA-Z0-9_]{3,20}$`)

func randomToken() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func readJSON(r *http.Request, v any) error {
	return json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(v)
}

// ---- 登录/注册限流 ----

type attemptStore struct {
	mu    sync.Mutex
	count map[string]attemptRec
	block map[string]int64
}

type attemptRec struct {
	n    int
	last int64
}

var attempts = &attemptStore{count: map[string]attemptRec{}, block: map[string]int64{}}

// attemptMaxKeys 试错表最多记多少个 key。
// 这张表原来是"无上限 + 不清理"：key 是 IP|username，攻击者每换一个 username
// 就多一条永久记录，配上 1MB 的请求体，一条 for 循环就能把内存打到 OOM。
const attemptMaxKeys = 20000

func (a *attemptStore) blocked(key string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	until, ok := a.block[key]
	if !ok {
		return false
	}
	if time.Now().Unix() > until {
		delete(a.block, key)
		delete(a.count, key)
		return false
	}
	return true
}

func (a *attemptStore) fail(key string) {
	now := time.Now().Unix()
	a.mu.Lock()
	// 新 key 且表已满：先清过期项，还满就丢弃这次记录。
	// 宁可在被刷时不记新 key（少一层锁定保护），也不让 map 无限长。
	if _, exists := a.count[key]; !exists && len(a.count)+len(a.block) >= attemptMaxKeys {
		a.mu.Unlock()
		a.sweep(600)
		a.mu.Lock()
		if _, ok := a.count[key]; !ok && len(a.count)+len(a.block) >= attemptMaxKeys {
			a.mu.Unlock()
			return
		}
	}
	rec := a.count[key]
	rec.n++
	rec.last = now
	if rec.n >= 5 {
		a.block[key] = now + 300
		rec.n = 0
	}
	a.count[key] = rec
	a.mu.Unlock()
}

// sweep 清掉久未更新的计数和已过期的封禁
func (a *attemptStore) sweep(maxAgeSec int64) {
	cut := time.Now().Unix() - maxAgeSec
	a.mu.Lock()
	defer a.mu.Unlock()
	for k, v := range a.count {
		if v.last <= cut {
			delete(a.count, k)
		}
	}
	for k, until := range a.block {
		if until <= cut {
			delete(a.block, k)
		}
	}
}

func (a *attemptStore) startSweeper() {
	go func() {
		for range time.Tick(time.Minute) {
			a.sweep(3600)
		}
	}()
}

func init() { attempts.startSweeper() }

func (a *attemptStore) success(key string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.count, key)
	delete(a.block, key)
}

func clientIP(r *http.Request) string {
	// 反代后面 RemoteAddr 全是代理的地址，限流/锁定就全糊成一坨了。
	// 加 -trust-proxy 才读 X-Forwarded-For（只用于限流，前端务必让代理覆盖这个头）。
	if *trustProxy {
		if xf := r.Header.Get("X-Forwarded-For"); xf != "" {
			if i := strings.IndexByte(xf, ','); i > 0 {
				xf = xf[:i]
			}
			if v := strings.TrimSpace(xf); v != "" {
				return v
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// ipKey 把 IP 归一成"限流用的键"。
//
// IPv4 原样；IPv6 按 /64 归并 —— 一台机器通常独占一个 /64，
// 不归并的话攻击者换一下地址后缀就绕过所有单 IP 限速（2^64 个地址）。
func ipKey(ipStr string) string {
	ip := net.ParseIP(ipStr)
	if ip == nil {
		return ipStr
	}
	if v4 := ip.To4(); v4 != nil {
		return v4.String() // ::ffff:1.2.3.4 这种也归到 IPv4
	}
	return ip.Mask(net.CIDRMask(64, 128)).String() + "/64"
}

// rateKey 限速/锁定用的键（按 IP 归一）
func rateKey(r *http.Request) string { return ipKey(clientIP(r)) }

// ---- 注册 ----

type registerReq struct {
	Code     string `json:"code"`
	Username string `json:"username"`
	Password string `json:"password"`
	Nickname string `json:"nickname"`
}

func handleRegister(w http.ResponseWriter, r *http.Request) {
	// 未登录入口的粗闸门，跟登录共用一份 IP 预算
	if !anonLimiter.allow(rateKey(r), 60, time.Minute) {
		writeErr(w, 429, "请求太频繁，过一会儿再试")
		return
	}
	// 自用软件不开放注册：账号由管理员开（-new-user 或管理接口）
	if !*openReg {
		writeErr(w, 403, "本站不开放注册，账号由管理员分配")
		return
	}
	// 别让人拿脚本无限次猜邀请码
	if !registerLimiter.allow(rateKey(r), 10, 10*time.Minute) {
		writeErr(w, 429, "注册太频繁，过一会儿再试")
		return
	}
	var req registerReq
	if err := readJSON(r, &req); err != nil {
		writeErr(w, 400, "格式错误")
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	req.Nickname = strings.TrimSpace(req.Nickname)
	req.Code = strings.TrimSpace(req.Code)

	if !usernameRe.MatchString(req.Username) {
		writeErr(w, 400, "账号需 3-20 位字母、数字或下划线")
		return
	}
	if len(req.Password) < 8 || len(req.Password) > 64 {
		writeErr(w, 400, "密码至少 8 位")
		return
	}
	if n := utf8.RuneCountInString(req.Nickname); n < 1 || n > 20 {
		writeErr(w, 400, "昵称 1-20 个字")
		return
	}

	if *inviteOnly {
		if req.Code == "" || !inviteExists(req.Code) {
			writeErr(w, 403, "邀请码无效")
			return
		}
		var used int
		_ = db.QueryRow(`SELECT used_by FROM invites WHERE code=?`, req.Code).Scan(&used)
		if used != 0 {
			writeErr(w, 403, "邀请码已被使用")
			return
		}
	}

	if _, _, err := userAuthByName(req.Username); err == nil {
		writeErr(w, 409, "这个账号已经有人用了")
		return
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		writeErr(w, 500, "内部错误")
		return
	}
	u, err := createUser(req.Username, req.Nickname, string(hash))
	if err != nil {
		writeErr(w, 500, "创建失败："+err.Error())
		return
	}
	if *inviteOnly {
		ok, err := consumeInvite(req.Code, u.ID)
		if err != nil || !ok {
			_, _ = db.Exec(`DELETE FROM users WHERE id=?`, u.ID)
			writeErr(w, 403, "邀请码已被使用")
			return
		}
	}

	// 空系统里第一个注册的人自动是管理员，不然没人能管
	if _, err := db.Exec(`UPDATE users SET role='admin'
		WHERE id=? AND (SELECT COUNT(*) FROM users WHERE role='admin')=0`, u.ID); err == nil {
		if ru, e := userByID(u.ID); e == nil {
			u = ru
		}
	}

	tk := randomToken()
	if err := createSession(u.ID, tk); err != nil {
		writeErr(w, 500, "内部错误")
		return
	}
	setTokenCookie(w, r, tk)
	writeJSON(w, 200, map[string]any{"token": tk, "user": u})
}

func setTokenCookie(w http.ResponseWriter, r *http.Request, tk string) {
	http.SetCookie(w, &http.Cookie{
		Name:     "amo_token",
		Value:    tk,
		Path:     "/",
		MaxAge:   30 * 24 * 3600,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		// 走 HTTPS（直连 TLS 或反代 X-Forwarded-Proto: https）时自动加 Secure，
		// 免得明文 HTTP 下 token 被同网段嗅探走。
		Secure: isHTTPS(r),
	})
}

// isHTTPS 判断这次请求是不是 HTTPS（直连 tls，或者反代告诉我们）
func isHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		return true
	}
	return false
}

// ---- 登录 ----

type loginReq struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func handleLogin(w http.ResponseWriter, r *http.Request) {
	// 未登录接口的第一道闸：按 IP 粗限流。
	// apiLimiter 挂在鉴权中间件之后，登录/注册这种"还没有身份"的入口根本不受它管。
	if !anonLimiter.allow(rateKey(r), 60, time.Minute) {
		writeErr(w, 429, "请求太频繁，过一会儿再试")
		return
	}
	var req loginReq
	if err := readJSON(r, &req); err != nil {
		writeErr(w, 400, "格式错误")
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	// 用户名本来只可能是 3-20 位。超长一律按错处理，而且必须排在拼 key 之前 ——
	// 试错表的 key 是 IP|username，不拦的话每次请求都会把最大 1MB 的字符串留在表里。
	if len(req.Username) > 64 || len(req.Password) > 256 {
		writeErr(w, 401, "账号或密码不对")
		return
	}
	key := rateKey(r) + "|" + req.Username
	if attempts.blocked(key) {
		writeErr(w, 429, "试错太多，5 分钟后再来")
		return
	}
	u, hash, err := userAuthByName(req.Username)
	if err != nil {
		attempts.fail(key)
		writeErr(w, 401, "账号或密码不对")
		return
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.Password)) != nil {
		attempts.fail(key)
		writeErr(w, 401, "账号或密码不对")
		return
	}
	attempts.success(key)
	tk := randomToken()
	if err := createSession(u.ID, tk); err != nil {
		writeErr(w, 500, "内部错误")
		return
	}
	setTokenCookie(w, r, tk)
	writeJSON(w, 200, map[string]any{"token": tk, "user": u})
}

func handleLogout(w http.ResponseWriter, r *http.Request, u *User) {
	if tk := tokenOf(r); tk != "" {
		_, _ = db.Exec(`DELETE FROM sessions WHERE token=?`, tk)
	}
	// 会话没了，已建立的 WebSocket 也要断：否则登出后那个页面还能继续收发
	if hub != nil {
		hub.kickUser(u.ID)
	}
	http.SetCookie(w, &http.Cookie{Name: "amo_token", Value: "", Path: "/", MaxAge: -1})
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func handleMe(w http.ResponseWriter, r *http.Request, u *User) {
	rooms, err := userRooms(u.ID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	users, _ := allUsers()
	writeJSON(w, 200, map[string]any{"user": u, "rooms": rooms, "users": users,
		"agent_style": agentStyleOf(u.ID), "now": now()})  // now：给前端对表的（倒计时别被本机时钟带偏）
}

// POST /api/style {agent_style} —— 我的 AI 回复风格：simple（默认白话）/ technical（技术化）
func handleSetStyle(w http.ResponseWriter, r *http.Request, u *User) {
	if !profileLimiter.allow("u:"+itoa(u.ID), 12, time.Minute) {
		writeErr(w, 429, "改得太频繁了，歇一会儿")
		return
	}
	var req struct {
		AgentStyle string `json:"agent_style"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, 400, "格式错误")
		return
	}
	v := strings.TrimSpace(req.AgentStyle)
	if v != "simple" && v != "technical" {
		writeErr(w, 400, "只能是 simple 或 technical")
		return
	}
	if _, err := db.Exec(`UPDATE users SET agent_style=? WHERE id=?`, v, u.ID); err != nil {
		writeErr(w, 500, "保存失败")
		return
	}
	writeJSON(w, 200, map[string]any{"agent_style": v})
}

// avatarPathRe 合法的头像地址：必须是本站 /uploads/ 下、按月份分目录、
// 文件名是服务端生成的「时间戳_随机hex.扩展名」。
//
// 只查 strings.HasPrefix("/uploads/") 是不够的：
//
//	/uploads/../../data/amo.db     这种前缀对、路径穿到别处
//	/uploads/202612/x.html         前缀对、但根本不是图片
//
// 所以这里按上传端点实际生成的文件名格式做白名单匹配。
var avatarPathRe = regexp.MustCompile(`^/uploads/\d{6}/\d+_[0-9a-f]+\.(jpg|jpeg|png|gif|webp)$`)

// 昵称里不允许的字符：控制字符（含换行/制表）、以及会被用来伪装的零宽/双向覆盖字符。
// 主要不是为了防 XSS（前端全部 textContent 渲染），而是防止昵称里塞换行把界面撑坏、
// 或者用 U+202E 这类字符在列表里伪装成别人的名字。
func cleanNickname(s string) (string, bool) {
	s = strings.TrimSpace(s)
	var b strings.Builder
	for _, r := range s {
		if r == '\n' || r == '\r' || r == '\t' {
			continue // 换行直接丢掉，而不是拒绝——手滑粘贴也常见
		}
		if unicode.IsControl(r) || r == '\u200b' || r == '\u200c' || r == '\u200d' ||
			r == '\u202a' || r == '\u202b' || r == '\u202c' || r == '\u202d' || r == '\u202e' ||
			r == '\u2066' || r == '\u2067' || r == '\u2068' || r == '\u2069' || r == '\ufeff' {
			continue
		}
		b.WriteRune(r)
	}
	out := strings.TrimSpace(b.String())
	if out == "" {
		return "", false
	}
	if utf8.RuneCountInString(out) > 20 {
		out = string([]rune(out)[:20])
	}
	return out, true
}

// POST /api/session/cookie
//
// 附件（图片/文件）要求带身份，而 <img src> 只能靠 cookie —— 不是 Authorization 头。
// 用户如果是从 localStorage 恢复登录（cookie 过期了但 token 还在），图片就会全变破图。
// 所以启动时用现有 token 把 cookie 重新种一遍。
func handleRefreshCookie(w http.ResponseWriter, r *http.Request, u *User) {
	if tok := tokenOf(r); tok != "" {
		setTokenCookie(w, r, tok)
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func handleProfile(w http.ResponseWriter, r *http.Request, u *User) {
	// 改资料不是高频操作，限一下，别让人拿它刷库
	if !profileLimiter.allow("u:"+itoa(u.ID), 12, time.Minute) {
		writeErr(w, 429, "改得太频繁了，歇一会儿")
		return
	}
	var req struct {
		Nickname string `json:"nickname"`
		Avatar   string `json:"avatar"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, 400, "格式错误")
		return
	}
	nick, ok := cleanNickname(req.Nickname)
	if !ok {
		writeErr(w, 400, "昵称不能为空")
		return
	}
	// 头像只允许空（恢复成首字母）或站内上传的图片
	avatar := strings.TrimSpace(req.Avatar)
	if avatar != "" {
		if !avatarPathRe.MatchString(avatar) {
			writeErr(w, 400, "头像必须是自己上传的图片")
			return
		}
		// 再确认这个文件真的在磁盘上，别让人把任意路径写进资料里
		rel := strings.TrimPrefix(avatar, "/uploads/")
		if fi, err := os.Stat(filepath.Join(*dataDir, "uploads", filepath.FromSlash(rel))); err != nil || fi.IsDir() {
			writeErr(w, 400, "这张图已经不在了（附件保留 7 天），请重新上传")
			return
		}
	}
	if _, err := db.Exec(`UPDATE users SET nickname=?, avatar=? WHERE id=?`, nick, avatar, u.ID); err != nil {
		writeErr(w, 500, "保存失败")
		return
	}
	u.Nickname, u.Avatar = nick, avatar
	writeJSON(w, 200, map[string]any{"user": u})
}
