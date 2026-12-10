package dropby

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"time"
)

const readUserContextTool = "read_user_context"

// 同一聊天的行动窗口会续接。只有窗口内实际读过的条目才需核对；后来被移除或失去来源权限的正文退出旧回执，普通改动仍保留当时的快照，可按需读取现状。历史调用仍保有执行时的结果。
func (s *Store) refreshUserContextReadings(ctx context.Context, memberID string, messages []ChatMessage) error {
	var current map[string]UserUnderstanding
	var snapshot string
	// 同一批的工具回执、整理后留下的回执和成员选中的原始工具记录，共用一次可见性读取。
	// 返回 nil 表示无需改动，保留旧回执的全部原始字段。
	refresh := func(name string, raw json.RawMessage) (json.RawMessage, error) {
		if name != readUserContextTool && name != "recall" {
			return nil, nil
		}
		if name == "recall" && !bytes.Contains(raw, []byte(`"user_context`)) {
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
		fresh, changed := refreshRecallUnderstanding(raw, current, snapshot)
		if changed {
			return fresh, nil
		}
		return nil, nil
	}

	calls := map[string]string{}
	for i := range messages {
		msg := &messages[i]
		for _, call := range msg.ToolCalls {
			if call.Function.Name == "recall" || call.Function.Name == readUserContextTool {
				calls[call.ID] = call.Function.Name
			}
		}
		switch {
		case msg.Role == "tool":
			if _, err := refreshUserReadingReceipt(calls[msg.ToolCallID], &msg.Content, refresh); err != nil {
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
				if run.Status != "succeeded" {
					continue
				}
				value, err := refresh(run.Name, json.RawMessage(run.Result))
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
				updated, err := refreshUserReadingReceipt(r.Name, &r.Result, refresh)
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

// 完整、预览和恢复的工具结果都有同一种外层回执。只替换交付给模型的 result。
func refreshUserReadingReceipt(name string, content *string, refresh func(string, json.RawMessage) (json.RawMessage, error)) (bool, error) {
	if name != "recall" && name != readUserContextTool {
		return false, nil
	}
	if name == "recall" && !strings.Contains(*content, "user_context") {
		return false, nil
	}
	var receipt map[string]json.RawMessage
	if json.Unmarshal([]byte(*content), &receipt) != nil || string(receipt["status"]) != `"succeeded"` || len(receipt["result"]) == 0 {
		return false, nil
	}
	value, err := refresh(name, receipt["result"])
	if err != nil || value == nil {
		return false, err
	}
	receipt["result"] = value
	*content = asJSON(receipt)
	return true, nil
}
