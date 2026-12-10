package main

// ratelimit.go —— 面向"外部不法分子"的几道闸门。
//
// 目标不是防自己人（水平越权可以接受），而是别被人打穿/打垮：
//   - 注册：邀请码可被暴力猜（按 IP 限次）
//   - 上传：任何账号都能把磁盘写满（按人按天限额）

import (
	"sync"
	"time"
)

// windowLimiter 滑动窗口限流：同一 key 在 win 内最多 max 次
type windowLimiter struct {
	mu    sync.Mutex
	marks map[string][]int64
}

// limiterMaxKeys 限流器最多记多少个 key。超过就说明有人在换 IP 刷，
// 直接拒新 key（宁可拒，也不让 map 把内存吃光）。
const limiterMaxKeys = 20000

func newWindowLimiter() *windowLimiter {
	w := &windowLimiter{marks: map[string][]int64{}}
	go w.sweepLoop() // 不管有没有人刷，每分钟清一次过期 key
	return w
}

// sweepLoop 定期清理：只在 4096 项以上才清的话，攻击者用大量不同 IP
// （IPv6 一个 /64 就能造出海量 key）能让 map 一直长下去。
func (w *windowLimiter) sweepLoop() {
	for range time.Tick(time.Minute) {
		w.sweep(180)
	}
}

func (w *windowLimiter) sweep(maxAgeSec int64) {
	cut := time.Now().Unix() - maxAgeSec
	w.mu.Lock()
	defer w.mu.Unlock()
	for k, v := range w.marks {
		if len(v) == 0 || v[len(v)-1] <= cut {
			delete(w.marks, k)
		}
	}
}

func (w *windowLimiter) allow(key string, max int, win time.Duration) bool {
	now := time.Now().Unix()
	cut := now - int64(win.Seconds())

	w.mu.Lock()
	defer w.mu.Unlock()

	// 新 key 且表已满：先清过期项，还满就拒这个新 key。
	// 宁可在被刷时拒掉陌生 IP，也不让 map 无上限涨（换 IP 刷就靠这个挡住）。
	if _, exists := w.marks[key]; !exists && len(w.marks) >= limiterMaxKeys {
		w.mu.Unlock()
		w.sweep(180)
		w.mu.Lock()
		if _, ok := w.marks[key]; !ok && len(w.marks) >= limiterMaxKeys {
			return false
		}
	}

	ts := w.marks[key]
	i := 0
	for ; i < len(ts) && ts[i] <= cut; i++ {
	}
	ts = ts[i:]
	if len(ts) >= max {
		w.marks[key] = ts
		return false
	}
	w.marks[key] = append(ts, now)
	return true
}

// 注册/邀请码尝试：同一 IP 10 分钟内最多 10 次（邀请码再猜也猜不出来）
var registerLimiter = newWindowLimiter()

// 未登录入口（登录/注册）按 IP 的粗闸门。
// apiLimiter 只挂在鉴权中间件之后，登录接口在拿到身份之前完全不受分钟级限流。
var anonLimiter = newWindowLimiter()

// 登录失败之外，给所有 API 一个很宽松的兜底：每人每分钟 600 次
var apiLimiter = newWindowLimiter()

// quotaStore 每人每天的上传额度（字节）
type quotaStore struct {
	mu   sync.Mutex
	day  string
	used map[int64]int64
}

func (q *quotaStore) take(userID, size, limit int64) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	d := time.Now().Format("20060102")
	if q.day != d {
		q.day = d
		q.used = map[int64]int64{} // 跨天清零
	}
	if q.used[userID]+size > limit {
		return false
	}
	q.used[userID] += size
	return true
}

// refund 上传失败时把额度退回去（占位了但没落盘）
func (q *quotaStore) refund(userID, size int64) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.used[userID] -= size
	if q.used[userID] < 0 {
		q.used[userID] = 0
	}
}

// 每人每天能传 500MB（自己人日常够用，把磁盘写满得先耗掉 500MB×人数）
const uploadDailyLimit = 500 << 20

var uploadQuota = &quotaStore{used: map[int64]int64{}}
