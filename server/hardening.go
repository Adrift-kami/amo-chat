package main

// hardening.go —— 上公网才会用到的那些闸门。
//
// 局域网里这些都无所谓，公网上是常规打法：
//   慢速连接耗光 socket、单 IP 狂刷接口、WS 灌消息、长轮询堆 goroutine、上传把磁盘写满。
//
// 设计原则：**宁可拒绝，不要拖垮**。被限的一律给 429/直接断开，绝不排队等。

import (
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ---------------------------------------------------------------- 连接闸门

// connLimiter 限制总连接数和单 IP 连接数。
// 每个 keep-alive 连接占一个位；超了直接 Close，连 HTTP 层都不进。
type connLimiter struct {
	inner  net.Listener
	total  int64
	byIP   map[string]int64
	mu     sync.Mutex
	maxAll int64
	maxOne int64
}

type watchedConn struct {
	net.Conn
	l    *connLimiter
	ip   string
	once sync.Once
}

func (c *watchedConn) Close() error {
	c.once.Do(func() { c.l.release(c.ip) })
	return c.Conn.Close()
}

func newConnLimiter(inner net.Listener, maxAll, maxOne int64) *connLimiter {
	return &connLimiter{inner: inner, byIP: map[string]int64{}, maxAll: maxAll, maxOne: maxOne}
}

func hostOnly(addr net.Addr) string {
	if addr == nil {
		return ""
	}
	h, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		return addr.String()
	}
	return h
}

func (l *connLimiter) take(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.maxAll > 0 && l.total >= l.maxAll {
		return false
	}
	if l.maxOne > 0 && l.byIP[ip] >= l.maxOne {
		return false
	}
	l.total++
	l.byIP[ip]++
	return true
}

func (l *connLimiter) release(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.total--
	if l.byIP[ip] <= 1 {
		delete(l.byIP, ip)
	} else {
		l.byIP[ip]--
	}
}

func (l *connLimiter) Accept() (net.Conn, error) {
	for {
		c, err := l.inner.Accept()
		if err != nil {
			return nil, err
		}
		ip := hostOnly(c.RemoteAddr())
		if l.take(ip) {
			return &watchedConn{Conn: c, l: l, ip: ip}, nil
		}
		_ = c.Close() // 满了就别占坑
	}
}

func (l *connLimiter) Close() error { return l.inner.Close() }

func (l *connLimiter) Addr() net.Addr { return l.inner.Addr() }

// ---------------------------------------------------------------- 单 IP 接口限速

// ipRateLimit 每个 IP 每分钟最多 max 次请求（不分接口）。
// 正常聊天一秒几次顶天了，600 次/分钟对正常用户是天文数字，对脚本是硬墙。
func ipRateLimit(next http.Handler, max int) http.Handler {
	lim := newWindowLimiter()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			next.ServeHTTP(w, r)
			return
		}
		if !lim.allow(rateKey(r), max, time.Minute) {
			w.Header().Set("Retry-After", "60")
			writeErr(w, http.StatusTooManyRequests, "请求太频繁")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ---------------------------------------------------------------- 上传总闸

// diskGuard 上传目录总大小上限：按人限了 500MB，但人多起来照样能撑爆磁盘。
// 启动时扫一遍，之后每次上传累加；每 10 分钟重扫一次纠正漂移。
type diskGuard struct {
	mu    sync.Mutex
	used  int64
	limit int64
	dir   string
}

// uploadsGuard 全局上传目录闸门
var uploadsGuard = &diskGuard{}

func (d *diskGuard) scan() {
	var sum int64
	_ = filepath.Walk(d.dir, func(_ string, fi os.FileInfo, err error) error {
		if err == nil && fi.Mode().IsRegular() {
			sum += fi.Size()
		}
		return nil
	})
	d.mu.Lock()
	d.used = sum
	d.mu.Unlock()
}

func (d *diskGuard) start(dir string, limit int64) {
	d.dir = dir
	d.limit = limit
	d.scan()
	if limit > 0 {
		go func() {
			for range time.Tick(10 * time.Minute) {
				d.scan()
			}
		}()
	}
}

// reserve 先占位再写：返回 false 就别写了
func (d *diskGuard) reserve(size int64) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.limit > 0 && d.used+size > d.limit {
		return false
	}
	d.used += size
	return true
}

func (d *diskGuard) refund(size int64) {
	d.mu.Lock()
	d.used -= size
	d.mu.Unlock()
}

// ---------------------------------------------------------------- 中间件

// recoverMW 兜住 handler 里的 panic：给客户端 500，服务本身继续活。
func recoverMW(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				log.Printf("panic %s %s: %v", r.Method, r.URL.Path, v)
				writeErr(w, http.StatusInternalServerError, "服务器开小差了")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// securityHeaders 几个便宜但有用的头。
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "SAMEORIGIN")
		h.Set("Referrer-Policy", "no-referrer")
		// 前端是纯静态 + 一个 app.js，不需要 eval/inline 脚本
		if strings.HasPrefix(r.URL.Path, "/uploads/") {
			h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
		} else {
			h.Set("Content-Security-Policy",
				"default-src 'self'; img-src 'self' data: blob:; media-src 'self'; "+
					"style-src 'self' 'unsafe-inline'; script-src 'self'; connect-src 'self' ws: wss:; "+
					"frame-ancestors 'self'; base-uri 'none'; form-action 'self'")
		}
		next.ServeHTTP(w, r)
	})
}

// ---------------------------------------------------------------- WS 灌消息闸

// msgPace 每条连接最多 burst 条 / win 秒。超了直接断开——正常聊天够用，
// 脚本刷屏会在几秒内撞墙。
type msgPace struct {
	mu    sync.Mutex
	marks []int64
	burst int
	win   int64
}

func newMsgPace(burst int, win time.Duration) *msgPace {
	return &msgPace{burst: burst, win: int64(win.Seconds())}
}

func (p *msgPace) allow() bool {
	now := time.Now().Unix()
	cut := now - p.win
	p.mu.Lock()
	defer p.mu.Unlock()
	i := 0
	for ; i < len(p.marks) && p.marks[i] <= cut; i++ {
	}
	p.marks = p.marks[i:]
	if len(p.marks) >= p.burst {
		return false
	}
	p.marks = append(p.marks, now)
	return true
}

// profileLimiter 改昵称/头像的频率上限
var profileLimiter = newWindowLimiter()

// userMsgLimiter 按用户算的发消息上限（跨连接，重连不清零）
var userMsgLimiter = newWindowLimiter()

// ---------------------------------------------------------------- 长轮询并发

// pollGuard 长轮询会挂住 goroutine，一个 token 开几百个就能把内存堆起来。
type pollGuard struct {
	global  int64
	maxGlob int64
	maxPer  int64
	byUser  map[int64]int64
	mu      sync.Mutex
}

// agentPolls 长轮询并发闸门
var agentPolls = &pollGuard{maxGlob: 200, maxPer: 4}

// 后台通知服务的长轮询：一台设备一条，正常不会超过。
// 给得比 agent 松一点（手机可能在后台重连几次），但仍有上限防止被刷。
var feedPolls = &pollGuard{maxGlob: 300, maxPer: 3}

func (p *pollGuard) enter(userID int64) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.byUser == nil {
		p.byUser = map[int64]int64{}
	}
	if p.maxGlob > 0 && atomic.LoadInt64(&p.global) >= p.maxGlob {
		return false
	}
	if p.maxPer > 0 && p.byUser[userID] >= p.maxPer {
		return false
	}
	atomic.AddInt64(&p.global, 1)
	p.byUser[userID]++
	return true
}

func (p *pollGuard) leave(userID int64) {
	p.mu.Lock()
	if p.byUser[userID] <= 1 {
		delete(p.byUser, userID)
	} else {
		p.byUser[userID]--
	}
	p.mu.Unlock()
	atomic.AddInt64(&p.global, -1)
}

// ---------------------------------------------------------------- 群慢速模式
// 照 tailchat SlowModeSettings（client/web/src/components/modals/GroupPanel/SlowModeSettings.tsx）：
// 「限制成员的发送频率 / 每位成员独立计数，系统消息和机器人不受限制」。
// 群主、群管理员、站管理员和 agent 都不受限；只拦普通成员在群里发消息（按 (房间, 人) 记时间窗）。
type slowBucket struct {
	times []int64
}

var (
	slowMu      sync.Mutex
	slowBuckets = map[string]*slowBucket{}
)

// roomSlowClock 读群选项：窗口秒数 + 窗口内最多几条（0 表示没开）
func roomSlowClock(roomID int64) (int, int) {
	var sec, max int
	_ = db.QueryRow(`SELECT slow_interval, slow_max FROM rooms WHERE id=?`, roomID).Scan(&sec, &max)
	return sec, max
}

func slowSpanText(sec int) string {
	if sec%60 == 0 {
		return itoa(int64(sec/60)) + " 分钟"
	}
	return itoa(int64(sec)) + " 秒"
}

// slowModeBlocked：true = 这条被慢速模式拦了，msg 是给用户的提示
func slowModeBlocked(roomID int64, u *User) (bool, string) {
	sec, max := roomSlowClock(roomID)
	if sec <= 0 || max <= 0 || u == nil {
		return false, ""
	}
	if u.IsAgent() || u.IsAdmin() {
		return false, ""
	}
	if rm, err := roomByID(roomID); err == nil && (rm.Owner == u.ID || isRoomAdmin(roomID, u.ID)) {
		return false, ""
	}
	nowSec := now()
	key := itoa(roomID) + ":" + itoa(u.ID)
	slowMu.Lock()
	defer slowMu.Unlock()
	if len(slowBuckets) > 5000 {
		// 只清掉窗口早就过期的桶（最长窗口 3600 秒），还在窗口内的计数保留
		for k, v := range slowBuckets {
			if len(v.times) == 0 || nowSec-v.times[len(v.times)-1] > 3600 {
				delete(slowBuckets, k)
			}
		}
	}
	b := slowBuckets[key]
	if b == nil {
		b = &slowBucket{}
		slowBuckets[key] = b
	}
	keep := b.times[:0]
	for _, t := range b.times {
		if nowSec-t < int64(sec) {
			keep = append(keep, t)
		}
	}
	b.times = keep
	if len(b.times) >= max {
		return true, "慢速模式：每 " + slowSpanText(sec) + "最多发 " + itoa(int64(max)) + " 条，歇一会儿再发"
	}
	b.times = append(b.times, nowSec)
	return false, ""
}
