package dropby

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// 省略时使用默认页长；调用者显式给出的数量不再被压成固定上限。
func readDefault(values []int, index, fallback int) int {
	if len(values) > index && values[index] > 0 {
		return values[index]
	}
	return fallback
}

// 从持久记录检索资料，不依赖默认上下文最近几条的窗口。先应用原有可见性，
// 再分页，避免私有记忆占用页位或通过资料目录暴露。
func (t *Toolbox) toolIndex(room, member, query string, offset, limit int) (any, error) {
	if offset < 0 {
		return nil, fmt.Errorf("读取位置无效")
	}
	if limit == 0 {
		limit = 12
	}
	rows, err := t.Store.db.Query(`SELECT id,member_id,name,arguments,result,created_at,reread_at,status FROM tool_runs WHERE (conversation_id=? OR (conversation_id='' AND member_id=?)) AND (conversation_id<>'' OR member_id=?) AND (instr(arguments,?)>0 OR instr(result,?)>0) ORDER BY rowid DESC`, room, member, member, query, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []map[string]any{}
	skipped := 0
	more := false
	for rows.Next() {
		var run ToolRun
		var arguments string
		if err := rows.Scan(&run.ID, &run.MemberID, &run.Name, &arguments, &run.Result, &run.CreatedAt, &run.RereadAt, &run.Status); err != nil {
			return nil, err
		}
		if !toolResultVisibleTo(run, member) || run.Name == "read_tool_result" {
			continue
		}
		if skipped < offset {
			skipped++
			continue
		}
		if len(items) == limit {
			more = true
			break
		}
		// 索引只负责发现入口；正文由同一工具按 id、query、offset、length 回读。
		item := map[string]any{"id": run.ID, "member_id": run.MemberID, "name": run.Name, "arguments": arguments, "created_at": run.CreatedAt, "status": run.Status, "result": sharedToolResult(strings.TrimSpace(run.contextResult()))}
		if run.RereadAt != "" {
			item["reread_at"] = run.RereadAt
		}
		items = append(items, item)
	}
	return map[string]any{"records": items, "next_offset": offset + len(items), "has_more": more}, rows.Err()
}

// 路径按 JSON Pointer 定位对象键或数组元素。保留非字符串节点的 JSON
// 原貌（含大整数）；字符串则先解码，换行和中文都按正文本身分页。
func toolArgumentText(raw, path string) (string, error) {
	value := json.RawMessage(raw)
	if !json.Valid(value) {
		return "", fmt.Errorf("原调用入参不是有效 JSON")
	}
	if path != "" {
		if !strings.HasPrefix(path, "/") {
			return "", fmt.Errorf("入参路径应以 / 开头")
		}
		for _, token := range strings.Split(path[1:], "/") {
			key := strings.ReplaceAll(strings.ReplaceAll(token, "~1", "/"), "~0", "~")
			switch bytes.TrimSpace(value)[0] {
			case '{':
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(value, &fields); err != nil {
					return "", err
				}
				value = fields[key]
			case '[':
				var items []json.RawMessage
				if err := json.Unmarshal(value, &items); err != nil {
					return "", err
				}
				index, err := strconv.Atoi(key)
				if err != nil || index < 0 || index >= len(items) || strconv.Itoa(index) != key {
					return "", fmt.Errorf("入参数组下标无效：%s", token)
				}
				value = items[index]
			default:
				return "", fmt.Errorf("该入参值没有子字段：%s", path)
			}
			if len(value) == 0 {
				return "", fmt.Errorf("入参路径不存在：%s", path)
			}
		}
	}
	if bytes.TrimSpace(value)[0] == '"' {
		var body string
		err := json.Unmarshal(value, &body)
		return body, err
	}
	return string(value), nil
}
