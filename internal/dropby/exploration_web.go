package dropby

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"unicode/utf8"
)

// 开场只处理工作窗口里的普通工具回执，以及和整理同时执行的工具回执。
// 成员明确选留的全文在便笺的 tool_runs 中；便笺和供应商原生压缩记录都不拆开。
func (s *Store) referencePreviousWebResults(ctx context.Context, w Work, history []ChatMessage) {
	calls := make(map[string]string)
	for i := range history {
		item := &history[i]
		for _, call := range item.ToolCalls {
			calls[call.ID] = call.Function.Name
		}
		if item.PendingDelivery {
			continue
		}
		if item.Role == "tool" {
			item.Content = s.previousWebReference(ctx, w, calls[item.ToolCallID], item.Content)
			continue
		}
		batch := readOrganizedReceipts(*item)
		changed := false
		for j, receipt := range batch {
			body := s.previousWebReference(ctx, w, receipt.Name, receipt.Result)
			if body != receipt.Result {
				batch[j].Result = body
				changed = true
			}
		}
		if changed {
			item.Content = organizedReceiptsPrefix + asJSON(batch)
		}
	}
}

func (s *Store) previousWebReference(ctx context.Context, w Work, name, body string) string {
	switch name {
	case "web", "read_page", "search", "browser", "external_recall":
	default:
		return body
	}
	if w.ConversationID != "" && name != "browser" && name != "external_recall" {
		return body
	}
	var receipt toolReceipt
	if json.Unmarshal([]byte(body), &receipt) != nil || receipt.Status != "succeeded" || receipt.ID == "" || len(receipt.Result) == 0 {
		return body
	}

	// 从原调用取标题、链接和查询词。聊天只处理上一项工作的浏览器资料，个人探索沿用原网页范围。
	// 只有本人实际读过且真正落库的结果
	// 才能收起；若上次回读了整份网页，也找回同一个原件，保留专门读出的一小段。
	var sourceID, sourceStatus, title, url, query string
	var browserArgs []byte
	err := s.db.QueryRowContext(ctx, `SELECT src.id, src.status, coalesce(json_extract(src.result,'$.title'),''),
		coalesce(json_extract(src.arguments,'$.url'),json_extract(src.result,'$.url'),''),
		coalesce(json_extract(src.arguments,'$.query'),''),
		CASE WHEN src.name='browser' THEN src.arguments END
		FROM tool_runs r JOIN work w ON w.id=r.work_id
		JOIN tool_runs src ON src.id=CASE WHEN r.name='external_recall' THEN json_extract(r.result,'$.tool_run_id') ELSE r.id END
		WHERE r.id=? AND r.name=? AND r.member_id=? AND w.id<>?
		AND r.conversation_id=? AND ((w.kind='explore' AND w.conversation_id IS NULL)
			OR (w.conversation_id IS NOT NULL AND src.name='browser'))
		AND r.status='succeeded'
		AND ((src.status='succeeded' AND (src.id=r.id OR json_extract(r.result,'$.content') IN (src.result,src.arguments||char(10)||src.result)))
			OR (src.name='browser' AND r.name='external_recall' AND json_extract(r.result,'$.browser_image_id')=src.id))
		AND (src.name='browser' OR (src.name IN ('web','read_page') AND length(json_extract(src.result,'$.content'))>0)
			OR (src.name='web' AND json_array_length(src.result,'$.pages')>0) OR (src.name IN ('web','search') AND json_array_length(src.result,'$.results')>0))`,
		receipt.ID, name, w.MemberID, w.ID, w.ConversationID).Scan(&sourceID, &sourceStatus, &title, &url, &query, &browserArgs)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			slog.WarnContext(ctx, "无法核对旧网页的回读线索，沿用原回执", "work", w.ID, "tool_run_id", receipt.ID, "error", err)
		}
		return body
	}
	ref := receipt.referenceFields("archived")
	ref["read_with"] = "external_recall"
	if sourceID != receipt.ID {
		ref["source_tool_run_id"] = sourceID
	}
	if browserArgs != nil {
		// 截图回读交付的是去掉图片字节的正文和一份整图，不能与库中原图直接
		// 比较。用回读的字符坐标辨认摘读，摘读保留原文，只撤下自动附带的整图。
		result := string(receipt.Result)
		if sourceID != receipt.ID {
			var page struct {
				Content    string
				NextOffset int    `json:"next_offset"`
				HasMore    bool   `json:"has_more"`
				Path       string `json:"path"`
				ImageID    string `json:"browser_image_id"`
			}
			if json.Unmarshal(receipt.Result, &page) != nil || (page.Path != "" && page.Path != "/result") {
				return body
			}
			// 截图完成与工作取消可能同时发生。回读成功不代表原操作成功，
			// 保留原始失败说明和执行证据，和局部摘读一样只去掉附图。
			if sourceStatus != "succeeded" || page.HasMore || page.NextOffset != utf8.RuneCountInString(page.Content) {
				if page.ImageID != sourceID {
					return body
				}
				var fields map[string]json.RawMessage
				if json.Unmarshal(receipt.Result, &fields) != nil {
					return body
				}
				delete(fields, "browser_image_id")
				receipt.Result = json.RawMessage(asJSON(fields))
				return asJSON(receipt)
			}
			result = page.Content
			if page.Path == "" {
				result = strings.TrimPrefix(result, string(browserArgs)+"\n")
			}
		}
		// 和最近行动使用相同的页面、目标与反馈。引用不带快照、查找列表或
		// browser_image_id，组装下一次模型请求时也就不会重新装入原图。
		step := browserActivity(ToolRun{Status: receipt.Status, Arguments: browserArgs, Result: result})
		ref["action"] = step.Label
		if step.Target != "" {
			ref["target"] = step.Target
		}
		if step.Outcome != "" {
			ref["outcome"] = step.Outcome
		}
		if step.URL != "" {
			url = step.URL
		}
		if step.Page != "" && step.Page != step.URL {
			title = step.Page
		}
		if step.Destination != "" {
			ref["destination"] = step.Destination
		}
	}
	if title != "" {
		ref["title"] = title
	}
	if url != "" {
		ref["url"] = url
	}
	if query != "" {
		ref["query"] = query
	}
	encoded := asJSON(ref)
	if w.ConversationID != "" && len(encoded) >= len(body) && !strings.Contains(body, `"browser_image_id"`) {
		return body
	}
	return encoded
}
