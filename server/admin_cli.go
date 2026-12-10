package main

// admin_cli.go —— 管理员开号/删号。
//
// 这个软件不开放注册，账号只能由卡密自己建：
//   ./amo-chat-linux -data ./data -new-user "朋友:密码123456:小明"
//   ./amo-chat-linux -data ./data -del-user "测试账号"
//
// 删除是"连根拔"：账号 + 它的消息 + 群成员关系 + 会话 + 好友关系一起清掉，
// 但不动它发的消息在别人眼里的历史？—— 不，消息一并删，避免留下"幽灵作者"。
// 管理员账号不允许删（防止把自己锁在外面）。

import (
	"fmt"
	"strings"

	"golang.org/x/crypto/bcrypt"
)

// createUserByAdmin 按 用户名:密码:昵称[:角色] 建号
func createUserByAdmin(spec string) (*User, error) {
	parts := strings.Split(spec, ":")
	if len(parts) < 3 {
		return nil, fmt.Errorf("格式应为 用户名:密码:昵称，收到 %q", spec)
	}
	username := strings.TrimSpace(parts[0])
	password := parts[1]
	nickname := strings.TrimSpace(parts[2])
	role := "user"
	if len(parts) >= 4 {
		r := strings.TrimSpace(parts[3])
		if r != "admin" && r != "user" {
			return nil, fmt.Errorf("角色只能是 admin 或 user，收到 %q", r)
		}
		role = r
	}

	if !usernameRe.MatchString(username) {
		return nil, fmt.Errorf("账号需 3-20 位字母、数字或下划线（%q 不合规）", username)
	}
	if len(password) < 8 || len(password) > 64 {
		return nil, fmt.Errorf("密码至少 8 位")
	}
	if n := len([]rune(nickname)); n < 1 || n > 20 {
		return nil, fmt.Errorf("昵称 1-20 个字")
	}
	if _, _, err := userAuthByName(username); err == nil {
		return nil, fmt.Errorf("账号 %s 已存在", username)
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return nil, err
	}
	u, err := createUser(username, nickname, string(hash))
	if err != nil {
		return nil, err
	}
	if role != "user" {
		if _, err := db.Exec(`UPDATE users SET role=? WHERE id=?`, role, u.ID); err != nil {
			return nil, err
		}
		if ru, e := userByID(u.ID); e == nil {
			u = ru
		}
	}
	return u, nil
}

// resetPassword 改密码（管理员用）。格式 用户名:新密码
//
// 密码是 bcrypt 哈希，读不出来；忘了只能这样重置。
// 不踢掉现有会话：他正用着的设备不该被登出，新设备用新密码登录即可。
func resetPassword(spec string) error {
	parts := strings.SplitN(spec, ":", 2)
	if len(parts) != 2 {
		return fmt.Errorf("格式应为 用户名:新密码，收到 %q", spec)
	}
	username := strings.TrimSpace(parts[0])
	password := parts[1]
	if len(password) < 8 || len(password) > 64 {
		return fmt.Errorf("密码至少 8 位")
	}
	var id int64
	if err := db.QueryRow(`SELECT id FROM users WHERE username=?`, username).Scan(&id); err != nil {
		return fmt.Errorf("没有这个账号：%s", username)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	if _, err := db.Exec(`UPDATE users SET pwd=? WHERE id=?`, string(hash), id); err != nil {
		return err
	}
	return nil
}

// deleteUserDeep 连根删除一个账号
func deleteUserDeep(username string) error {
	var id int64
	var role string
	err := db.QueryRow(`SELECT id, role FROM users WHERE username=?`, username).Scan(&id, &role)
	if err != nil {
		return fmt.Errorf("没有这个账号：%s", username)
	}
	if role == "admin" {
		return fmt.Errorf("不删管理员账号（防止把自己锁在外面）：%s", username)
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	stmts := []string{
		`DELETE FROM messages WHERE user_id=?`,
		`DELETE FROM members WHERE user_id=?`,
		`DELETE FROM sessions WHERE user_id=?`,
		`DELETE FROM friends WHERE a_id=? OR b_id=?`,
		`DELETE FROM users WHERE id=?`,
	}
	for _, q := range stmts {
		args := []any{id}
		if strings.Count(q, "?") == 2 {
			args = []any{id, id}
		}
		if _, err := tx.Exec(q, args...); err != nil {
			return fmt.Errorf("%s: %w", q, err)
		}
	}
	return tx.Commit()
}
