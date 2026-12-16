package dropby

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"drop_by/internal/dropby/tools/chat"
)

// 单条沿用原回执。多条保留首条预览供现有动态使用，同时按发送顺序返回全部 ID。
type sendReceipt struct {
	Whiteboards    []boardQuote      `json:"whiteboards,omitempty"`
	ConversationID string            `json:"conversation_id"`
	MessageID      string            `json:"message_id"`
	Message        string            `json:"message"`
	CitedMessages  map[string]string `json:"cited_messages,omitempty"`
	MessageIDs     []string          `json:"message_ids,omitempty"`
}

func (t *Toolbox) sendMessage(ctx context.Context, c Conversation, m Member, w Work, base string, args chat.SendArgs) (any, error) {
	target, bodies := args.ConversationID, args.Messages
	if args.Target == "private" {
		target = ""
	} else if target == "" {
		target = c.ID
	}
	if len(bodies) == 0 && len(args.Whiteboards) > 0 {
		bodies = []string{""}
	}
	if len(bodies) == 0 {
		return nil, fmt.Errorf("消息不能为空")
	}
	for i, body := range bodies {
		if strings.TrimSpace(body) == "" && (i != len(bodies)-1 || len(args.Whiteboards) == 0) {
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
		var links citationLinks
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
			var savedBoards []byte
			err := tx.QueryRow(`SELECT body,`+boardQuotesColumn+` FROM messages m WHERE id=?`, id).Scan(&savedBody, &savedBoards)
			switch err {
			case nil:
				body, reused[i] = savedBody, true
				if len(savedBoards) > 0 {
					if err := json.Unmarshal(savedBoards, &receipt.Whiteboards); err != nil {
						return err
					}
				}
			case sql.ErrNoRows:
				// 搜索可能发生在另一聊天或个人活动里，按来源工作查找。保留模型的原始
				// send_message 参数，落库前才渲染；回执告诉发送者各个气泡实际交付的文本。
				if citationMarker.MatchString(body) {
					if links == nil {
						var raw string
						if err := tx.QueryRowContext(ctx, citationResults+"work_id=? AND member_id=?", w.ID, m.ID).Scan(&raw); err != nil {
							return err
						}
						links = linksFromResults(raw)
					}
					body = links.render(body)
				}
				// 多个气泡仍各自保留证据，只在最后一条运行网页，避免同批重复加载。
				msg := Message{
					workID: w.ID, ID: id, ConversationID: destination.ID, AuthorID: m.ID, Body: body,
					ReplyTo: args.ReplyTo, Evidence: args.Evidence, Notify: args.Notify, CreatedAt: now(),
					inlineHTML: args.Inline && i == len(bodies)-1,
				}
				if i == len(bodies)-1 {
					msg.Whiteboards = boardReferences(args.Whiteboards)
				}
				if err := publishMessage(tx, msg); err != nil {
					return err
				}
				receipt.Whiteboards = msg.Whiteboards
				// 主动发给真人私聊只负责投递。普通跨聊天发送和指定工作仍唤醒目标会话。
				if args.Target != "private" && (destination.ID != c.ID || directedWork(w)) {
					if err := t.Store.wakeConversation(tx, msg, w); err != nil {
						return err
					}
				}
			default:
				return err
			}
			if i > 0 && body != bodies[i] && citationMarker.MatchString(bodies[i]) {
				if receipt.CitedMessages == nil {
					receipt.CitedMessages = map[string]string{}
				}
				receipt.CitedMessages[id] = body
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
	rows, err := s.db.Query(`SELECT id,conversation_id,body,`+boardQuotesColumn+` FROM messages m WHERE id=? OR id GLOB ? ORDER BY seq`, base, base+"_*")
	if err != nil {
		return sendReceipt{}, err
	}
	defer rows.Close()
	var receipt sendReceipt
	for rows.Next() {
		var id, room, body string
		var boards []byte
		if err := rows.Scan(&id, &room, &body, &boards); err != nil {
			return sendReceipt{}, err
		}
		if receipt.MessageID == "" {
			receipt = sendReceipt{ConversationID: room, MessageID: id, Message: body}
		}
		if len(boards) > 0 {
			if err := json.Unmarshal(boards, &receipt.Whiteboards); err != nil {
				return sendReceipt{}, err
			}
		}
		if receipt.MessageID == id {
			continue
		}
		if receipt.MessageIDs == nil {
			receipt.MessageIDs = []string{receipt.MessageID}
		}
		receipt.MessageIDs = append(receipt.MessageIDs, id)
	}
	return receipt, rows.Err()
}
