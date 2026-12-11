package dropby

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// remember 的 user 范围写入同一份「关于我」。是否明确要求记忆由成员理解；
// 程序只核对当事人、引用和写入版本。工具回执和档案在同一事务落盘，供断点恢复。
func (s *Store) rememberUserRequest(ctx context.Context, room Conversation, member, trigger, arguments, runID string) (map[string]any, error) {
	var args struct {
		memoryWrite
		ConversationID string  `json:"conversation_id"`
		TimeScope      *string `json:"time_scope"`
		ValidUntil     *string `json:"valid_until"`
	}
	if err := json.Unmarshal([]byte(arguments), &args); err != nil {
		return nil, err
	}
	if args.ConversationID != "" && args.ConversationID != room.ID {
		selected, err := s.accessibleConversation(member, args.ConversationID)
		if err != nil {
			return nil, err
		}
		room = selected
	}
	sources := uniqueMemoryIDs(args.SourceIDs)
	if len(sources) == 0 {
		sources = uniqueMemoryIDs([]string{trigger})
	}
	if len(sources) == 0 {
		return nil, fmt.Errorf("请引用本人要求记忆的聊天消息")
	}
	body := strings.TrimSpace(args.Body)
	var receipt map[string]any
	err := s.Guard(room.ID, room.Revision, func(tx *sql.Tx) error {
		// 并发重放同一次调用时，后到者读取先前保存的回执。
		var status, raw string
		if err := tx.QueryRowContext(ctx, "SELECT status,result FROM tool_runs WHERE id=?", runID).Scan(&status, &raw); err != nil {
			return err
		}
		if status == "succeeded" {
			return json.Unmarshal([]byte(raw), &receipt)
		}
		var requestedAt string
		for i, id := range sources {
			var author, at string
			err := tx.QueryRowContext(ctx, `SELECT m.author_id,m.created_at FROM messages m JOIN participants p ON p.conversation_id=m.conversation_id
			WHERE m.id=? AND p.member_id=? AND NOT EXISTS(SELECT 1 FROM user_memory_blocked_sources b WHERE b.message_id=m.id)`, id, member).Scan(&author, &at)
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("找不到可引用的聊天依据 %s", id)
			}
			if err != nil {
				return err
			}
			if i == 0 {
				if author != "user" {
					return fmt.Errorf("首条依据须为真人提出要求的消息")
				}
				requestedAt = at
			}
		}
		visible, err := visibleUserUnderstandings(ctx, tx, member, time.Now(), "")
		if err != nil {
			return err
		}
		var old UserUnderstanding
		if args.ID != "" {
			if args.Revision == nil || !slices.ContainsFunc(visible, func(u UserUnderstanding) bool { return u.ID == args.ID }) {
				return fmt.Errorf("请先用 recall 读取要修改的条目和版本")
			}
			old, err = loadUserRevision(ctx, tx, args.ID, *args.Revision)
			if err != nil {
				return err
			}
		} else {
			// 同一原话的同一正文可由另一成员或后台先保存。其他事实即使出自同一句也独立处理。
			for _, u := range visible {
				if u.Body == body && slices.Contains(u.SourceIDs, sources[0]) {
					old, err = loadUserUnderstanding(ctx, tx, u.ID)
					if err != nil {
						return err
					}
					break
				}
			}
		}
		id := old.ID
		if body == "" {
			if args.ID == "" {
				return fmt.Errorf("遗忘需要指定条目 ID")
			}
			if err := forgetMemoryCorrectionLinks(ctx, tx, []string{id}); err != nil {
				return err
			}
			if err := removeUnderstanding(ctx, tx, id); err != nil {
				return err
			}
			if err := markMemoryWithdrawal(ctx, tx); err != nil {
				return err
			}
			receipt = map[string]any{"id": id, "deleted": true}
		} else {
			if id == "" {
				id = s.ids.New("understanding")
			}
			change := UserMemoryChange{ID: id, Body: body, Kind: "stated", SourceIDs: sources, TimeScope: args.TimeScope, ValidUntil: args.ValidUntil, Reason: "本人在聊天中要求记住"}
			u := change.applyTo(old)
			u.RequestedIn = sources[0]
			if !u.Historical || old.ID == "" {
				u.ObservedAt = requestedAt
			}
			if err := validateUnderstanding(u.Body, UserUnderstandingTiming{u.TimeScope, u.ValidUntil}); err != nil {
				return err
			}
			if err := saveUnderstanding(ctx, tx, u); err != nil {
				return err
			}
			receipt = map[string]any{"id": id, "revision": u.Revision}
		}
		if _, err := tx.ExecContext(ctx, "UPDATE user_memory_epoch SET epoch=epoch+1"); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE tool_runs SET status='succeeded',result=? WHERE id=?", asJSON(receipt), runID)
		return err
	})
	return receipt, err
}
