package dropby

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"log/slog"
)

// StartedAt 来自最初的工具记录。失败的返回时间随错误一起保存，
// 因而重放一次回执或隔天继续行动，都能读到同一次操作的时间。
type toolReceipt struct {
	ID        string          `json:"tool_run_id,omitempty"`
	Status    string          `json:"status"`
	StartedAt string          `json:"started_at,omitempty"`
	RereadAt  string          `json:"reread_at,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
}

func (run ToolRun) receipt() toolReceipt {
	raw := json.RawMessage(run.contextResult())
	if run.Status == "failed" {
		raw = factualToolFailure(raw)
	}
	return toolReceipt{ID: run.ID, Status: run.Status, StartedAt: run.CreatedAt, RereadAt: run.RereadAt, Result: raw}
}

// 旧版预算回执额外附了一句行动建议。成员接续时只需当时的原始拒绝和未发送状态。
func factualToolFailure(raw json.RawMessage) json.RawMessage {
	if !bytes.Contains(raw, []byte(`"previous_budget_rejection"`)) {
		return raw
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || string(fields["status"]) != `"not_sent"` || fields["previous_budget_rejection"] == nil {
		return raw
	}
	var reason string
	if json.Unmarshal(fields["reason"], &reason) != nil || reason != "上次额度不足，受阻的那次请求没有发出；请按当前情况重新决定。" {
		return raw
	}
	delete(fields, "reason")
	return json.RawMessage(asJSON(fields))
}

// 旧工作窗口可能已经保存了完整回执、缩短的回读入口或同批整理的回执。
// 只在加载时为缺时间的旧记录查原调用，保留各自已选的内容和交付状态。
func (s *Store) dateStoredToolReceipts(history []ChatMessage) {
	date := func(content *string) {
		var header struct {
			ID        string `json:"tool_run_id"`
			StartedAt string `json:"started_at"`
			Status    string `json:"status"`
			Reason    string `json:"reason"`
		}
		if json.Unmarshal([]byte(*content), &header) != nil {
			return
		}
		if header.Status == "not_executed" && header.Reason == "恢复时先结合最新情况重新决定" {
			*content = asJSON(toolReceipt{Status: header.Status})
			return
		}
		if header.ID == "" || header.StartedAt != "" {
			return
		}
		var started string
		err := s.db.QueryRow("SELECT created_at FROM tool_runs WHERE id=?", header.ID).Scan(&started)
		if err != nil && err != sql.ErrNoRows {
			// 正文已保存在历史中。补充日期不能决定这次探索能否继续。
			slog.Warn("未能补充旧工具记录的时间", "tool_run_id", header.ID, "error", err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(*content), &fields); err != nil {
			return
		}
		oldResult := fields["result"]
		if header.Status == "failed" && oldResult != nil {
			fields["result"] = factualToolFailure(oldResult)
		}
		if started != "" {
			fields["started_at"] = json.RawMessage(asJSON(started))
		} else if bytes.Equal(oldResult, fields["result"]) {
			return
		}
		*content = asJSON(fields)
	}
	for i := range history {
		item := &history[i]
		if item.Role == "tool" {
			date(&item.Content)
			continue
		}
		batch := readOrganizedReceipts(*item)
		changed := false
		for j := range batch {
			original := batch[j].Result
			date(&batch[j].Result)
			changed = changed || original != batch[j].Result
		}
		if changed {
			item.Content = organizedReceiptsPrefix + asJSON(batch)
		}
	}
}
