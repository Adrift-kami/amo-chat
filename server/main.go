package main

import (
	"context"
	"embed"
	"flag"
	"io/fs"
	"log"
	"net/http"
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
	setRole    = flag.String("role", "", "设置用户角色后退出，格式 用户名:admin 或 用户名:user")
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

	if *setRole != "" {
		parts := strings.SplitN(*setRole, ":", 2)
		if len(parts) != 2 || (parts[1] != "admin" && parts[1] != "user") {
			log.Fatalf("-role 格式：用户名:admin 或 用户名:user")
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
	mux.HandleFunc("GET /api/rooms", auth(handleRooms))
	mux.HandleFunc("POST /api/rooms/dm", auth(handleDMRoom))
	mux.HandleFunc("POST /api/rooms/group", auth(handleGroupRoom))
	mux.HandleFunc("POST /api/rooms/members", auth(handleAddMembers))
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

// filesOnly 只发真实存在的文件：目录请求一律 404，避免 /uploads/202612/ 被列出全部图片。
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
		u, err := userByToken(tokenOf(r))
		if err != nil {
			writeErr(w, http.StatusUnauthorized, "请先登录")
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
