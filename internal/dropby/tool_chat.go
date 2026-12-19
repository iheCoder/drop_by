package dropby

import (
	"database/sql"
	"errors"
	"fmt"
	"math"

	"drop_by/internal/dropby/tools/chat"
)

func (u *toolUse) send(a chat.SendArgs) (any, error) {
	// 表情只更新原消息，回执随回应一起提交，不能产生新的气泡或释放群聊发言轮次。
	if len(a.Reaction) > 0 {
		if len(a.Messages) > 0 || len(a.Whiteboards) > 0 {
			return nil, fmt.Errorf("请分开调用发送消息和回应表情")
		}
		result, err := u.box.reactToMessage(u.ctx, u.room, u.member, a.Reaction, u.run.ID)
		u.receiptSaved = err == nil
		return result, err
	}
	return u.box.sendMessage(u.ctx, u.room, u.member, u.work, messageIDForRun(u.run.ID), a)
}

func (u *toolUse) card(a chat.CardArgs) (any, error) {
	if a.Kind == "question" && a.MessageID == "" {
		room, err := u.targetRoom(a.ConversationID)
		if err != nil {
			return nil, err
		}
		return u.box.sendQuestion(u.ctx, room, u.member, u.work, messageIDForRun(u.run.ID), a.Text, a.Options)
	}
	return u.box.chatCard(u.ctx, u.room, u.member, u.work, messageIDForRun(u.run.ID), a)
}

func (u *toolUse) readConversation(args chat.ReadArgs) (any, error) {
	t, ctx, m := u.box, u.ctx, u.member
	if args.Limit < 0 {
		return nil, fmt.Errorf("读取数量不能为负数")
	}
	// 只在主动查询目录时取名称和编号，不装入每个聊天的消息或成员画像。
	if args.ConversationID == "" {
		rows, err := t.Store.db.QueryContext(ctx, `SELECT c.id,c.name,m.id,json_extract(m.data,'$.name')
 FROM participants mine JOIN conversations c ON c.id=mine.conversation_id
 JOIN participants p ON p.conversation_id=c.id JOIN members m ON m.id=p.member_id
 WHERE mine.member_id=? ORDER BY c.updated_at DESC,c.id,m.id`, m.ID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		type entry struct {
			ID      string              `json:"id"`
			Name    string              `json:"name"`
			Members []map[string]string `json:"members"`
		}
		rooms := []entry{}
		for rows.Next() {
			var id, name, person, label string
			if err := rows.Scan(&id, &name, &person, &label); err != nil {
				return nil, err
			}
			if len(rooms) == 0 || rooms[len(rooms)-1].ID != id {
				rooms = append(rooms, entry{ID: id, Name: name})
			}
			room := &rooms[len(rooms)-1]
			room.Members = append(room.Members, map[string]string{"id": person, "name": label})
		}
		return map[string]any{"conversations": rooms}, rows.Err()
	}
	room, err := t.Store.accessibleConversation(m.ID, args.ConversationID)
	if err != nil {
		return nil, err
	}
	if t.Activity != nil {
		defer t.Activity(Activity{ConversationID: room.ID, MemberID: m.ID, Kind: "read", Label: "正在看聊天近况"})()
	}
	room.Avatar = ""
	page := map[string]any{}
	if args.IncludeMembers {
		var people []map[string]any
		for _, id := range room.MemberIDs {
			person, err := t.Store.Member(id)
			if err != nil {
				return nil, err
			}
			people = append(people, map[string]any{"id": id, "name": person.Name, "profile": person.Profile, "tools": t.memberTools(person, room)})
		}
		page["members"] = people
	}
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
		page["messages"], page["has_more"] = messages, more
		if len(messages) == 0 {
			page["summary"] = "这条之后没有新消息"
		}
		return page, nil
	}
	messages, err := t.Store.Messages(room.ID, 0, limit)
	if err != nil {
		return nil, err
	}
	page["conversation"], page["messages"] = room, messages
	return page, nil
}
