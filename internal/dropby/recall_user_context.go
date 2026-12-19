package dropby

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"drop_by/internal/dropby/tools/memory"
)

const recallContextKind = memory.UserContext

// 与个人中心共用档案。嵌套信息保留判断的性质、时态与出处，正文只展示一次。
func (s *Store) recallUnderstandingRows(ctx context.Context, q recallRequest) ([]recallRecord, error) {
	entries, err := s.UserUnderstandings(ctx, q.Room, time.Now())
	if err != nil {
		return nil, err
	}
	var records []recallRecord
	for _, item := range entries {
		if (item.Historical && !q.IncludeHistory) || (q.ID != "" && q.ID != item.ID) || (q.Revision != nil && *q.Revision != item.Revision) {
			continue
		}
		author := "system"
		if item.Kind == "stated" || item.Kind == "requested" {
			author = "user"
		}
		if q.Author != "" && q.Author != author {
			continue
		}
		body := item.Body
		n := utf8.RuneCountInString(body)
		item.Body = ""
		records = append(records, recallRecord{Kind: recallContextKind, ID: item.ID, Revision: &item.Revision,
			Author: author, Date: item.ObservedAt, Title: item.TimeScope, body: body, TotalChars: &n, Context: &item})
	}
	return records, nil
}

func (s *Store) openRecallUnderstanding(ctx context.Context, r recallRecord, q recallRequest) (any, error) {
	u := *r.Context
	view := map[string]any{}
	body, err := readRecallText(r.body, q.Offset, q.Length, view)
	if err != nil {
		return nil, err
	}
	u.Body = body
	view[recallContextKind] = u
	if q.SourceBodies {
		view["messages"], err = understandingSources(ctx, s.db, u)
	}
	return view, err
}

// 个人中心和 recall 按相同顺序展开原话，跳过本人已撤出的消息。
func understandingSources(ctx context.Context, db userMemoryRowReader, u UserUnderstanding) ([]Message, error) {
	messages := []Message{}
	rows, err := db.QueryContext(ctx, `SELECT `+chatMessageColumns+` FROM json_each(?) j
		JOIN user_memory_messages m ON m.id=j.value
		LEFT JOIN message_questions q ON q.message_id=m.id WHERE NOT EXISTS(SELECT 1 FROM user_memory_blocked_sources b WHERE b.message_id=m.id) ORDER BY j.key`, asJSON(u.SourceIDs))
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
	return messages, rows.Err()
}

// SQL 可以把多条判断拼为任意文本，投影以后无法逐条撤回。只有确实读过
// user_context 的 SQL 才附撤回标记。编辑正文、补证和到期都不追改已经读过的结果。
func recallContextSnapshot(ctx context.Context, db userMemoryRowReader) (string, error) {
	var stamp string
	err := db.QueryRowContext(ctx, "SELECT withdrawals FROM user_memory_epoch WHERE singleton=1").Scan(&stamp)
	return stamp, err
}

const userUnderstandingChanged = "原先读到的部分内容已有变化，已移出这次旧结果。需要了解现状时可重新查看。"

func recallUnderstandingExcerpt(u UserUnderstanding, body string, budget int) UserUnderstanding {
	runes := []rune(body)
	return UserUnderstanding{ID: u.ID, Revision: u.Revision, Kind: u.Kind, Historical: u.Historical,
		ObservedAt: u.ObservedAt, TimeScope: u.TimeScope, ValidUntil: u.ValidUntil, Body: string(runes[:min(max(0, budget), len(runes))])}
}

func staleRecallUnderstanding(old UserUnderstanding, current map[string]UserUnderstanding) bool {
	live, ok := current[old.ID]
	// 已截成正文预览的条目没有暴露出处。含出处的完整读取还要核对来源是否已移除。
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
func (s *Store) refreshRecallReadings(ctx context.Context, messages []ChatMessage) error {
	var current map[string]UserUnderstanding
	var snapshot string
	// 同一批的工具回执、整理后留下的回执和成员选中的原始工具记录，共用一次档案读取。
	// 返回 nil 表示无需改动，保留旧回执的全部原始字段。
	refresh := func(raw json.RawMessage) (json.RawMessage, error) {
		if !bytes.Contains(raw, []byte(`"user_context`)) {
			return nil, nil
		}
		if bytes.Contains(raw, []byte(`"user_context_snapshot"`)) {
			if snapshot == "" {
				var err error
				snapshot, err = recallContextSnapshot(ctx, s.db)
				if err != nil {
					return nil, err
				}
			}
		} else if current == nil {
			entries, err := s.UserUnderstandings(ctx, "", time.Now())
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
			if call.Function.Name == "recall" || call.Function.Name == "external_recall" {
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
				if (run.Name != "recall" && run.Name != "external_recall") || run.Status != "succeeded" {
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
				if r.Name != "recall" && r.Name != "external_recall" {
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
