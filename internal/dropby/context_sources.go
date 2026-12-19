package dropby

import (
	"encoding/json"
	"slices"
	"strings"
)

// 只有工具已经存下完整结果时才能用回读入口。状态说的是执行结果，
// delivery 说的是模型收到多少，二者不能混用，否则会把已发送当成待发送。
func toolResultReference(content, delivery string) string {
	var receipt toolReceipt
	if json.Unmarshal([]byte(content), &receipt) != nil || receipt.ID == "" || len(receipt.Result) == 0 {
		return content
	}
	if encoded := receipt.reference(delivery); len(encoded) < len(content) {
		return encoded
	}
	return content
}

func (receipt toolReceipt) reference(delivery string) string {
	return asJSON(receipt.referenceFields(delivery))
}

func (receipt toolReceipt) referenceFields(delivery string) map[string]string {
	ref := map[string]string{"tool_run_id": receipt.ID, "status": receipt.Status, "delivery": delivery}
	if receipt.StartedAt != "" {
		ref["started_at"] = receipt.StartedAt
	}
	if receipt.RereadAt != "" {
		ref["reread_at"] = receipt.RereadAt
	}
	// 正文换成回读入口，原本可见的错误时间仍属于这项操作。
	if receipt.Status == "failed" || receipt.Status == "cancelled" {
		var failure struct {
			FailedAt string `json:"failed_at"`
		}
		if json.Unmarshal(receipt.Result, &failure) == nil && failure.FailedAt != "" {
			ref["failed_at"] = failure.FailedAt
		}
	}
	if delivery == "deferred" {
		ref["detail"] = "本次结果超过可用窗口，尚未完整交付。用 external_recall 按此 ID 读取 /result，可用 keyword 定位，用 offset 和 length 分段读。"
	}
	return ref
}

func readOrganizedReceipts(item ChatMessage) []organizedReceipt {
	if item.Role != "user" || len(item.ResponseItems) != 0 {
		return nil
	}
	body, ok := strings.CutPrefix(item.Content, organizedReceiptsPrefix)
	if !ok {
		return nil
	}
	var receipts []organizedReceipt
	if json.Unmarshal([]byte(body), &receipts) != nil {
		return nil
	}
	return receipts
}

// 只在硬上限不足时使用。选出一份已落库且当前工具确实能够回读的正文，
// 每次换出后重新核对容量。单独选中的段落和小回执可以照常随行。
func deferLargestSource(window []ChatMessage, canReadHistory, canReadResults, canReadSkills bool) bool {
	var saved int
	var replace func()
	consider := func(gain int, apply func()) {
		if gain > saved {
			saved, replace = gain, apply
		}
	}
	const messageReference = "全文尚未交付。用 recall 按本条消息 ID、offset 和 length 分段读。"
	for i, item := range window {
		if canReadResults && item.Role == "tool" {
			ref := toolResultReference(item.Content, "deferred")
			consider(len(item.Content)-len(ref), func() { window[i].Content = ref })
			continue
		}
		if item.Role != "user" || len(item.ResponseItems) > 0 {
			continue
		}
		// 消息保留原 ID、作者和来源。回读说明独立于 body，不能充当作者原话。
		if prefix, msgs, ok := messageBlock(item); ok && prefix != "" {
			for j, msg := range msgs {
				// 技能与真人原话各自可读。一次只换出一份正文，保留同条消息中仍放得下的技能。
				if canReadSkills {
					const ref = "技能全文超出窗口，尚未交付。用 load_skill 指定 name、offset 和 limit 按字符分段读。"
					for k, skill := range msg.RequestedSkills {
						consider(len(skill.Content)-len(ref), func() {
							msgs[j].RequestedSkills[k] = requestedSkill{Name: skill.Name, Issue: ref}
							window[i].Content = prefix + asJSON(msgs)
						})
					}
				}
				if !canReadHistory || msg.ConversationID == "" || msg.ID == "" {
					continue
				}
				consider(len(msg.Body)-len(messageReference), func() {
					msgs[j].Body, msgs[j].BodyReference = "", messageReference
					window[i].Content = prefix + asJSON(msgs)
				})
			}
			continue
		}
		if raw, ok := strings.CutPrefix(item.Content, organizedContextPrefix); ok {
			var org organizedContext
			if json.Unmarshal([]byte(raw), &org) != nil {
				continue
			}
			commit := func() { window[i].Content = organizedContextPrefix + asJSON(org) }
			if canReadHistory {
				for j, msg := range org.Messages {
					if msg.ID == "" || msg.ConversationID == "" {
						continue
					}
					consider(len(msg.Body)-len(messageReference), func() {
						org.Messages[j].Body, org.Messages[j].BodyReference = "", messageReference
						commit()
					})
				}
			}
			if canReadResults {
				for j, run := range org.ToolRuns {
					if run.ID == "" {
						continue
					}
					ref := run.receipt().reference("deferred")
					consider(len(run.Result)-len(ref), func() {
						org.ToolRuns[j].Result = ref
						commit()
					})
					// 保存失败时，大草稿可能只在入参中。按原调用 ID 和路径仍能精确回读。
					args := json.RawMessage(asJSON(map[string]string{"tool_run_id": run.ID, "delivery": "deferred", "detail": "本次提交的参数还没有完整交付。用 external_recall，id 填本次 tool_run_id，path 填 /arguments 或其中的字段路径。"}))
					consider(len(run.Arguments)-len(args), func() {
						org.ToolRuns[j].Arguments = args
						commit()
					})
				}
			}
			continue
		}
		if canReadResults {
			receipts := readOrganizedReceipts(item)
			for j, receipt := range receipts {
				ref := toolResultReference(receipt.Result, "deferred")
				consider(len(receipt.Result)-len(ref), func() {
					receipts[j].Result = ref
					window[i].Content = organizedReceiptsPrefix + asJSON(receipts)
				})
			}
		}
	}
	if replace == nil {
		return false
	}
	replace()
	return true
}

// 原生压缩有时仍会保留旧原话。从原始前缀创建一个较小的候选窗口，
// 只换掉应用知道如何回查的内容。函数参数和供应商原生输出保持原样。
func referenceOldContext(history []ChatMessage, canReadHistory, canReadResults bool) ([]ChatMessage, bool) {
	result := slices.Clone(history)
	changed := false
	for i, item := range result {
		content := item.Content
		if canReadHistory {
			if _, messages, ok := messageBlock(item); ok && len(messages) > 0 {
				recoverable := true
				for j := range messages {
					recoverable = recoverable && messages[j].ID != "" && messages[j].ConversationID != ""
					messages[j].Body = ""
					messages[j].RequestedSkills = nil
				}
				if recoverable {
					ref := archivedChatPrefix + asJSON(messages)
					if len(ref) < len(content) {
						content = ref
					}
				}
			}
		}
		if canReadResults && item.Role == "tool" {
			content = toolResultReference(content, "archived")
		} else if canReadResults {
			receipts := readOrganizedReceipts(item)
			for j := range receipts {
				receipts[j].Result = toolResultReference(receipts[j].Result, "archived")
			}
			if len(receipts) > 0 {
				ref := organizedReceiptsPrefix + asJSON(receipts)
				if len(ref) < len(content) {
					content = ref
				}
			}
		}
		if content != item.Content {
			result[i].Content = content
			changed = true
		}
	}
	return result, changed
}
