package dropby

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// 旧经历只用于构造已有资料，验证历史版本、出处和下一次探索的读回。成员工具不再写入它们。
type memoryWrite struct {
	ID              string    `json:"id"`
	Revision        *int      `json:"revision"`
	Scope           string    `json:"scope"`
	Body            string    `json:"body"`
	SubjectIDs      *[]string `json:"subject_ids"`
	SourceIDs       []string  `json:"source_ids"`
	NextExploration *bool     `json:"next_exploration"`
}

func (t *Toolbox) remember(ctx context.Context, c Conversation, m Member, w Work, args memoryWrite) (any, error) {
	var previous Memory
	var err error
	if args.ID != "" {
		previous, err = t.Store.memory(m.ID, args.ID)
		if err != nil {
			return nil, err
		}
		// 更新者必须确认自己读到的版本；另一个会话刚保存的纠正不能被老草稿覆盖。
		if args.Revision == nil || *args.Revision != previous.Revision {
			return nil, fmt.Errorf("经历已有版本 %d；请 recall 后带 revision 更新原 ID", previous.Revision)
		}
	}
	next := previous
	if next.ID == "" {
		next = Memory{ID: t.Store.ids.New("memory"), MemberID: m.ID, ConversationID: c.ID}
	}
	switch args.Scope {
	case "": // 更新时沿用原范围，不因省略 scope 把个人经历悄悄搬回当前房间。
	case "member":
		next.ConversationID = ""
	case "conversation":
		next.ConversationID = c.ID
	default:
		return nil, fmt.Errorf("记忆范围无效")
	}
	next.Body = strings.TrimSpace(args.Body)
	if next.Body == "" && previous.ID == "" {
		return nil, fmt.Errorf("经历需要非空正文；删除已有笔记需提供 ID 和 revision")
	}
	if args.SubjectIDs != nil {
		next.SubjectIDs = uniqueMemoryIDs(*args.SubjectIDs)
	}
	if next.Body != "" {
		// 没有显式列出来源时绑定本次触发的消息或行动。每个修订保存自己的依据。
		next.SourceIDs = uniqueMemoryIDs(args.SourceIDs)
		if len(next.SourceIDs) == 0 {
			source := w.SourceID
			if source == "" {
				source = w.ID
			}
			next.SourceIDs = uniqueMemoryIDs([]string{source})
		}
		if len(next.SourceIDs) == 0 {
			return nil, fmt.Errorf("经历需引用真实消息或行动来源")
		}
		// 新写入的修订逐条核对实际引用的出处。
		for _, id := range next.SourceIDs {
			if _, err := t.Store.memorySource(m.ID, id, false); err != nil {
				return nil, err
			}
		}
	}
	next.Revision, next.UpdatedAt = previous.Revision+1, now()
	err = t.Store.Guard(c.ID, c.Revision, func(tx *sql.Tx) error {
		if previous.ID != "" {
			var revision int
			if err := tx.QueryRow("SELECT d.revision"+memoryFrom+" WHERE m.id=? AND m.member_id=?", previous.ID, m.ID).Scan(&revision); err != nil {
				return err
			}
			if revision != previous.Revision {
				return fmt.Errorf("经历在保存期间有了新修正，请重新读取后再更新")
			}
			if next.Body == "" {
				_, err := tx.Exec(`DELETE FROM memories WHERE id=?`, next.ID)
				return err // 附表级联删除；聊天原文不因删除笔记而消失。
			}
		}
		_, err := tx.Exec(`INSERT INTO memories(id,member_id,conversation_id,body,updated_at) VALUES(?,?,?,?,?)
			ON CONFLICT(id) DO UPDATE SET conversation_id=excluded.conversation_id,body=excluded.body,updated_at=excluded.updated_at`,
			next.ID, m.ID, next.ConversationID, next.Body, next.UpdatedAt)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(`INSERT INTO memory_details VALUES(?,?,?,?) ON CONFLICT(memory_id) DO UPDATE SET revision=excluded.revision,subject_ids=excluded.subject_ids,source_ids=excluded.source_ids`,
			next.ID, next.Revision, asJSON(next.SubjectIDs), asJSON(next.SourceIDs)); err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO memory_versions VALUES(?,?,?)`, next.ID, next.Revision, asJSON(next))
		if err == nil && args.NextExploration != nil {
			if *args.NextExploration {
				return selectExplorationMemory(tx, m.ID, next.ID)
			}
			_, err = tx.Exec(`DELETE FROM exploration_memory_picks WHERE memory_id=?`, next.ID)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"memory_id": next.ID, "revision": next.Revision, "memory": next, "deleted": next.Body == ""}, nil
}
