package dropby

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"drop_by/internal/dropby/tools/browser"
	"drop_by/internal/dropby/tools/records"
)

// 列表和按 ID 查阅共用同一套来源及字段选择。只略过正在执行的这次检索，
// 否则它总能在自己的参数里找到检索词。已完成的查询和其他在途调用可照常检索。
func (u *toolUse) externalRecall(a records.ReadArgs) (any, error) {
	s, member := u.box.Store, u.member.ID
	if strings.TrimSpace(a.SQL) != "" {
		scope := a.ConversationID != "" || a.MemberID != "" || a.WorkID != "" || a.StartTime != "" || a.EndTime != ""
		source := a.ID != "" || a.Path != "" || len(a.Keyword) > 0 || len(a.Tools) > 0 || a.Status != ""
		if scope || source || a.Pattern != "" || a.Structure || len(a.Ranges) > 0 || a.Length > 0 || a.Offset != 0 || a.Limit != 0 {
			return nil, fmt.Errorf(recallSQLHint)
		}
		return s.queryRecallSQL(u.ctx, a.SQL)
	}
	plan, err := planRecall(recallRequest{ID: a.ID, Path: a.Path, Pattern: a.Pattern, Keyword: a.Keyword, Structure: a.Structure, Ranges: a.Ranges, Offset: a.Offset, Length: a.Length, Limit: a.Limit})
	if err != nil {
		return nil, err
	}
	if a.Path != "" && a.Path != "/arguments" && a.Path != "/result" && !strings.HasPrefix(a.Path, "/arguments/") && !strings.HasPrefix(a.Path, "/result/") {
		return nil, fmt.Errorf("path 从 /arguments 或 /result 开始")
	}
	period, err := recallTimes(a.StartTime, a.EndTime)
	if err != nil {
		return nil, err
	}
	// 生成图跨聊天分享后（如私聊或个人探索生图再发进群），回读资格以作者身份或实际分享到的
	// 聊天参与关系为准，不再要求调用者参与原生成会话，与看图、改图和工作区导入保持一致。
	query := `SELECT id,work_id,conversation_id,member_id,name,arguments,result,created_at,reread_at,status
 FROM tool_runs t WHERE t.id<>? AND (
  (t.name<>'generate_image' AND ((t.conversation_id='' AND t.member_id=?) OR t.conversation_id IN (SELECT conversation_id FROM participants WHERE member_id=?)))
  OR (t.name='generate_image' AND ` + generatedImageRunVisibleSQL + `)
 )`
	args := []any{u.run.ID, member, member, member, member}
	for _, f := range []struct{ column, value string }{{"id", a.ID}, {"work_id", a.WorkID}, {"member_id", a.MemberID}, {"conversation_id", a.ConversationID}, {"status", a.Status}} {
		if f.value != "" {
			query += " AND " + f.column + "=?"
			args = append(args, f.value)
		}
	}
	if len(a.Tools) > 0 {
		query += " AND name IN (SELECT value FROM json_each(?))"
		args = append(args, asJSON(a.Tools))
	}
	// 调用时间统一以 UTC 写入。去掉 Z 后比较，避免小数位数不同造成相邻记录倒序。
	rows, err := s.db.QueryContext(u.ctx, query+" ORDER BY rtrim(created_at,'Z') DESC,rowid DESC", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := []map[string]any{}
	skipped, more := 0, false
	for rows.Next() {
		var r ToolRun
		var arguments string
		if err := rows.Scan(&r.ID, &r.WorkID, &r.ConversationID, &r.MemberID, &r.Name, &arguments, &r.Result, &r.CreatedAt, &r.RereadAt, &r.Status); err != nil {
			return nil, err
		}
		at, _ := time.Parse(time.RFC3339Nano, r.CreatedAt)
		if !toolResultVisibleTo(r, member) || !period.contains(at) {
			continue
		}
		item := map[string]any{"tool_run_id": r.ID, "work_id": r.WorkID, "conversation_id": r.ConversationID, "member_id": r.MemberID, "name": r.Name, "created_at": r.CreatedAt, "status": r.Status}
		if r.RereadAt != "" {
			item["reread_at"] = r.RereadAt
		}
		// 截图保持原来的交付方式。列表和结构不附带图片，仍可按具体路径读取保存的字段。
		result := r.Result
		if r.Name == "browser" && (a.Path == "" || a.Path == "/result") {
			original, image := browser.Original(r.ID, json.RawMessage(result))
			result = string(original)
			if image && a.ID != "" && !a.Structure {
				item["browser_image_id"] = r.ID
			}
		}
		if r.Name == "generate_image" && r.Status == "succeeded" && a.ID != "" && !a.Structure && (a.Path == "" || a.Path == "/result") {
			item["generated_image_run_id"] = r.ID
		}
		fields := []recallField{toolField("/arguments", arguments)}
		if result != "" {
			fields = append(fields, toolField("/result", result))
		} else if a.ID != "" && (a.Path == "/result" || strings.HasPrefix(a.Path, "/result/")) {
			return nil, fmt.Errorf("这次调用尚未留下结果")
		} else {
			item["result_available"] = false
		}
		fields, err = selectRecallFields(fields, a.Path)
		if err != nil {
			if a.ID != "" {
				return nil, err
			}
			continue
		}
		if a.Path != "" {
			item["path"] = a.Path
		}
		var body string
		if a.Path != "" {
			body = fields[0].text
		} else {
			item["parts"] = map[string]int{"/arguments": utf8.RuneCountInString(arguments), "/result": utf8.RuneCountInString(result)}
			if plan.re == nil || a.Length == -1 {
				body = arguments
				if result != "" {
					body += "\n" + result
				}
			}
		}
		if a.ID != "" {
			if err := plan.open(fields, textField("", body), item); err != nil {
				return nil, err
			}
			if item["found"] == false {
				delete(item, "browser_image_id")
				delete(item, "generated_image_run_id")
			}
			return item, nil
		}
		if plan.re != nil {
			hits := plan.find(fields)
			if len(hits.positions) == 0 {
				continue
			}
			hit := hits.positions[0]
			item["path"], item["position"], item["match"] = hit.Path, hit.Start, hits.segments[0].Content
			item["total_chars"] = hits.totalChars
		} else if a.Length != -1 {
			item["match"] = previewText(body, a.Length)
		}
		if skipped < a.Offset {
			skipped++
			continue
		}
		if len(items) == plan.limit {
			more = true
			break
		}
		if a.Length == -1 {
			item["content"] = body
			delete(item, "match")
		}
		if plan.re == nil {
			item["total_chars"] = utf8.RuneCountInString(body)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if a.ID != "" {
		return nil, fmt.Errorf("找不到符合条件的工具调用")
	}
	page := map[string]any{"records": items, "count": len(items), "next_offset": a.Offset + len(items), "has_more": more}
	// 查询本身也会成为一条记录。返回本次调用之前的截止时间，续页时可固定范围。
	if cutoff, e := time.Parse(time.RFC3339Nano, u.run.CreatedAt); e == nil {
		cutoff = cutoff.Add(-time.Nanosecond)
		if !period.end.IsZero() && period.end.Before(cutoff) {
			cutoff = period.end
		}
		page["end_time"] = cutoff.Format(time.RFC3339Nano)
	}
	return page, nil
}

// 日志中也有纯文本（如以 [ERROR] 开头的输出），不能仅凭首字符认作 JSON 数组。
func toolField(path, raw string) recallField {
	if !json.Valid([]byte(raw)) {
		return textField(path, raw)
	}
	return jsonField(path, raw)
}
