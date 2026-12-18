package main

import (
	"context"
	"embed"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

//go:embed web
var webFS embed.FS

var (
	listenAddr = flag.String("addr", ":8443", "listen address")
	dataDir    = flag.String("data", "data", "data directory")
	inviteOnly = flag.Bool("invite", true, "require an invite code to register")
	// 这类自用软件默认不开放注册：账号一律由管理员开
	openReg    = flag.Bool("register", false, "允许公开注册（默认关闭，账号由管理员分配）")
	newUsers   = flag.String("new-user", "", "建账号后退出，格式 用户名:密码:昵称，多个用逗号分隔")
	delUser    = flag.String("del-user", "", "删除账号（连同其消息/好友/会话）后退出")
	setPass    = flag.String("set-pass", "", "改密码后退出，格式 用户名:新密码（哈希不可逆，忘了只能重置）")
	genInvite  = flag.String("gen-invite", "", "create an invite code then exit")
	webDir     = flag.String("web", "", "serve frontend from this dir instead of the embedded copy")
	setRole    = flag.String("role", "", "设置用户角色后退出，格式 用户名:admin|user|agent")
	newAgent   = flag.String("new-agent", "", "建一个 agent 账号并打印 token，然后退出")
	tlsCert    = flag.String("tls-cert", "", "TLS 证书路径（配了就直接跑 HTTPS，不用反代）")
	tlsKey     = flag.String("tls-key", "", "TLS 私钥路径")
	maxConns   = flag.Int("max-conns", 512, "最大并发连接数（0=不限）")
	maxConnOne = flag.Int("max-conns-per-ip", 24, "单 IP 最大并发连接数（0=不限）")
	ipRPM      = flag.Int("ip-rpm", 600, "单 IP 每分钟最多请求数（0=不限）")
	maxUploads = flag.Int64("max-uploads-mb", 10*1024, "上传目录总上限 MB（0=不限，默认 10GB）")
	backupTo   = flag.String("backup", "", "把数据库热备份到指定文件后退出（不停服，VACUUM INTO）")
	fileTTL    = flag.Duration("file-ttl", 7*24*time.Hour, "附件保留期（到期自动从沙箱删除，0=永久）")
	maxFileMB  = flag.Int("max-file-mb", 50, "单个附件上限 MB（图片和文件共用，也会告诉前端）")
	fileSweep  = flag.Duration("file-sweep", time.Hour, "多久扫一次过期附件")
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
	// 热备份：VACUUM INTO 会把 WAL 里的内容一起写进去，得到一份干净的完整库
	if *backupTo != "" {
		if err := backupDB(*backupTo); err != nil {
			log.Fatalf("备份失败: %v", err)
		}
		_ = db.Close()
		log.Printf("已备份到 %s", *backupTo)
		return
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
	if *newUsers != "" {
		for _, spec := range strings.Split(*newUsers, ",") {
			spec = strings.TrimSpace(spec)
			if spec == "" {
				continue
			}
			u, err := createUserByAdmin(spec)
			if err != nil {
				log.Fatalf("建号失败: %v", err)
			}
			log.Printf("账号已建：用户名=%s 昵称=%s 角色=%s id=%d", u.Username, u.Nickname, u.Role, u.ID)
		}
		return
	}
	if *delUser != "" {
		for _, name := range strings.Split(*delUser, ",") {
			name = strings.TrimSpace(name)
			if name == "" {
				continue
			}
			if err := deleteUserDeep(name); err != nil {
				log.Fatalf("删号失败: %v", err)
			}
			log.Printf("账号已删（连同消息/会话/好友）：%s", name)
		}
		return
	}
	if *setPass != "" {
		for _, spec := range strings.Split(*setPass, ",") {
			spec = strings.TrimSpace(spec)
			if spec == "" {
				continue
			}
			if err := resetPassword(spec); err != nil {
				log.Fatalf("改密码失败: %v", err)
			}
			log.Printf("密码已重置：%s", strings.SplitN(spec, ":", 2)[0])
		}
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
	startRoutines() // 定时活：每 10 秒看一次到点的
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
	// 公开配置：前端用来做上传前的大小检查、显示限制，不含任何敏感信息
	mux.HandleFunc("GET /api/config", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{
			"max_file_mb":   *maxFileMB,
			"file_ttl_hr":   int64((*fileTTL).Hours()),
			"invite_only":   *inviteOnly,
			"register":      *openReg,
			"max_upload_mb": *maxUploads,
		})
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("POST /api/register", handleRegister)
	mux.HandleFunc("POST /api/login", handleLogin)
	mux.HandleFunc("POST /api/logout", auth(handleLogout))
	mux.HandleFunc("GET /api/me", auth(handleMe))
	mux.HandleFunc("POST /api/session/cookie", auth(handleRefreshCookie))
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
	mux.HandleFunc("POST /api/agent/typing", agentAuth(handleAgentTyping))
	mux.HandleFunc("POST /api/agent/trace", agentAuth(handleAgentTrace))
	mux.HandleFunc("POST /api/agent/route-log", agentAuth(handleAgentRouteLog))
	mux.HandleFunc("POST /api/rooms/route", auth(handleRoomRoute))
	mux.HandleFunc("POST /api/rooms/settings", auth(handleRoomSettings))
	mux.HandleFunc("POST /api/rooms/admin", auth(handleRoomAdmin))
	mux.HandleFunc("POST /api/rooms/kick", auth(handleRoomKick))
	mux.HandleFunc("POST /api/machines/pairing", auth(handleMachinePairing))
	mux.HandleFunc("POST /api/machines/pair", handleMachinePair)
	mux.HandleFunc("GET /api/machines", auth(handleMachines))
	mux.HandleFunc("POST /api/machines/delete", auth(handleMachineDelete))
	mux.HandleFunc("GET /api/machines/connect", handleMachineConnect)
	mux.HandleFunc("GET /api/agent/machines", agentAuth(handleAgentMachines))
	mux.HandleFunc("POST /api/agent/exec", agentAuth(handleAgentExec))
	mux.HandleFunc("POST /api/agent/fs/read", agentAuth(handleAgentFSRead))
	mux.HandleFunc("POST /api/agent/fs/write", agentAuth(handleAgentFSWrite))
	mux.HandleFunc("POST /api/agent/fs/list", agentAuth(handleAgentFSList))
	mux.HandleFunc("GET /api/agent/context", agentAuth(handleAgentContext))
	mux.HandleFunc("POST /api/agent/transcribe", agentAuth(handleAgentTranscribe))
	mux.HandleFunc("GET /api/routines", auth(handleRoutines))
	mux.HandleFunc("POST /api/routines", auth(handleRoutines))
	mux.HandleFunc("POST /api/routines/delete", auth(handleRoutineDelete))
	mux.HandleFunc("GET /api/agent/notes", agentAuth(handleAgentNotes))
	mux.HandleFunc("POST /api/agent/notes", agentAuth(handleAgentNotes))
	mux.HandleFunc("POST /api/agents/notes", auth(handleSetAgentNotes))
	mux.HandleFunc("POST /api/agents/connect-code", auth(handleAgentConnectCode))
	mux.HandleFunc("POST /api/bridge/connect", handleBridgeConnect)
	mux.HandleFunc("POST /api/bridge/heartbeat", agentAuth(handleBridgeHeartbeat))

	// 我的 AI 助手（谁都能建，建出来的只有自己能看见能用）
	mux.HandleFunc("GET /api/agents", auth(handleMyAgents))
	mux.HandleFunc("POST /api/agents", auth(handleMyAgents))
	mux.HandleFunc("POST /api/agents/update", auth(handleAgentUpdate))
	mux.HandleFunc("POST /api/agents/token", auth(handleAgentToken))
	mux.HandleFunc("POST /api/agents/delete", auth(handleAgentDelete))
	mux.HandleFunc("GET /api/agents/export", auth(handleAgentExport))
	mux.HandleFunc("POST /api/agents/import", auth(handleAgentImport))
	mux.HandleFunc("GET /api/rooms", auth(handleRooms))
	mux.HandleFunc("POST /api/rooms/dm", auth(handleDMRoom))
	mux.HandleFunc("POST /api/rooms/group", auth(handleGroupRoom))
	mux.HandleFunc("POST /api/rooms/members", auth(handleAddMembers))
	mux.HandleFunc("POST /api/rooms/hide", auth(handleHideRoom))
	mux.HandleFunc("GET /api/messages", auth(handleMessages))
	mux.HandleFunc("GET /api/feed", auth(handleFeed))
	mux.HandleFunc("GET /api/posts", auth(handlePosts))
	mux.HandleFunc("POST /api/posts", auth(handlePostCreate))
	mux.HandleFunc("POST /api/posts/delete", auth(handlePostDelete))
	mux.HandleFunc("POST /api/posts/like", auth(handlePostLike))
	mux.HandleFunc("POST /api/posts/comment", auth(handlePostComment))
	mux.HandleFunc("GET /api/posts/unread", auth(handlePostsUnread))
	mux.HandleFunc("POST /api/posts/seen", auth(handlePostsSeen))
	mux.HandleFunc("GET /api/search", auth(handleSearch))
	mux.HandleFunc("POST /api/upload", auth(handleUpload))
	mux.HandleFunc("POST /api/profile", auth(handleProfile))
	mux.HandleFunc("POST /api/style", auth(handleSetStyle))
	mux.HandleFunc("GET /ws", handleWS)
	mux.HandleFunc("/mcp", handleMCP) // MCP server（无状态 Streamable HTTP，见 mcp.go）
	mux.HandleFunc("GET /bridge/agent_bridge.py", handleBridgePy) // v0.65 标准接入：托管 bridge 脚本

	up := filepath.Join(*dataDir, "uploads")
	// 附件必须带身份：/<uploads/...> 是普通用户内容，不能匿名可取。
	// 浏览器 <img> 走同源 Cookie，脚本走 Authorization: Bearer，都从 tokenOf 取。
	mux.Handle("/uploads/", authMedia(cacheable(http.StripPrefix("/uploads/", filesOnly(up)))))

	if *webDir != "" {
		log.Printf("serving frontend from disk: %s", *webDir)
		mux.Handle("/", noCache(http.FileServer(http.Dir(*webDir))))
	} else {
		sub, err := fs.Sub(webFS, "web")
		must(err)
		mux.Handle("/", noCache(http.FileServer(http.FS(sub))))
	}

	// 上传目录总闸：启动先扫一遍，之后增量累加
	uploadsGuard.start(filepath.Join(*dataDir, "uploads"), *maxUploads<<20)
	// 附件沙箱的定期清理（保留期到了就删，顺手把消息标成"已过期"）
	startFileJanitor(filepath.Join(*dataDir, "uploads"), *fileTTL, *fileSweep)

	// 中间件链：panic 兜底 → 安全头 → 单 IP 限速 → 访问日志
	var h http.Handler = withLog(mux)
	if *ipRPM > 0 {
		h = ipRateLimit(h, *ipRPM)
	}
	h = securityHeaders(h)
	h = recoverMW(h)

	srv := &http.Server{
		Addr:    *listenAddr,
		Handler: h,
		// 慢速攻击（slowloris）主要靠这个：头必须在 10 秒内到齐
		ReadHeaderTimeout: 10 * time.Second,
		// 整个请求（含 50MB 上传）给 15 分钟，别让一个连接无限挂着
		ReadTimeout: 15 * time.Minute,
		// 长轮询最长 55 秒，写超时给到 90 秒；WS 升级后不受影响
		WriteTimeout:   90 * time.Second,
		IdleTimeout:    90 * time.Second,
		MaxHeaderBytes: 32 << 10,
	}

	ln, err := net.Listen("tcp", *listenAddr)
	if err != nil {
		log.Fatalf("listen: %v", err)
	}
	// 连接闸门：总连接数 + 单 IP 连接数，超了直接关，连 HTTP 层都不进
	if *maxConns > 0 || *maxConnOne > 0 {
		ln = newConnLimiter(ln, int64(*maxConns), int64(*maxConnOne))
	}

	// 优雅关闭：收到 SIGTERM/SIGINT 先停止收新连接，再关库（让 WAL 落盘）
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		log.Printf("收到退出信号，正在收尾…")
		shut, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		_ = srv.Shutdown(shut)
	}()

	mode := "HTTP"
	if *tlsCert != "" && *tlsKey != "" {
		mode = "HTTPS"
	}
	log.Printf("amo-chat 启动：%s %s  数据=%s  开放注册=%v  邀请码=%v  连接上限=%d/%d  单IP限速=%d/min  上传总上限=%dMB",
		mode, *listenAddr, *dataDir, *openReg, *inviteOnly, *maxConns, *maxConnOne, *ipRPM, *maxUploads)

	if *tlsCert != "" && *tlsKey != "" {
		err = srv.ServeTLS(ln, *tlsCert, *tlsKey)
	} else {
		err = srv.Serve(ln)
	}
	if err != nil && err != http.ErrServerClosed {
		log.Fatalf("serve: %v", err)
	}
	_ = db.Close()
	log.Printf("已退出")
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
		if r.URL.Path == "/api/feed" {
			// 手机后台服务的每次长轮询都记 query：cursor/timeout/v(版本)/fg(是否前台)
			// token 走 header，不在这里，可以放心打
			log.Printf("%s %s ?%s %s", r.Method, r.URL.Path, r.URL.RawQuery,
				time.Since(start).Round(time.Millisecond))
			return
		}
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

// cacheable 给附件加缓存头。
// 曾经是一年 immutable —— 但附件只保留 7 天（-file-ttl），
// 让浏览器和中间层把它当永久资源缓存，等于 7 天后服务端删了、客户端还留着。
// 现在只允许浏览器私有缓存 1 小时，且不许共享缓存（private）存。
func cacheable(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, max-age=3600")
		// 同一个 URL 对不同用户的可见性不同，让缓存按凭据分桶
		w.Header().Add("Vary", "Cookie")
		w.Header().Add("Vary", "Authorization")
		next.ServeHTTP(w, r)
	})
}

// authMedia 只做身份校验，刻意不复用 auth()：
// auth() 里挂着 apiLimiter（单账号 600 次/分钟），一个聊天页正文几十张图
// 会跟接口调用抢同一份预算，图会被卡成 429。附件用自己的口径。
func authMedia(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := tokenOf(r)
		if tok == "" {
			mediaDenied(w)
			return
		}
		if _, err := userByToken(tok); err != nil {
			if _, aerr := userByAgentToken(tok); aerr != nil {
				mediaDenied(w)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func mediaDenied(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.Error(w, "请先登录", http.StatusUnauthorized)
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

// clipUA 把 User-Agent 截短，日志里看得下
func clipUA(s string) string {
	if len(s) > 40 {
		return s[:40] + "…"
	}
	return s
}
