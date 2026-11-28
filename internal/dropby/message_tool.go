package dropby

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"strings"
)

// 单条沿用原回执。多条保留首条预览供现有动态使用，同时按发送顺序返回全部 ID。
type sendReceipt struct {
	ConversationID string   `json:"conversation_id"`
	MessageID      string   `json:"message_id"`
	Message        string   `json:"message"`
	MessageIDs     []string `json:"message_ids,omitempty"`
}

func (t *Toolbox) sendMessage(ctx context.Context, c Conversation, m Member, w Work, call ToolCall, target string, bodies []string, reply string, evidence []string, notify bool) (any, error) {
	if target == "" {
		target = c.ID
	}
	if len(bodies) == 0 {
		return nil, fmt.Errorf("消息不能为空")
	}
	for _, body := range bodies {
		if strings.TrimSpace(body) == "" {
			return nil, fmt.Errorf("消息不能为空")
		}
	}
	var destination Conversation
	var err error
	if target == "" {
		destination, err = t.Store.CreateConversation(m.Name, "direct", []string{m.ID}, t.Config.ExploreInterval)
	} else {
		destination, err = t.Store.accessibleConversation(m.ID, target)
	}
	if err != nil {
		return nil, err
	}
	if destination.DiscussionPaused {
		return nil, fmt.Errorf("目标聊天已暂停发言")
	}

	// 首条沿用旧 ID，后续气泡以同一调用内的位置区分。同文也可以是两条独立消息。
	base := sentMessageID(w, m, call)
	ids := make([]string, len(bodies))
	reused := make([]bool, len(bodies))
	receipt := sendReceipt{ConversationID: destination.ID, MessageID: base}
	err = t.Store.Guard(destination.ID, destination.Revision, func(tx *sql.Tx) error {
		for i, body := range bodies {
			if err := ctx.Err(); err != nil {
				return err
			}
			id := base
			if i > 0 {
				id = fmt.Sprintf("%s_%d", base, i+1)
			}
			ids[i] = id
			var savedBody string
			err := tx.QueryRow(`SELECT body FROM messages WHERE id=?`, id).Scan(&savedBody)
			switch err {
			case nil:
				body, reused[i] = savedBody, true
			case sql.ErrNoRows:
				msg := Message{workID: w.ID, ID: id, ConversationID: destination.ID, AuthorID: m.ID, Body: body, ReplyTo: reply, Evidence: evidence, Notify: notify, CreatedAt: now()}
				if err := publishMessage(tx, msg); err != nil {
					return err
				}
				if destination.ID != c.ID || directedWork(w) {
					if err := wakeConversation(tx, msg, w); err != nil {
						return err
					}
				}
			default:
				return err
			}
			if i == 0 {
				receipt.Message = body
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(ids) > 1 {
		receipt.MessageIDs = ids
	}
	// 一次提交后群聊才能读到整批；测光仍逐条记录真实的消息与目的地。
	for i, id := range ids {
		noteSentMessage(ctx, m.ID, c.ID, destination.ID, id, reused[i])
	}
	t.Hub.Publish(destination.ID)
	return receipt, nil
}

// 消息已提交但工具回执尚未落盘时，从同一调用实际写入的气泡恢复回执。
func (s *Store) interruptedSendReceipt(base string) (sendReceipt, error) {
	rows, err := s.db.Query(`SELECT id,conversation_id,body FROM messages WHERE id=? OR id GLOB ? ORDER BY seq`, base, base+"_*")
	if err != nil {
		return sendReceipt{}, err
	}
	defer rows.Close()
	var receipt sendReceipt
	for rows.Next() {
		var id, room, body string
		if err := rows.Scan(&id, &room, &body); err != nil {
			return sendReceipt{}, err
		}
		if receipt.MessageID == "" {
			receipt = sendReceipt{ConversationID: room, MessageID: id, Message: body}
			continue
		}
		if receipt.MessageIDs == nil {
			receipt.MessageIDs = []string{receipt.MessageID}
		}
		receipt.MessageIDs = append(receipt.MessageIDs, id)
	}
	return receipt, rows.Err()
}

func sentMessageID(w Work, m Member, call ToolCall) string {
	return fmt.Sprintf("msg_%x", sha256.Sum256([]byte(w.ID+"\x00"+m.ID+"\x00"+call.ID)))
}
