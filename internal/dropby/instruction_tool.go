package dropby

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"drop_by/internal/dropby/tools"
)

// 指令由正在参与的成员理解。这个工具只负责落实明确的共享变化，普通聊天无需调用。
// 复用既有 Control 写入路径，避免另一份协调状态或另一轮模型审批。
func instructionDefinition() ToolDefinition {
	array := func(props map[string]any, required ...string) any {
		items := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
		if len(required) > 0 {
			items["required"] = required
		}
		return map[string]any{"type": "array", "items": items}
	}
	ids := map[string]any{"type": "array", "items": map[string]string{"type": "string"}}
	return tools.Define("apply_instruction", "落实真人明确提出的暂停、继续、工作调整、人物设定或组织职责。普通聊天无需调用。source_id 引用实际真人消息；只填写需要改变的部分。职责可长期或限于一件事，撤销职责不等于取消工作。", map[string]any{
		"conversation_id": tools.Text("目标聊天，省略为当前聊天"), "source_id": tools.Text("明确指示的真人消息 ID"),
		"discussion": map[string]any{"type": "string", "enum": []string{"keep", "pause", "resume"}}, "research": map[string]any{"type": "string", "enum": []string{"keep", "pause", "resume"}},
		"related_work_id": tools.Text("已有事项 ID，交接或继续该事项时填写"),
		"stop_ids":        ids, "resume_ids": ids, "complete_ids": ids,
		"updates":                array(map[string]any{"id": tools.Text("实际工作 ID"), "instruction": tools.Text("调整后的方向")}),
		"responsibility_changes": array(map[string]any{"id": tools.Text("修改或撤销已有职责时填写"), "member_id": tools.Text("承担职责的成员"), "scope_id": tools.Text("空串为长期；this 为本次事项；也可用已有工作 ID"), "body": tools.Text("职责内容"), "revoke": map[string]string{"type": "boolean"}}),
		"preference_updates": array(map[string]any{
			"member_id":         tools.Text("成员 ID"),
			"profile":           tools.Text("真人明确修改通用性情时，给出调整后的完整人格正文。按原意和力度落实，保留其他特点。随口举例保留原有范围。仅与用户相处的长期约定用 remember，本次要求留在当前交流"),
			"source_id":         tools.Text("同一真人消息 ID"),
			"expected_revision": map[string]any{"type": "integer", "description": "目标成员当前人物设定的版本。修改自己时取 self.profile_revision，未取得时省略"},
			"change_note":       tools.Text("简述这次修改了什么"),
			"domain_profile_updates": array(map[string]any{
				"domain":  tools.Text("真人明确设置的领域。修改已有画像时使用实际领域名"),
				"profile": tools.Text("真人明确修改该领域时，结合 read_domain_profile 读到的现有全文提交完整画像。按真人给出的力度落实，保留仍成立的具体偏好。删除时省略"),
				"remove":  map[string]any{"type": "boolean", "description": "真人明确移除这一项画像时填写 true"},
			}, "domain"),
		}),
	}, "source_id")
}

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
