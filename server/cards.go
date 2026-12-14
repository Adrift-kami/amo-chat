package main

import (
	"encoding/json"
	"log"
	"strings"
)

// cards.go —— 选择卡 / 审批卡的「待答状态」落库。
//
// 以前卡片只在 bridge 进程内存里记着（pending dict），重启就丢，两个人同时点也没人管。
// 现在每张卡在 cards 表里一行：
//   - agent 发卡（meta.type=choice）时登记成 open；
//   - 用户点选项 = 一条带 reply_to 的普通消息，但服务端会先核对「正文正好是卡上
//     某个选项的 label」，再用条件 UPDATE 抢一次（open→answered）——抢到才算答。
//   - 抢不到（别人先答了）就告诉客户端这条没发出去，不落库。
//   - 抢到后把答案的 meta 记上 {question,label}，并在卡片 meta 里写 picked、广播 patch，
//     所有人的按钮随之置灰（刷新后也还在）。

type cardRow struct {
	MsgID     int64
	RoomID    int64
	Kind      string
	Question  string
	State     string
	ExpiresAt int64 // unix 秒，0 = 不过期
}

// expired 卡过没过期（过期后不再收答案）
func (c cardRow) expired(t int64) bool { return c.ExpiresAt > 0 && t >= c.ExpiresAt }

// cardOf 取这张卡（不管还开着没开）。不是卡（不在表里）→ ok=false。
func cardOf(cardMsgID, roomID int64) (cardRow, bool) {
	var c cardRow
	err := db.QueryRow(`SELECT msg_id,room_id,kind,question,state,expires_at FROM cards
		WHERE msg_id=? AND room_id=?`, cardMsgID, roomID).
		Scan(&c.MsgID, &c.RoomID, &c.Kind, &c.Question, &c.State, &c.ExpiresAt)
	if err != nil {
		return c, false
	}
	return c, true
}

// cardOptionMatch 正文是不是这张卡上某个选项的 label？是就返回选项 id。
// 不是（比如用户引用卡片随便说句话）就别当回答，让它走普通消息。
func cardOptionMatch(cardMsgID int64, body string) (string, bool) {
	var metaStr string
	if err := db.QueryRow(`SELECT meta FROM messages WHERE id=?`, cardMsgID).Scan(&metaStr); err != nil {
		return "", false
	}
	var mj struct {
		Options []struct {
			ID    string `json:"id"`
			Label string `json:"label"`
		} `json:"options"`
	}
	if json.Unmarshal([]byte(metaStr), &mj) != nil {
		return "", false
	}
	b := strings.TrimSpace(body)
	for _, op := range mj.Options {
		if op.Label != "" && strings.TrimSpace(op.Label) == b {
			return op.ID, true
		}
	}
	return "", false
}

// claimCard 首答生效：条件 UPDATE。false = 已经被别人先答了（或本来就不是卡）。
func claimCard(cardMsgID, userID int64) bool {
	res, err := db.Exec(`UPDATE cards SET state='answered', answered_by=?, answered_at=?
		WHERE msg_id=? AND state='open' AND (expires_at=0 OR expires_at>?)`, userID, now(), cardMsgID, now())
	if err != nil {
		log.Printf("claimCard(%d): %v", cardMsgID, err)
		return false
	}
	n, _ := res.RowsAffected()
	return n > 0
}

func setCardAnswerMsgID(cardMsgID, answerMsgID int64) {
	_, _ = db.Exec(`UPDATE cards SET answer_msg_id=? WHERE msg_id=?`, answerMsgID, cardMsgID)
}

// reopenCard 落库失败时把抢到的状态还回去，别让一张卡白白作废。
func reopenCard(cardMsgID int64) {
	_, _ = db.Exec(`UPDATE cards SET state='open', answered_by=0, answered_at=0 WHERE msg_id=?`, cardMsgID)
}

// setCardPicked 在卡片消息的 meta 里写 picked=<选项id> 并广播 patch ——
// 前端 makeChoiceBar 看到 picked 就把按钮置灰（刷新后从库里读，也还在）。
func setCardPicked(cardMsgID, roomID int64, optID string) {
	var metaStr string
	if err := db.QueryRow(`SELECT meta FROM messages WHERE id=?`, cardMsgID).Scan(&metaStr); err != nil {
		return
	}
	mj := map[string]any{}
	if json.Unmarshal([]byte(metaStr), &mj) != nil {
		return
	}
	mj["picked"] = optID
	b, err := json.Marshal(mj)
	if err != nil {
		return
	}
	if _, err := db.Exec(`UPDATE messages SET meta=? WHERE id=?`, string(b), cardMsgID); err != nil {
		log.Printf("setCardPicked(%d): %v", cardMsgID, err)
		return
	}
	if m, err := messageByID(cardMsgID); err == nil {
		if raw, e := json.Marshal(map[string]any{"t": "patch", "m": m}); e == nil {
			hub.broadcastRoom(roomID, raw)
		}
	}
}

// openCardsFor 房间里还开着的卡（别人发的），给 /api/agent/context 的「同事还在等」用。
// 只回最近一小时的，免得把陈年旧卡翻出来；也要守 join_msg 边界（刚进群的人看不到入群前的卡）
// 和撤回过滤（撤回的卡不算 waiting）。
func openCardsFor(roomID, excludeUserID int64) []map[string]any {
	out := []map[string]any{}
	rows, err := db.Query(`SELECT c.msg_id, COALESCE(u.nickname,''), c.question, c.kind, m.created_at
		FROM cards c
		JOIN messages m ON m.id = c.msg_id
		JOIN users u ON u.id = m.user_id
		WHERE c.room_id = ? AND c.state = 'open' AND m.user_id <> ? AND m.created_at > ?
		  AND m.revoked = 0 AND m.id > ? AND (c.expires_at = 0 OR c.expires_at > ?)
		ORDER BY c.msg_id DESC LIMIT 20`, roomID, excludeUserID, now()-3600, joinMsg(roomID, excludeUserID), now())
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var by, q, kind string
		var ts int64
		if rows.Scan(&id, &by, &q, &kind, &ts) != nil {
			continue
		}
		out = append(out, map[string]any{"msg_id": id, "by": by, "question": clipRunes(q, 200),
			"kind": kind, "age_sec": now() - ts})
	}
	return out
}

// choiceAnswerMeta 答案消息的 meta：把问题原文和选项一起记下，历史里才看得懂当时在问什么。
func choiceAnswerMeta(question, label string) string {
	mj := map[string]any{"type": "choice_answer", "question": clipRunes(question, 300), "label": label}
	b, _ := json.Marshal(mj)
	return string(b)
}

func clipRunes(s string, n int) string {
	rs := []rune(s)
	if len(rs) <= n {
		return s
	}
	return string(rs[:n]) + "…"
}

// insertCardMessage agent 发的选择卡：消息和 cards 登记**同一个事务** ——
// 少一步就会出现「消息在图里、但点按钮永远等不到状态」的卡。
// （SQLite 单连接，事务里不能再用 db.XXX，所以 commit 之后才 messageByID。）
func insertCardMessage(roomID, userID int64, kind, body string, replyTo int64, meta, cardKind string, expiresAt int64) (*Message, error) {
	ts := now()
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO messages(room_id,user_id,kind,body,created_at,reply_to,meta,origin)
		VALUES(?,?,?,?,?,?,?,?)`, roomID, userID, kind, body, ts, replyTo, meta, "agent")
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	if _, err := tx.Exec(`INSERT OR IGNORE INTO cards(msg_id,room_id,kind,question,state,expires_at)
		VALUES(?,?,?,?,'open',?)`, id, roomID, cardKind, body, expiresAt); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return messageByID(id)
}
