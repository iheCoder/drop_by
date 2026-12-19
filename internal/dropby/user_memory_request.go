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

// 成员和 Dreaming 共用批量参数。缺少改动时不能确认写入成功。
func parseMemoryChanges(arguments string) ([]UserMemoryChange, error) {
	var args struct {
		Changes []UserMemoryChange `json:"changes"`
	}
	dec := json.NewDecoder(strings.NewReader(arguments))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&args); err != nil {
		return nil, err
	}
	if len(args.Changes) == 0 {
		return nil, fmt.Errorf("remember 需要在 changes 中列出改动")
	}
	return args.Changes, nil
}

// 模型只需列出处。存储时分开保存消息和记忆依赖，方便回读原话、合并和复查。
// 拆分消息和记忆前先取出本人要求的原话。记住时它也是依据，遗忘时它不能被当作要整段撤出的旧消息。
func resolveMemorySources(changes []UserMemoryChange, entries map[string]UserUnderstanding) error {
	for i := range changes {
		c := &changes[i]
		if c.Action == "forget" {
			if len(c.SourceIDs) == 0 || c.SourceIDs[0] == "" {
				return fmt.Errorf("遗忘需要在 source_ids 首项提供本人要求遗忘的消息 ID")
			}
			c.RequestMessageID, c.SourceIDs = c.SourceIDs[0], c.SourceIDs[1:]
			continue
		}
		if c.Action == "upsert" && c.Kind == "requested" && len(c.SourceIDs) > 0 {
			c.RequestMessageID = c.SourceIDs[0]
			if _, isEntry := entries[c.RequestMessageID]; isEntry || c.RequestMessageID == "" {
				return fmt.Errorf("requested 的 source_ids 首项必须指向真人消息")
			}
		}
		sources := c.SourceIDs
		c.SourceIDs = nil
		for _, id := range uniqueMemoryIDs(sources) {
			if _, ok := entries[id]; ok {
				c.BasedOn = append(c.BasedOn, id)
			} else {
				c.SourceIDs = append(c.SourceIDs, id)
			}
		}
	}
	return nil
}

type memoryReceiptItem struct {
	ID       string `json:"id,omitempty"`
	Action   string `json:"action"`
	Revision int    `json:"revision,omitempty"`
	Kind     string `json:"kind,omitempty"`
}

// 有已读版本时可以识别并发修改。没有已读版本的条目也能直接按 ID 修改。
func memoryReadVersions(ctx context.Context, tx *sql.Tx, member, work string) (map[string]int, error) {
	rows, err := tx.QueryContext(ctx, `SELECT name,result FROM tool_runs WHERE work_id=? AND member_id=?
 AND status='succeeded' AND name IN ('recall','remember') AND (name='remember' OR instr(result,'"user_context"')>0) ORDER BY rowid`, work, member)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	versions := map[string]int{}
	for rows.Next() {
		var name string
		var raw []byte
		if err := rows.Scan(&name, &raw); err != nil {
			return nil, err
		}
		var result struct {
			Entry   UserUnderstanding `json:"user_context"`
			Records []struct {
				Entry UserUnderstanding `json:"user_context"`
			}
			Changes []memoryReceiptItem
		}
		if err := json.Unmarshal(raw, &result); err != nil {
			return nil, err
		}
		if name == "remember" {
			for _, c := range result.Changes {
				versions[c.ID] = c.Revision
			}
		} else {
			if u := result.Entry; u.ID != "" {
				versions[u.ID] = u.Revision
			}
			for _, r := range result.Records {
				if u := r.Entry; u.ID != "" {
					versions[u.ID] = u.Revision
				}
			}
		}
	}
	return versions, rows.Err()
}

// 角色当场写入和后台整理共用条目操作。当场写入同时
// 登记待复查事件，并在同一事务确认本次工具回执。不会推进后台的聊天进度。
func (s *Store) rememberUserRequest(ctx context.Context, room Conversation, member, work, arguments, runID string) (map[string]any, error) {
	changes, err := parseMemoryChanges(arguments)
	if err != nil {
		return nil, err
	}
	var receipt map[string]any
	err = s.Guard(room.ID, room.Revision, func(tx *sql.Tx) error {
		var status, raw string
		if err := tx.QueryRowContext(ctx, "SELECT status,result FROM tool_runs WHERE id=?", runID).Scan(&status, &raw); err != nil {
			return err
		}
		if status == "succeeded" {
			return json.Unmarshal([]byte(raw), &receipt)
		}
		visible, err := visibleUserUnderstandings(ctx, tx, member, time.Now(), "")
		if err != nil {
			return err
		}
		entries := understandingIndex(visible)
		if err := resolveMemorySources(changes, entries); err != nil {
			return err
		}
		var versions map[string]int
		for i := range changes {
			c := &changes[i]
			if c.ID != "" || len(c.MergeIDs) > 0 {
				if versions == nil {
					versions, err = memoryReadVersions(ctx, tx, member, work)
					if err != nil {
						return err
					}
				}
				for _, id := range append(slices.Clone(c.MergeIDs), c.ID) {
					if _, ok := entries[id]; !ok {
						return fmt.Errorf("找不到记忆条目 %s", id)
					}
					if version, read := versions[id]; read && entries[id].Revision != version {
						return fmt.Errorf("%w，条目 %s 已发生变化", ErrUserMemoryConflict, id)
					}
				}
			}
			// 同一句话中的另一件事仍可单独记录。完全相同的判断和出处不因多人同时回应而另建。
			if c.Action == "upsert" && c.ID == "" && len(c.SourceIDs) > 0 {
				for _, u := range visible {
					if !u.Historical && u.Body == strings.TrimSpace(c.Body) && u.Kind == c.Kind && slices.Contains(u.SourceIDs, c.SourceIDs[0]) {
						c.ID = u.ID
						break
					}
				}
			}
			ids := c.SourceIDs
			if c.Action == "forget" {
				ids = append(slices.Clone(ids), c.RequestMessageID)
			}
			for _, id := range ids {
				var exists int
				err := tx.QueryRowContext(ctx, `SELECT 1 FROM user_memory_messages m JOIN participants p ON p.conversation_id=m.conversation_id
 WHERE m.id=? AND p.member_id=? AND NOT EXISTS(SELECT 1 FROM user_memory_blocked_sources b WHERE b.message_id=m.id)`, id, member).Scan(&exists)
				if errors.Is(err, sql.ErrNoRows) {
					return fmt.Errorf("找不到可引用的聊天依据 %s", id)
				}
				if err != nil {
					return err
				}
			}
			// 合并和移除会重定向关系，必须在此之前找出所有受影响的条目。
			for _, id := range c.MergeIDs {
				if err := queueUserMemoryEvent(ctx, tx, id, "merged", member); err != nil {
					return err
				}
			}
			if c.ID != "" {
				action := "updated"
				if c.Action == "forget" || c.Action == "retire" {
					action = "deleted"
				}
				if err := queueUserMemoryEvent(ctx, tx, c.ID, action, member); err != nil {
					return err
				}
			}
		}
		all, err := loadUnderstandings(ctx, tx)
		if err != nil {
			return err
		}
		if err := s.applyUnderstandingChanges(ctx, tx, changes, all); err != nil {
			return err
		}
		results, err := memoryReceipts(ctx, tx, changes)
		if err != nil {
			return err
		}
		for _, item := range results {
			if item.Action == "upsert" && entries[item.ID].ID == "" {
				if err := queueUserMemoryEvent(ctx, tx, item.ID, "created", member); err != nil {
					return err
				}
			}
		}
		receipt = map[string]any{"changes": results}
		if _, err := tx.ExecContext(ctx, "UPDATE user_memory_epoch SET epoch=epoch+1"); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE tool_runs SET status='succeeded',result=? WHERE id=?", asJSON(receipt), runID)
		return err
	})
	return receipt, err
}

// 回执返回实际写入的条目 ID，后续调用可直接引用。
func memoryReceipts(ctx context.Context, tx *sql.Tx, changes []UserMemoryChange) ([]memoryReceiptItem, error) {
	var results []memoryReceiptItem
	for _, c := range changes {
		item := memoryReceiptItem{ID: c.ID, Action: c.Action}
		if c.Action == "upsert" || c.Action == "archive" {
			u, err := loadUserUnderstanding(ctx, tx, c.ID)
			if err != nil {
				return nil, err
			}
			item.Revision, item.Kind = u.Revision, u.Kind
		}
		results = append(results, item)
	}
	return results, nil
}
