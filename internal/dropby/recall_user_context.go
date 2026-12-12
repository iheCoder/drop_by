package dropby

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"drop_by/internal/dropby/tools/memory"
)

const recallContextKind = memory.UserContext

// 用户档案有独立的所有者，也可能综合多个房间。先投影为该成员可见的版本，
// 再和聊天原文一起排序。嵌套信息保留判断的性质、时态与出处，正文只展示一次。
func (s *Store) recallUnderstandingRows(ctx context.Context, member string, q recallRequest) ([]recallRecord, error) {
	if member == "" {
		return nil, fmt.Errorf("查阅用户了解需要成员身份")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	entries, err := visibleUserUnderstandings(ctx, tx, member, time.Now(), q.Room)
	if err != nil {
		return nil, err
	}
	var records []recallRecord
	for _, item := range entries {
		if (item.Historical && !q.IncludeHistory) || (q.ID != "" && q.ID != item.ID) || (q.Revision != nil && *q.Revision != item.Revision) {
			continue
		}
		author := "system"
		if item.Kind == "stated" {
			author = "user"
		}
		if q.Author != "" && q.Author != author {
			continue
		}
		body := item.Body
		item.Body = ""
		records = append(records, recallRecord{Kind: recallContextKind, ID: item.ID, Revision: &item.Revision,
			Author: author, Date: item.ObservedAt, Title: item.TimeScope, body: body, Context: &item})
	}
	return records, nil
}

func (s *Store) openRecallUnderstanding(ctx context.Context, member string, r recallRecord, q recallRequest) (any, error) {
	u := *r.Context
	chars := []rune(r.body)
	if q.Offset > len(chars) {
		return nil, fmt.Errorf("读取位置无效")
	}
	end := q.Offset + min(readDefault([]int{q.Length}, 0, len(chars)), len(chars)-q.Offset)
	u.Body = string(chars[q.Offset:end])
	view := map[string]any{recallContextKind: u, "next_offset": end, "has_more": end < len(chars)}
	if !q.SourceBodies {
		return view, nil
	}
	// 结论单独共享时，来源已从成员版本中移除。展开只查该版本实际带来的编号，
	// 并在取原话时再次按聊天参与关系约束。间接依据可按 based_on 中的 ID 继续打开。
	messages := []Message{}
	rows, err := s.db.QueryContext(ctx, `SELECT `+chatMessageColumns+` FROM json_each(?) j
		JOIN user_memory_messages m ON m.id=j.value JOIN participants p ON p.conversation_id=m.conversation_id AND p.member_id=?
		LEFT JOIN message_questions q ON q.message_id=m.id WHERE NOT EXISTS(SELECT 1 FROM user_memory_blocked_sources b WHERE b.message_id=m.id) ORDER BY j.key`, asJSON(u.SourceIDs), member)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		msg, err := scanChatMessage(rows)
		if err != nil {
			return nil, err
		}
		messages = append(messages, msg)
	}
	view["messages"] = messages
	return view, rows.Err()
}

// SQL 可以把多条判断拼为任意文本，投影以后无法逐条撤回。只有确实读过
// user_context 的 SQL 才附撤回标记。编辑正文、补证和到期都不追改已经读过的结果。
func recallContextSnapshot(ctx context.Context, db userMemoryRowReader, member string) (string, error) {
	// SQL 能任意聚合，无法从结果倒推出它读了哪些条目。仅跟踪用户撤回和成员的来源房间。
	var scope string
	err := db.QueryRowContext(ctx, `SELECT withdrawals || '/' || COALESCE((
 SELECT group_concat(conversation_id) FROM (SELECT conversation_id FROM participants WHERE member_id=? ORDER BY conversation_id)
 ),'') FROM user_memory_epoch WHERE singleton=1`, member).Scan(&scope)
	if err != nil {
		return "", err
	}
	hash := sha256.Sum256([]byte(scope))
	return hex.EncodeToString(hash[:]), nil
}

func createRecallContextTable(ctx context.Context, tx *sql.Tx, member string, history bool) (string, error) {
	if member == "" {
		return "", fmt.Errorf("查阅用户了解需要成员身份")
	}
	// 此 tx 同时持有业务库快照与只读查询用的内存副本。跨表联查的依据与原文
	// 因此属于同一时刻；成员看见的私聊编号、修改原因与按 ID 查阅完全相同。
	all, err := visibleUserUnderstandings(ctx, tx, member, time.Now(), "")
	if err != nil {
		return "", err
	}
	_, err = tx.ExecContext(ctx, `CREATE TABLE user_context AS SELECT
		value->>'id' id, value->>'body' body, value->>'kind' kind, value->>'observed_at' observed_at,
		value->>'time_scope' time_scope, value->>'valid_until' valid_until, coalesce(value->>'historical',0) historical,
		value->>'revision' revision, value->>'reason' reason, value->>'source_ids' source_ids, value->>'based_on' based_on
		FROM json_each(?) WHERE ? OR NOT coalesce(value->>'historical',0)`, asJSON(all), history)
	if err != nil {
		return "", err
	}
	return recallContextSnapshot(ctx, tx, member)
}

const userUnderstandingChanged = "原先读到的部分内容已有变化，已移出这次旧结果。需要了解现状时可重新查看。"

func recallUnderstandingExcerpt(u UserUnderstanding, body string, budget int) UserUnderstanding {
	runes := []rune(body)
	return UserUnderstanding{ID: u.ID, Revision: u.Revision, Kind: u.Kind, Historical: u.Historical,
		ObservedAt: u.ObservedAt, TimeScope: u.TimeScope, ValidUntil: u.ValidUntil, Body: string(runes[:min(max(0, budget), len(runes))])}
}

func staleRecallUnderstanding(old UserUnderstanding, current map[string]UserUnderstanding) bool {
	live, ok := current[old.ID]
	// 已截成正文预览的条目没有暴露出处。含出处的完整读取还要核对当前的来源权限。
	return !ok || slices.ContainsFunc(old.SourceIDs, func(id string) bool { return !slices.Contains(live.SourceIDs, id) }) ||
		slices.ContainsFunc(old.BasedOn, func(id string) bool { return !slices.Contains(live.BasedOn, id) })
}

// SQL 聚合发生撤回时需重查。结构化搜索可单独移走撤出的条目，保留同页其他内容。
func refreshRecallUnderstanding(raw json.RawMessage, current map[string]UserUnderstanding, snapshot string) json.RawMessage {
	var result map[string]json.RawMessage
	if json.Unmarshal(raw, &result) != nil {
		return nil
	}
	var stamp string
	var u UserUnderstanding
	var records []json.RawMessage
	switch {
	case json.Unmarshal(result["user_context_snapshot"], &stamp) == nil:
		if stamp == snapshot {
			return nil
		}
		result = map[string]json.RawMessage{}
	case json.Unmarshal(result[recallContextKind], &u) == nil:
		if !staleRecallUnderstanding(u, current) {
			return nil
		}
		result = map[string]json.RawMessage{}
	case json.Unmarshal(result["records"], &records) == nil:
		before := len(records)
		records = slices.DeleteFunc(records, func(row json.RawMessage) bool {
			var hit struct {
				Context *UserUnderstanding `json:"user_context"`
			}
			return json.Unmarshal(row, &hit) == nil && hit.Context != nil && staleRecallUnderstanding(*hit.Context, current)
		})
		if len(records) == before {
			return nil
		}
		result["records"] = json.RawMessage(asJSON(records))
	default:
		return nil
	}
	// 撤出部分结果后，旧偏移可能跳过仍可见的命中。
	delete(result, "next_offset")
	delete(result, "has_more")
	delete(result, "total_rows")
	result["update"] = json.RawMessage(asJSON(userUnderstandingChanged))
	return json.RawMessage(asJSON(result))
}

// 续接成员的工作窗口时，只核对他通过 recall 读过的用户记忆。普通编辑保留当时的快照，
// 本人遗忘或撤回后，相关内容从再次交给模型的结果中移除。
func (s *Store) refreshRecallReadings(ctx context.Context, memberID string, messages []ChatMessage) error {
	var current map[string]UserUnderstanding
	var snapshot string
	// 同一批的工具回执、整理后留下的回执和成员选中的原始工具记录，共用一次可见性读取。
	// 返回 nil 表示无需改动，保留旧回执的全部原始字段。
	refresh := func(raw json.RawMessage) (json.RawMessage, error) {
		if !bytes.Contains(raw, []byte(`"user_context`)) {
			return nil, nil
		}
		if bytes.Contains(raw, []byte(`"user_context_snapshot"`)) {
			if snapshot == "" {
				var err error
				snapshot, err = recallContextSnapshot(ctx, s.db, memberID)
				if err != nil {
					return nil, err
				}
			}
		} else if current == nil {
			entries, err := s.UserUnderstandings(ctx, memberID, time.Now())
			if err != nil {
				return nil, err
			}
			current = understandingIndex(entries)
		}
		return refreshRecallUnderstanding(raw, current, snapshot), nil
	}

	// 原始回执和整理后保留的回执使用同一格式，只更新交给模型的 result。
	refreshReceipt := func(content *string) (bool, error) {
		if !strings.Contains(*content, "user_context") {
			return false, nil
		}
		var receipt map[string]json.RawMessage
		if json.Unmarshal([]byte(*content), &receipt) != nil || string(receipt["status"]) != `"succeeded"` || len(receipt["result"]) == 0 {
			return false, nil
		}
		value, err := refresh(receipt["result"])
		if err != nil || value == nil {
			return false, err
		}
		receipt["result"] = value
		*content = asJSON(receipt)
		return true, nil
	}

	recallCalls := map[string]bool{}
	for i := range messages {
		msg := &messages[i]
		for _, call := range msg.ToolCalls {
			if call.Function.Name == "recall" {
				recallCalls[call.ID] = true
			}
		}
		switch {
		case msg.Role == "tool" && recallCalls[msg.ToolCallID]:
			if _, err := refreshReceipt(&msg.Content); err != nil {
				return err
			}
		case msg.Role == "user" && len(msg.ResponseItems) == 0 && strings.HasPrefix(msg.Content, organizedContextPrefix) && strings.Contains(msg.Content, "user_context"):
			var org organizedContext
			if json.Unmarshal([]byte(strings.TrimPrefix(msg.Content, organizedContextPrefix)), &org) != nil {
				continue
			}
			changed := false
			for j := range org.ToolRuns {
				run := &org.ToolRuns[j]
				if run.Name != "recall" || run.Status != "succeeded" {
					continue
				}
				value, err := refresh(json.RawMessage(run.Result))
				if err != nil {
					return err
				}
				if value != nil {
					run.Result = string(value)
					changed = true
				}
			}
			if changed {
				msg.Content = organizedContextPrefix + asJSON(org)
			}
		case msg.Role == "user" && strings.HasPrefix(msg.Content, organizedReceiptsPrefix) && strings.Contains(msg.Content, "user_context"):
			receipts := readOrganizedReceipts(*msg)
			changed := false
			for j := range receipts {
				r := &receipts[j]
				if r.Name != "recall" {
					continue
				}
				updated, err := refreshReceipt(&r.Result)
				if err != nil {
					return err
				}
				changed = changed || updated
			}
			if changed {
				msg.Content = organizedReceiptsPrefix + asJSON(receipts)
			}
		}
	}
	return nil
}
