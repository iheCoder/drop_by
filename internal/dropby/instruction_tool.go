package dropby

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
)

func (t *Toolbox) applyInstruction(ctx context.Context, c Conversation, m Member, w Work, call ToolCall, runID string) (any, error) {
	var args struct {
		Control
		ConversationID string `json:"conversation_id"`
		SourceID       string `json:"source_id"`
	}
	if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil {
		return nil, err
	}
	if args.ConversationID != "" {
		var err error
		c, err = t.Store.accessibleConversation(m.ID, args.ConversationID)
		if err != nil {
			return nil, err
		}
	}
	// 来源是原消息，不把成员对网页或同伴的理解变成人物编辑授权。
	var source Work
	err := t.Store.db.QueryRow(`SELECT w.id,m.body FROM messages m JOIN work w ON w.source_id=m.id AND w.kind='chat' WHERE m.id=? AND m.conversation_id=? AND m.author_id='user' ORDER BY w.created_at LIMIT 1`, args.SourceID, c.ID).Scan(&source.ID, &source.Instruction)
	if err != nil {
		return nil, fmt.Errorf("找不到对应的真人指示：%w", err)
	}
	source.ConversationID, source.SourceID = c.ID, args.SourceID
	args.Control.receiptID = runID
	// 私聊或群聊负责接收真人指令，成员在这里也能停止本人让位的个人工作。
	args.Control.personalMemberID = m.ID
	args.Control.Guidance = c.Guidance // 普通理解不再汇总成公共 guidance。
	e := &Engine{Store: t.Store, Model: t.Model}
	if err = e.applyControl(ctx, c, source, args.Control); err != nil {
		return nil, err
	}
	t.Hub.Publish(c.ID)
	return map[string]string{"status": "applied", "conversation_id": c.ID}, nil
}

// 问题卡与普通消息共享调用身份和持久唤醒。成功回执丢失后重试不会多发一个问题。
func (t *Toolbox) sendQuestion(ctx context.Context, c Conversation, m Member, w Work, messageID string, body string, options []string) (any, error) {
	if c.ID == "" {
		var err error
		c, err = t.Store.CreateConversation(m.Name, "direct", []string{m.ID}, t.Config.ExploreInterval)
		if err != nil {
			return nil, err
		}
	}
	if c.DiscussionPaused {
		return nil, fmt.Errorf("目标聊天已暂停发言")
	}
	if err := validateQuestion(Question{Text: body, Options: options}, 2); err != nil {
		return nil, err
	}
	msg := Message{workID: w.ID, ID: messageID, ConversationID: c.ID, AuthorID: m.ID, Body: body, Question: &Question{Text: body, Options: options}, CreatedAt: now()}
	err := t.Store.Guard(c.ID, c.Revision, func(tx *sql.Tx) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		var exists int
		if err := tx.QueryRow(`SELECT count(*) FROM messages WHERE id=?`, msg.ID).Scan(&exists); err != nil {
			return err
		}
		if exists > 0 {
			return nil
		}
		if err := publishMessage(tx, msg); err != nil {
			return err
		}
		return t.Store.wakeConversation(tx, msg, w)
	})
	if err == nil {
		t.Hub.Publish(c.ID)
	}
	return msg, err
}
