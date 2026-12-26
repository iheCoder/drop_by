package dropby

import (
	"context"
	"encoding/json"
	"fmt"
)

// 文字发言产生聊天工作，通话中只有实际委托给后台的真人原话才产生请求。
// 关联原房间和原通话，普通转写、成员自己的话、一般研究的引用都不能代替它。
const humanRequests = ` FROM messages m
 JOIN work w ON coalesce(w.original_source_id,w.source_id)=m.id AND w.conversation_id=m.conversation_id
 LEFT JOIN voice_turns t ON t.message_id=m.id
 WHERE m.conversation_id=? AND m.author_id='user'
 AND ((t.call_id IS NULL AND w.kind='chat') OR EXISTS(
 SELECT 1 FROM voice_requests q WHERE q.work_id=w.id AND q.call_id=t.call_id))`

// 保存偏好与判断旧请求能否重试必须看到同一次发言。转写可能补录，
// 使用实际发言时间，时间相同才按写入序号区分。
const latestHumanRequest = `SELECT m.id` + humanRequests + ` ORDER BY rtrim(m.created_at,'Z') DESC,m.seq DESC LIMIT 1`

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
	err := t.Store.db.QueryRow(`SELECT w.id,m.body`+humanRequests+` AND m.id=? ORDER BY w.id=? DESC,w.created_at LIMIT 1`, c.ID, args.SourceID, w.ID).Scan(&source.ID, &source.Instruction)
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
