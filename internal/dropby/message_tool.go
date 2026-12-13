package dropby

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"drop_by/internal/dropby/tools/chat"
)

// 单条沿用原回执。多条保留首条预览供现有动态使用，同时按发送顺序返回全部 ID。
type sendReceipt struct {
	ConversationID string   `json:"conversation_id"`
	MessageID      string   `json:"message_id"`
	Message        string   `json:"message"`
	MessageIDs     []string `json:"message_ids,omitempty"`
}

func (t *Toolbox) sendMessage(ctx context.Context, c Conversation, m Member, w Work, base string, args chat.SendArgs) (any, error) {
	target, bodies := args.ConversationID, args.Messages
	if args.Target == "private" {
		target = ""
	} else if target == "" {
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

	// 只有目标已经确定才通知该聊天。跨群或从个人探索发出的消息也归到实际目的地。
	if t.Activity != nil {
		defer t.Activity(Activity{ConversationID: destination.ID, MemberID: m.ID, Kind: "reply", Label: "正在发送消息"})()
	}
	// 首条沿用旧 ID，后续气泡以同一调用内的位置区分。同文也可以是两条独立消息。
	ids := make([]string, len(bodies))
	reused := make([]bool, len(bodies))
	receipt := sendReceipt{ConversationID: destination.ID, MessageID: base}
	err = t.Store.Guard(destination.ID, destination.Revision, func(tx *sql.Tx) error {
		// 在群聊中发起私聊时，仍须尊重发送前来源聊天的停止操作。
		if args.Target == "private" && c.ID != "" && c.ID != destination.ID {
			var revision int64
			if err := tx.QueryRow("SELECT revision FROM conversations WHERE id=?", c.ID).Scan(&revision); err != nil {
				return err
			}
			if revision != c.Revision {
				return ErrStale
			}
		}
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
				// 多个气泡仍各自保留证据，只在最后一条运行网页，避免同批重复加载。
				msg := Message{
					workID: w.ID, ID: id, ConversationID: destination.ID, AuthorID: m.ID, Body: body,
					ReplyTo: args.ReplyTo, Evidence: args.Evidence, Notify: args.Notify, CreatedAt: now(),
					inlineHTML: args.Inline && i == len(bodies)-1,
				}
				if err := publishMessage(tx, msg); err != nil {
					return err
				}
				// 主动发给真人私聊只负责投递。普通跨聊天发送和指定工作仍唤醒目标会话。
				if args.Target != "private" && (destination.ID != c.ID || directedWork(w)) {
					if err := t.Store.wakeConversation(tx, msg, w); err != nil {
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
