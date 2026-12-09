package dropby

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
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
	case "read_page", "search", "read_tool_result":
	default:
		return body
	}
	var receipt toolReceipt
	if json.Unmarshal([]byte(body), &receipt) != nil || receipt.Status != "succeeded" || receipt.ID == "" || len(receipt.Result) == 0 {
		return body
	}

	// 从原调用取标题、链接和查询词。只有本人的其他自由活动里真正落库的结果
	// 才能收起；若上次回读了整份网页，也找回同一个原件，保留专门读出的一小段。
	var sourceID, title, url, query string
	err := s.db.QueryRowContext(ctx, `SELECT src.id, coalesce(json_extract(src.result,'$.title'),''),
		coalesce(json_extract(src.arguments,'$.url'),json_extract(src.result,'$.url'),''),
		coalesce(json_extract(src.arguments,'$.query'),'')
		FROM tool_runs r JOIN work w ON w.id=r.work_id
		JOIN tool_runs src ON src.id=CASE WHEN r.name='read_tool_result' THEN json_extract(r.result,'$.tool_run_id') ELSE r.id END
		WHERE r.id=? AND r.name=? AND r.member_id=? AND w.kind='explore' AND w.conversation_id IS NULL AND w.id<>?
		AND r.status='succeeded' AND src.status='succeeded'
		AND (src.id=r.id OR json_extract(r.result,'$.content')=src.result)
		AND ((src.name='read_page' AND length(json_extract(src.result,'$.content'))>0)
			OR (src.name='search' AND json_array_length(src.result,'$.results')>0))`,
		receipt.ID, name, w.MemberID, w.ID).Scan(&sourceID, &title, &url, &query)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			slog.WarnContext(ctx, "无法核对旧网页的回读线索，沿用原回执", "work", w.ID, "tool_run_id", receipt.ID, "error", err)
		}
		return body
	}
	ref := receipt.referenceFields("archived")
	ref["read_with"] = "read_tool_result"
	if sourceID != receipt.ID {
		ref["source_tool_run_id"] = sourceID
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
	return asJSON(ref)
}
