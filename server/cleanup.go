package main

// cleanup.go —— 附件"沙箱 + 保留期"。
//
// 聊天软件的附件只对"当时那几句话"有意义，堆几年就是纯占盘。策略：
//   - 附件全部落在 <data>/uploads/ 这个独立沙箱里，跟数据库、程序分开，
//     静态服务只读 + nosniff + CSP sandbox，永远不会被当成脚本执行
//   - 超过保留期（默认 7 天）按文件修改时间清理，删完把对应消息标记成"已过期"，
//     前端显示灰色的"文件已过期"，而不是给一个点不开的链接
//
// 为什么按 mtime 而不是消息时间：两者应当一致，但 mtime 是文件系统的真相，
// 复制/恢复备份后也不会出现"文件在但被判过期"的错杀。

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const uploadURLPrefix = "/uploads/"

// fileJanitor 定期扫沙箱，删掉过期附件。
type fileJanitor struct {
	dir   string
	ttl   time.Duration
	every time.Duration
}

func startFileJanitor(dir string, ttl, every time.Duration) *fileJanitor {
	j := &fileJanitor{dir: dir, ttl: ttl, every: every}
	if ttl <= 0 {
		log.Printf("附件保留期：永久（-file-ttl=0）")
		return j
	}
	if every <= 0 {
		every = time.Hour
	}
	log.Printf("附件保留期：%s（沙箱 %s，每 %s 清理一次）", ttl, dir, every)
	go func() {
		time.Sleep(5 * time.Second) // 启动先扫一次（可能停机好几天）
		j.sweep()
		for range time.Tick(every) {
			j.sweep()
		}
	}()
	return j
}

// sweep 返回删除的文件数
func (j *fileJanitor) sweep() int {
	if j.ttl <= 0 {
		return 0
	}
	cutoff := time.Now().Add(-j.ttl)
	var gone []string
	var freed int64

	_ = filepath.Walk(j.dir, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi == nil || fi.IsDir() {
			return nil
		}
		if fi.ModTime().After(cutoff) {
			return nil
		}
		if err := os.Remove(p); err != nil {
			log.Printf("清理失败 %s: %v", p, err)
			return nil
		}
		freed += fi.Size()
		// /uploads/202612/xxx.png 这种 URL 形态，跟消息里 body 存的完全一致
		rel, rerr := filepath.Rel(j.dir, p)
		if rerr == nil {
			gone = append(gone, uploadURLPrefix+filepath.ToSlash(rel))
		}
		return nil
	})

	// 删空的月份目录
	_ = filepath.Walk(j.dir, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi == nil || !fi.IsDir() || p == j.dir {
			return nil
		}
		if entries, e := os.ReadDir(p); e == nil && len(entries) == 0 {
			_ = os.Remove(p)
		}
		return nil
	})

	if n := markFilesExpired(gone); n > 0 {
		log.Printf("附件过期：消息标记 %d 条", n)
	}
	if len(gone) > 0 {
		log.Printf("附件清理：删除 %d 个文件，释放 %.1f MB", len(gone), float64(freed)/1024/1024)
		// 让磁盘闸门立刻反映真实占用，别等它 10 分钟重扫
		uploadsGuard.refund(freed)
	}
	return len(gone)
}

// markFilesExpired 把引用这些路径的消息标记为附件已过期。
// 分批 IN 查询，避免一次塞几千个参数触发 SQLite 变量上限。
func markFilesExpired(paths []string) int {
	if len(paths) == 0 {
		return 0
	}
	total := 0
	const batch = 200
	for i := 0; i < len(paths); i += batch {
		end := i + batch
		if end > len(paths) {
			end = len(paths)
		}
		chunk := paths[i:end]
		holes := make([]string, len(chunk))
		for k := range chunk {
			holes[k] = "?"
		}
		q := fmt.Sprintf(`UPDATE messages SET file_expired=1
			WHERE file_expired=0 AND body IN (%s)`, strings.Join(holes, ","))
		args := make([]any, len(chunk))
		for k, v := range chunk {
			args[k] = v
		}
		res, err := db.Exec(q, args...)
		if err != nil {
			log.Printf("标记过期失败: %v", err)
			continue
		}
		if n, _ := res.RowsAffected(); n > 0 {
			total += int(n)
		}
	}
	return total
}
