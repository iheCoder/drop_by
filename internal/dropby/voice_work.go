package dropby

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/tiktoken-go/tokenizer/codec"
)

// 委托本身是一次真人请求。由它恢复的旧研究只按这次委托交付，仍是研究。
func (w Work) voiceDelegation() bool {
	return w.voiceRequest != "" && w.voiceRequest == w.ID
}

// 初次入队和真正执行之前使用同一个时间点找真人原话。转写可能迟于委托到达，
// 后来切换话题说的新话则不能替换这次请求。
const voiceSource = `SELECT t.message_id FROM voice_turns t JOIN messages m ON m.id=t.message_id
 WHERE t.call_id=? AND m.author_id='user' AND (?=0 OR t.start_ms<=?) ORDER BY t.start_ms DESC,m.seq DESC LIMIT 1`

// client delegation 只给出委托号和通话时间，没有任务正文。先保存通话中双方的原话，
// 再用对应真人发言作为来由，交给既有的成员队列。任务与电话连接的生命周期分开。
func (s *Store) voiceWork(v voiceRecord, event liveEvent) (string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var id string
	err = tx.QueryRow("SELECT work_id FROM voice_requests WHERE call_id=? AND delegation=?", v.id, event.Delegation.ID).Scan(&id)
	if err == nil {
		return id, nil
	}
	if err != sql.ErrNoRows {
		return "", err
	}
	if err = s.flushVoice(tx, v); err != nil {
		return "", err
	}
	var source string
	err = tx.QueryRow(voiceSource, v.id, event.Offset, event.Offset).Scan(&source)
	if err != nil {
		return "", err
	}
	w := Work{ID: s.ids.New("work"), ConversationID: v.room, MemberID: v.member, Kind: "research", SourceID: source, Status: "pending", DueAt: time.Now().UnixMilli(), CreatedAt: now(),
		Reason: "语音通话中的请求"}
	// Live 只给委托编号，读者当时具体指哪一版、哪一段也要随同交给后台。
	if event.reading != "" {
		w.Reason += "\n" + event.reading
	}
	w.voiceRequest = w.ID
	if err = insertWork(tx, w); err != nil {
		return "", err
	}
	if _, err = tx.Exec("INSERT INTO voice_requests(call_id,delegation,work_id,offset_ms) VALUES(?,?,?,?)", v.id, event.Delegation.ID, w.ID, event.Offset); err != nil {
		return "", err
	}
	return w.ID, tx.Commit()
}

// 只有 reply 是给对方的答复。outcome 是内部结果，send_message 是角色另行选择
// 的文字或作品，二者都不自动转送语音。与工作完成同一事务，恢复不会再生成一次。
func (s *Store) saveVoiceReply(tx *sql.Tx, v voiceRecord, work string, out Outcome) error {
	var live bool
	if err := tx.QueryRow("SELECT state='live' FROM voice_calls WHERE id=? AND room=? AND member=?", v.id, v.room, v.member).Scan(&live); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO voice_replies(request_id,work_id,body,call_only,delivery) VALUES(?,?,?,?,'pending')
 ON CONFLICT(request_id,work_id) DO NOTHING`, out.voiceRequest, work, out.Reply, out.CallOnly); err != nil {
		return err
	}
	if live {
		return nil
	}
	return s.finishVoiceReplies(tx, v)
}

// 只处理尚未转达的答复。进度或作品不能代替最终答复，只有同一成员
// 在同一轮、同一工作里发到原私聊的相同正文才算交过。已经交给连接的答复
// 可能只听了一半，另在详情提供原文。只在电话说的内容不补发。
func (s *Store) finishVoiceReplies(tx *sql.Tx, v voiceRecord) error {
	rows, err := tx.Query(`SELECT r.request_id,r.work_id,r.body,r.call_only,
 EXISTS(SELECT 1 FROM messages m WHERE m.voice_request_id=r.request_id AND m.work_id=r.work_id AND m.author_id=? AND m.conversation_id=? AND m.body=r.body)
 FROM voice_replies r JOIN voice_requests q ON q.work_id=r.request_id
 WHERE q.call_id=? AND r.delivery='pending' ORDER BY r.rowid`, v.member, v.room, v.id)
	if err != nil {
		return err
	}
	defer rows.Close()
	type reply struct {
		request, work, body string
		only, shared        bool
	}
	var replies []reply
	for rows.Next() {
		var r reply
		if err = rows.Scan(&r.request, &r.work, &r.body, &r.only, &r.shared); err != nil {
			return err
		}
		replies = append(replies, r)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	rows.Close()
	for _, r := range replies {
		mode := "chat"
		switch {
		case r.only:
			mode = "call_only"
		case r.shared:
			mode = "shared"
		default:
			msg := Message{ID: s.ids.New("msg"), workID: r.work, voiceRequest: r.request, ConversationID: v.room, AuthorID: v.member, Body: r.body, CreatedAt: now()}
			if err = publishMessage(tx, msg); errors.Is(err, ErrStale) || errors.Is(err, errGroupArchived) {
				// 原聊天已暂停或归档时，仍须能结算并读到实际发生的通话。
				mode = "detail"
			} else if err != nil {
				return err
			}
		}
		if _, err = tx.Exec("UPDATE voice_replies SET delivery=? WHERE request_id=? AND work_id=?", mode, r.request, r.work); err != nil {
			return err
		}
	}
	return nil
}

// 先记下即将写出的答复，再写网络。通话刚好在这里结束时，不把同一份内容再发到私聊。
// Hub 只是唤醒，状态才决定是否需要交付，重复通知不会重播。
func (s *Store) voiceUpdates(ctx context.Context, conn *websocket.Conn, v voiceRecord) error {
	for {
		var work, body, delegation string
		err := s.db.QueryRowContext(ctx, `UPDATE voice_replies SET delivery='voice' WHERE rowid=(
 SELECT r.rowid FROM voice_replies r JOIN voice_requests q ON q.work_id=r.request_id
 WHERE q.call_id=? AND r.delivery='pending' ORDER BY r.rowid LIMIT 1)
 RETURNING work_id,body,(SELECT delegation FROM voice_requests q WHERE q.work_id=voice_replies.request_id)`, v.id).Scan(&work, &body, &delegation)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err = voiceUpdate(ctx, conn, delegation, "commentary", body); err != nil {
			return fmt.Errorf("转达工作 %s：%w", work, err)
		}
	}
}

func voiceUpdate(ctx context.Context, conn *websocket.Conn, delegation, kind, body string) error {
	// 单次追加上限为 500 tokens。长回复沿句末拆开，整篇作品仍在私聊。
	enc := codec.NewO200kBase()
	for body != "" {
		n := len(body)
		if n > liveAppendTokens {
			_, tokens, err := enc.Encode(body)
			if err != nil {
				return err
			}
			if len(tokens) > liveAppendTokens {
				n = len(strings.Join(tokens[:liveAppendTokens], ""))
				for n > 0 && !utf8.RuneStart(body[n]) {
					n--
				}
				if at := strings.LastIndexAny(body[:n], "。！？\n"); at >= 0 {
					_, width := utf8.DecodeRuneInString(body[at:])
					n = at + width
				}
			}
		}
		if n == 0 {
			return fmt.Errorf("语音结果无法分段")
		}
		var id any
		if delegation != "" {
			id = delegation
		}
		if err := wsjson.Write(ctx, conn, map[string]any{"type": "session." + kind + ".append", "delegation_id": id, "content": body[:n]}); err != nil {
			return err
		}
		body = body[n:]
	}
	return nil
}
