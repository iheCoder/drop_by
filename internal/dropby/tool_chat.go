package dropby

import (
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"

	"drop_by/internal/dropby/tools/chat"
)

func (u *toolUse) group() (any, error) { return chat.Guidance, nil }

func (u *toolUse) react() (any, error) {
	result, err := u.box.reactToMessage(u.ctx, u.room, u.member, u.call, u.run.ID)
	u.receiptSaved = err == nil
	return result, err
}

func (u *toolUse) send(a chat.SendArgs) (any, error) {
	return u.box.sendMessage(u.ctx, u.room, u.member, u.work, messageIDForRun(u.run.ID), a.ConversationID, a.Messages, a.ReplyTo, a.Evidence, a.Notify)
}

func (u *toolUse) card(a chat.CardArgs) (any, error) {
	return u.box.chatCard(u.ctx, u.room, u.member, u.work, messageIDForRun(u.run.ID), a)
}

func (u *toolUse) question(a chat.QuestionArgs) (any, error) {
	room, err := u.targetRoom(a.ConversationID)
	if err != nil {
		return nil, err
	}
	return u.box.sendQuestion(u.ctx, room, u.member, u.work, messageIDForRun(u.run.ID), a.Text, a.Options)
}

func (u *toolUse) private(args chat.PrivateArgs) (any, error) {
	t, c, m := u.box, u.room, u.member
	if strings.TrimSpace(args.Message) == "" {
		return nil, fmt.Errorf("私聊消息为空")
	}
	direct, err := t.Store.CreateConversation(m.Name, "direct", []string{m.ID}, t.Config.ExploreInterval)
	if err != nil {
		return nil, err
	}
	if t.Activity != nil {
		defer t.Activity(Activity{ConversationID: direct.ID, MemberID: m.ID, Kind: "reply", Label: "正在发送消息"})()
	}
	message := Message{workID: u.work.ID, ID: t.Store.ids.New("msg"), ConversationID: direct.ID, AuthorID: m.ID, Body: args.Message, Notify: args.Notify, CreatedAt: now()}
	err = t.Store.Guard(c.ID, c.Revision, func(tx *sql.Tx) error {
		var paused bool
		if err := tx.QueryRow(`SELECT discussion_paused FROM conversations WHERE id=?`, direct.ID).Scan(&paused); err != nil {
			return err
		}
		if paused {
			return fmt.Errorf("私聊已暂停，不能绕过停止要求")
		}
		return insertMessage(tx, message)
	})
	if err == nil {
		t.Hub.Publish(direct.ID)
		noteSentMessage(u.ctx, m.ID, c.ID, direct.ID, message.ID, false)
	}
	return map[string]string{"conversation_id": direct.ID, "message_id": message.ID, "message": message.Body}, err
}

func (u *toolUse) readConversation(args chat.ReadArgs) (any, error) {
	t, ctx, m := u.box, u.ctx, u.member
	if args.Limit < 0 {
		return nil, fmt.Errorf("读取数量不能为负数")
	}
	room, err := t.Store.accessibleConversation(m.ID, args.ConversationID)
	if err != nil {
		return nil, err
	}
	if t.Activity != nil {
		defer t.Activity(Activity{ConversationID: room.ID, MemberID: m.ID, Kind: "read", Label: "正在看聊天近况"})()
	}
	room.Avatar = ""
	limit := args.Limit
	if limit == 0 {
		limit = 16
	}
	if args.AfterMessageID != "" {
		var seq int64
		err := t.Store.db.QueryRowContext(ctx, `SELECT seq FROM messages WHERE conversation_id=? AND id=? AND NOT (author_id='system' AND substr(id,1,7)='budget_')`, room.ID, args.AfterMessageID).Scan(&seq)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("在这个聊天找不到起点消息 %s，请核对消息 ID", args.AfterMessageID)
		}
		if err != nil {
			return nil, err
		}
		if limit < 1 {
			return nil, fmt.Errorf("limit 必须大于零")
		}
		// 多取一条只用来判断是否还有下一页。成员下次从实际交付的末条继续读。
		fetch := limit
		if fetch < math.MaxInt {
			fetch++
		}
		messages, err := t.Store.chatMessagePage(room.ID, seq, math.MaxInt64, fetch, true)
		if err != nil {
			return nil, err
		}
		more := len(messages) > limit
		if more {
			messages = messages[:limit]
		}
		page := map[string]any{"messages": messages, "has_more": more}
		if len(messages) == 0 {
			page["summary"] = "这条之后没有新消息"
		}
		return page, nil
	}
	messages, err := t.Store.Messages(room.ID, 0, limit)
	if err != nil {
		return nil, err
	}
	return map[string]any{"conversation": room, "messages": messages}, nil
}
