package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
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
	count map[string]int
	block map[string]int64
}

var attempts = &attemptStore{count: map[string]int{}, block: map[string]int64{}}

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
	a.mu.Lock()
	defer a.mu.Unlock()
	a.count[key]++
	if a.count[key] >= 5 {
		a.block[key] = time.Now().Unix() + 300
		a.count[key] = 0
	}
}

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
	var req loginReq
	if err := readJSON(r, &req); err != nil {
		writeErr(w, 400, "格式错误")
		return
	}
	req.Username = strings.TrimSpace(req.Username)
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
	writeJSON(w, 200, map[string]any{"user": u, "rooms": rooms, "users": users})
}

func handleProfile(w http.ResponseWriter, r *http.Request, u *User) {
	var req struct {
		Nickname string `json:"nickname"`
		Avatar   string `json:"avatar"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, 400, "格式错误")
		return
	}
	req.Nickname = strings.TrimSpace(req.Nickname)
	if n := utf8.RuneCountInString(req.Nickname); n < 1 || n > 20 {
		writeErr(w, 400, "昵称 1-20 个字")
		return
	}
	// 头像只允许空或站内上传的图片：否则可以塞外部地址（别人客户端会去加载，泄露 IP）
	req.Avatar = strings.TrimSpace(req.Avatar)
	if req.Avatar != "" && !strings.HasPrefix(req.Avatar, "/uploads/") {
		writeErr(w, 400, "头像只能用自己上传的图片")
		return
	}
	if _, err := db.Exec(`UPDATE users SET nickname=?, avatar=? WHERE id=?`, req.Nickname, req.Avatar, u.ID); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	u.Nickname, u.Avatar = req.Nickname, req.Avatar
	writeJSON(w, 200, map[string]any{"user": u})
}
