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

func newWindowLimiter() *windowLimiter {
	return &windowLimiter{marks: map[string][]int64{}}
}

func (w *windowLimiter) allow(key string, max int, win time.Duration) bool {
	now := time.Now().Unix()
	cut := now - int64(win.Seconds())
	w.mu.Lock()
	defer w.mu.Unlock()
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
	// 顺手清一下别让 map 无限长（只在有一定量时做）
	if len(w.marks) > 4096 {
		for k, v := range w.marks {
			if len(v) == 0 || v[len(v)-1] <= cut {
				delete(w.marks, k)
			}
		}
	}
	return true
}

// 注册/邀请码尝试：同一 IP 10 分钟内最多 10 次（邀请码再猜也猜不出来）
var registerLimiter = newWindowLimiter()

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
