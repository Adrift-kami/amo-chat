package main

import (
	"context"
	"embed"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

//go:embed web
var webFS embed.FS

var (
	listenAddr = flag.String("addr", ":8443", "listen address")
	dataDir    = flag.String("data", "data", "data directory")
	inviteOnly = flag.Bool("invite", true, "require an invite code to register")
	genInvite  = flag.String("gen-invite", "", "create an invite code then exit")
	webDir     = flag.String("web", "", "serve frontend from this dir instead of the embedded copy")
	setRole    = flag.String("role", "", "设置用户角色后退出，格式 用户名:admin|user|agent")
	newAgent   = flag.String("new-agent", "", "建一个 agent 账号并打印 token，然后退出")
	// 在反向代理（Caddy/Nginx）后面时打开：限流和登录锁定按真实客户端 IP 算
	trustProxy = flag.Bool("trust-proxy", false, "在反向代理后面时从 X-Forwarded-For 取真实 IP（仅用于限流）")
)

var hub *Hub

func itoa(i int64) string { return strconv.FormatInt(i, 10) }

func main() {
	flag.Parse()
	must(os.MkdirAll(*dataDir, 0o755))
	must(os.MkdirAll(filepath.Join(*dataDir, "uploads"), 0o755))
	if err := openDB(filepath.Join(*dataDir, "amo.db")); err != nil {
		log.Fatalf("open db: %v", err)
	}

	if *newAgent != "" {
		// AI 默认归最早的管理员所有；没有管理员就归属 0（谁都看不到，需要再改）
		var owner int64
		_ = db.QueryRow(`SELECT id FROM users WHERE role='admin' ORDER BY id LIMIT 1`).Scan(&owner)
		if owner == 0 {
			log.Printf("警告：系统里还没有管理员，这个 AI 不属于任何人，谁都看不到它")
		}
		ag, tok, err := createAgent(owner, *newAgent)
		if err != nil {
			log.Fatalf("创建 agent 失败: %v", err)
		}
		log.Printf("agent 已创建：昵称=%s 用户名=%s id=%d 归属=%d", ag.Nickname, ag.Username, ag.ID, owner)
		fmt.Println(tok)
		return
	}
	if *setRole != "" {
		parts := strings.SplitN(*setRole, ":", 2)
		if len(parts) != 2 || (parts[1] != "admin" && parts[1] != "user" && parts[1] != "agent") {
			log.Fatalf("-role 格式：用户名:admin、用户名:user 或 用户名:agent")
		}
		res, err := db.Exec(`UPDATE users SET role=? WHERE username=?`, parts[1], parts[0])
		if err != nil {
			log.Fatalf("改角色失败: %v", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			log.Fatalf("没有这个用户: %s", parts[0])
		}
		log.Printf("%s 的角色已改为 %s", parts[0], parts[1])
		return
	}
	if *genInvite != "" {
		if err := newInvite(*genInvite); err != nil {
			log.Fatalf("create invite: %v", err)
		}
		log.Printf("invite created: %s", *genInvite)
		return
	}

	hub = newHub()
	// agent 靠接口活动算在线，没人动就标离线
	go func() {
		t := time.NewTicker(20 * time.Second)
		defer t.Stop()
		for range t.C {
			hub.sweepAgents()
		}
	}()
	go hub.run()
	pruneSessions()
	go func() {
		for {
			time.Sleep(6 * time.Hour)
			pruneSessions()
		}
	}()

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/register", handleRegister)
	mux.HandleFunc("POST /api/login", handleLogin)
	mux.HandleFunc("POST /api/logout", auth(handleLogout))
	mux.HandleFunc("GET /api/me", auth(handleMe))
	mux.HandleFunc("GET /api/users", auth(handleUsers))
	mux.HandleFunc("GET /api/friends", auth(handleFriends))
	mux.HandleFunc("POST /api/friends/request", auth(handleFriendRequest))
	mux.HandleFunc("POST /api/friends/accept", auth(handleFriendAccept))
	mux.HandleFunc("POST /api/friends/reject", auth(handleFriendReject))
	mux.HandleFunc("POST /api/friends/remove", auth(handleFriendRemove))

	// agent（AI）专用接口：用 agent_token 认证
	mux.HandleFunc("GET /api/agent/me", agentAuth(handleAgentMe))
	mux.HandleFunc("GET /api/agent/rooms", agentAuth(handleAgentRooms))
	mux.HandleFunc("GET /api/agent/messages", agentAuth(handleAgentMessages))
	mux.HandleFunc("GET /api/agent/poll", agentAuth(handleAgentPoll))
	mux.HandleFunc("POST /api/agent/send", agentAuth(handleAgentSend))
	mux.HandleFunc("POST /api/agent/read", agentAuth(handleAgentRead))

	// 我的 AI 助手（谁都能建，建出来的只有自己能看见能用）
	mux.HandleFunc("GET /api/agents", auth(handleMyAgents))
	mux.HandleFunc("POST /api/agents", auth(handleMyAgents))
	mux.HandleFunc("POST /api/agents/update", auth(handleAgentUpdate))
	mux.HandleFunc("POST /api/agents/token", auth(handleAgentToken))
	mux.HandleFunc("POST /api/agents/delete", auth(handleAgentDelete))
	mux.HandleFunc("GET /api/rooms", auth(handleRooms))
	mux.HandleFunc("POST /api/rooms/dm", auth(handleDMRoom))
	mux.HandleFunc("POST /api/rooms/group", auth(handleGroupRoom))
	mux.HandleFunc("POST /api/rooms/members", auth(handleAddMembers))
	mux.HandleFunc("POST /api/rooms/hide", auth(handleHideRoom))
	mux.HandleFunc("GET /api/messages", auth(handleMessages))
	mux.HandleFunc("GET /api/search", auth(handleSearch))
	mux.HandleFunc("POST /api/upload", auth(handleUpload))
	mux.HandleFunc("POST /api/profile", auth(handleProfile))
	mux.HandleFunc("GET /ws", handleWS)

	up := filepath.Join(*dataDir, "uploads")
	mux.Handle("/uploads/", cacheable(http.StripPrefix("/uploads/", filesOnly(up))))

	if *webDir != "" {
		log.Printf("serving frontend from disk: %s", *webDir)
		mux.Handle("/", noCache(http.FileServer(http.Dir(*webDir))))
	} else {
		sub, err := fs.Sub(webFS, "web")
		must(err)
		mux.Handle("/", noCache(http.FileServer(http.FS(sub))))
	}

	srv := &http.Server{
		Addr:              *listenAddr,
		Handler:           withLog(mux),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	log.Printf("amo-chat listening on %s, data=%s", *listenAddr, *dataDir)
	log.Fatal(srv.ListenAndServe())
}

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func withLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/uploads/") || r.URL.Path == "/ws" {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		next.ServeHTTP(w, r)
		log.Printf("%s %s %s", r.Method, r.URL.Path, time.Since(start).Round(time.Millisecond))
	})
}

func noCache(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
		next.ServeHTTP(w, r)
	})
}

// 只有这几种图片允许浏览器就地显示；其他一律当下载，防止 html/svg 之类在站内被执行
var inlineExt = map[string]bool{
	".jpg": true, ".jpeg": true, ".png": true, ".gif": true, ".webp": true,
}

// contentDisposition 生成安全的下载头：ASCII 兜底 + RFC5987 的 UTF-8 文件名
func contentDisposition(name string) string {
	name = safeFileName(name)
	if name == "" {
		name = "文件"
	}
	fallback := strings.Map(func(r rune) rune {
		if r < 32 || r > 126 || r == '"' || r == '\\' {
			return '_'
		}
		return r
	}, name)
	return fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, fallback, url.PathEscape(name))
}

// filesOnly 只发真实存在的文件：目录请求一律 404，避免 /uploads/202612/ 被列出全部文件。
// 文件名带随机串，知道完整 URL 才能取到。
func filesOnly(root string) http.Handler {
	fs := http.FileServer(http.Dir(root))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" || strings.HasSuffix(r.URL.Path, "/") {
			http.NotFound(w, r)
			return
		}
		full := filepath.Join(root, filepath.FromSlash(path.Clean("/"+r.URL.Path)))
		if fi, err := os.Stat(full); err != nil || fi.IsDir() {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if !inlineExt[strings.ToLower(filepath.Ext(full))] {
			// 非图片：强制下载 + 用 ?name= 里的原始文件名
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Disposition", contentDisposition(r.URL.Query().Get("name")))
		}
		fs.ServeHTTP(w, r)
	})
}

func cacheable(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		next.ServeHTTP(w, r)
	})
}

type ctxKey int

const userKey ctxKey = 1

func tokenOf(r *http.Request) string {
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		return strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
	}
	if c, err := r.Cookie("amo_token"); err == nil && c.Value != "" {
		return c.Value
	}
	return r.URL.Query().Get("token")
}

func auth(next func(http.ResponseWriter, *http.Request, *User)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok := tokenOf(r)
		u, err := userByToken(tok)
		if err != nil {
			// agent 用同一个 token 也能走普通接口：AI 只学一套鉴权就够
			if ag, aerr := userByAgentToken(tok); aerr == nil {
				u, err = ag, nil
			}
		}
		if err != nil {
			writeErr(w, http.StatusUnauthorized, "请先登录")
			return
		}
		// 兜底限速：单个账号每分钟最多 600 次接口调用（正常用远达不到）
		if !apiLimiter.allow(u.Username, 600, time.Minute) {
			writeErr(w, http.StatusTooManyRequests, "请求太频繁")
			return
		}
		ctx := context.WithValue(r.Context(), userKey, u)
		next(w, r.WithContext(ctx), u)
	}
}

func currentUser(r *http.Request) *User {
	u, _ := r.Context().Value(userKey).(*User)
	return u
}
