package dropby

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const readUserContextTool = "read_user_context"

type userContextPage struct {
	AsOf           string              `json:"as_of"`
	Understandings []UserUnderstanding `json:"understandings"`
	NextOffset     int                 `json:"next_offset"`
	HasMore        bool                `json:"has_more"`
	Update         string              `json:"update,omitempty"`
}

// 成员主动想到真人时，按本人能知道的来源取一页。只有主动查历史才交付已经
// 失效的判断。模糊的近况连同原来的时间措辞和告知日期交付，供成员决定要不要再问。
func (t *Toolbox) readUserContext(ctx context.Context, memberID, query string, history bool, offset, limit int) (any, error) {
	if memberID == "" {
		return nil, fmt.Errorf("缺少读取成员")
	}
	if offset < 0 || limit < 0 {
		return nil, fmt.Errorf("读取位置或条数无效")
	}
	if limit == 0 {
		limit = 12
	}
	asOf := time.Now()
	items, err := t.Store.UserUnderstandings(ctx, memberID, asOf)
	if err != nil {
		return nil, err
	}
	query = strings.ToLower(strings.TrimSpace(query))
	matched := make([]UserUnderstanding, 0)
	for _, item := range items {
		if !history && item.Historical {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(item.Body+" "+item.TimeScope), query) {
			continue
		}
		matched = append(matched, item)
	}
	start := min(offset, len(matched))
	end := start + min(limit, len(matched)-start)
	return userContextPage{AsOf: asOf.Format(time.RFC3339), Understandings: matched[start:end], NextOffset: end, HasMore: end < len(matched)}, nil
}

// 同一聊天的行动窗口会续接。只有窗口内实际读过的条目才需核对；后来被纠正、
// 撤回、过期或失去来源权限的正文退出旧回执，可按需读取现状。历史调用仍保有执行时的结果。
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
		if current == nil {
			entries, err := s.UserUnderstandings(ctx, memberID, time.Now())
			if err != nil {
				return nil, err
			}
			current = understandingIndex(entries)
			snapshot = recallContextSnapshot(entries)
		}
		if name == "recall" {
			fresh, changed := refreshRecallUnderstanding(raw, current, snapshot)
			if changed {
				return fresh, nil
			}
			return nil, nil
		}
		var page userContextPage
		if json.Unmarshal(raw, &page) != nil {
			return nil, nil
		}
		before := len(page.Understandings)
		page.Understandings = slices.DeleteFunc(page.Understandings, func(old UserUnderstanding) bool {
			return staleRecallUnderstanding(old, current)
		})
		if len(page.Understandings) == before {
			return nil, nil
		}
		page.Update = userUnderstandingChanged
		return json.RawMessage(asJSON(page)), nil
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

// 只把本次真人原话里已经出现的名字提出来。无关工作不查档案，未公开的条目、
// 历史状态及其正文都不会因另一成员碰巧用了相同的词而进入现场。
func (s *Store) cueUserContext(ctx context.Context, member string, messages []Message, unread []string, source string, input map[string]any) error {
	var text []string
	for _, m := range messages {
		if m.AuthorID == "user" && m.Body != "" && (m.ID == source || slices.Contains(unread, m.ID)) {
			text = append(text, strings.ToLower(m.Body))
		}
	}
	if len(text) == 0 {
		return nil
	}
	entries, err := s.UserUnderstandings(ctx, member, time.Now())
	if err != nil {
		return err
	}
	var matches []string
	for _, item := range entries {
		if item.Historical {
			continue
		}
		for _, cue := range item.Cues {
			if slices.Contains(matches, cue) {
				continue
			}
			for _, body := range text {
				if mentionsUserCue(body, strings.ToLower(cue)) {
					matches = append(matches, cue)
					break
				}
			}
		}
	}
	if len(matches) > 0 {
		input["related_user_context"] = map[string]any{"提到的事": matches, "说明": "你们对这些事已有了解或约定，可用 recall 查看。"}
	}
	return nil
}

// 中文连续书写。拉丁词两端按词界匹配，避免把 art 当成 party 中的共同话题。
func mentionsUserCue(text, cue string) bool {
	if cue == "" {
		return false
	}
	word := func(r rune) bool { return unicode.Is(unicode.Latin, r) || unicode.IsDigit(r) || r == '_' }
	first, _ := utf8.DecodeRuneInString(cue)
	last, _ := utf8.DecodeLastRuneInString(cue)
	for start := 0; start < len(text); {
		i := strings.Index(text[start:], cue)
		if i < 0 {
			return false
		}
		i += start
		before, _ := utf8.DecodeLastRuneInString(text[:i])
		after, _ := utf8.DecodeRuneInString(text[i+len(cue):])
		if !(word(first) && word(before)) && !(word(last) && word(after)) {
			return true
		}
		_, width := utf8.DecodeRuneInString(text[i:])
		start = i + width
	}
	return false
}
