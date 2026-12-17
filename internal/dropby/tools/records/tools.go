package records

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"drop_by/internal/dropby/model"
	"drop_by/internal/dropby/tools"
)

type OrganizeArgs struct {
	Note                     string   `json:"note"`
	MessageIDs               []string `json:"keep_message_ids"`
	ToolIDs                  []string `json:"keep_tool_run_ids"`
	NextExplorationMemoryIDs []string `json:"next_exploration_memory_ids"`
}

func Organize() model.ToolDefinition {
	return tools.Define("organize_context", "用新便笺和选中的记录替换当前工作窗口。只选留与眼下话题或任务强相关、还需直接使用的记录。结合你的人格、相关领域画像和当前状态回看这段经历，你以后还想记得什么？用自己的话记下在意的具体之处，旁边附上能找回相关原文的来源。其余移出窗口。", map[string]any{
		"note":                        tools.Text("概括和对应的来源索引写在一起，不只留 ID。可为空。"),
		"keep_message_ids":            map[string]any{"type": "array", "items": map[string]string{"type": "string"}, "description": "措辞会影响理解时保留原话，可选本人参与聊天中的消息 ID"},
		"keep_tool_run_ids":           map[string]any{"type": "array", "items": map[string]string{"type": "string"}, "description": "仍需在窗口中使用的工具结果 ID，可以选一次分段读取的结果"},
		"next_exploration_memory_ids": map[string]any{"type": "array", "items": map[string]string{"type": "string"}, "description": "下次自己有空时还想记起哪些经历？可选已有的本人记忆 ID，无需重写。"},
	}, "note")
}

type ReadArgs struct {
	ConversationID        string  `json:"conversation_id"`
	ArgumentsPath         *string `json:"arguments_path"`
	ResultPath            *string `json:"result_path"`
	ID, Query             string
	Limit, Length, Offset int
}

func Read() model.ToolDefinition {
	return tools.Define("read_tool_result", "查找或读取本人可访问的工具记录。省略 id 可按 query 检索或浏览索引，提供 id 按需读取正文。", map[string]any{"id": tools.Text("真实 tool_run ID"), "offset": map[string]any{"type": "integer", "minimum": 0},
		"conversation_id": tools.Room(),
		"limit":           tools.Limit(),
		"query":           tools.Text("省略 id 时检索当前聊天可见工具的参数和结果；提供 id 时从 offset 起定位此文本"),
		"arguments_path":  tools.Text("按 ID 只读入参字段，如 /messages/0。"),
		"result_path":     tools.Text("按 ID 只读结果字段。路径按 JSON Pointer，query、offset、length 作用于选中内容。"),
		"length":          map[string]any{"type": "integer", "minimum": 1, "description": "正文读取字符数；省略默认 5000"},
	})
}

// 原始字段和回执正文使用相同的字符坐标，成员给出的长度只在省略时取默认值。
func (a ReadArgs) Page(body string, page map[string]any) (any, error) {
	if a.Length < 0 {
		return nil, fmt.Errorf("读取数量不能为负数")
	}
	if a.Length == 0 {
		a.Length = 5000
	}
	chars := []rune(body)
	if a.Offset < 0 || a.Offset > len(chars) {
		return nil, fmt.Errorf("读取位置无效")
	}
	if a.ArgumentsPath != nil || a.ResultPath != nil {
		page["total_chars"] = len(chars)
	}
	if a.Query != "" {
		suffix := string(chars[a.Offset:])
		position := strings.Index(suffix, a.Query)
		if position < 0 {
			miss := map[string]any{"tool_run_id": a.ID, "found": false}
			if a.ArgumentsPath != nil {
				miss["arguments_path"], miss["total_chars"] = *a.ArgumentsPath, len(chars)
			} else if a.ResultPath != nil {
				miss["result_path"], miss["total_chars"] = *a.ResultPath, len(chars)
			}
			return miss, nil
		}
		a.Offset += utf8.RuneCountInString(suffix[:position])
	}
	end := a.Offset + min(a.Length, len(chars)-a.Offset)
	page["content"], page["next_offset"], page["has_more"] = string(chars[a.Offset:end]), end, end < len(chars)
	return page, nil
}

// 路径按 JSON Pointer 定位对象键或数组元素。保留非字符串节点的 JSON
// 原貌（含大整数）；字符串则先解码，换行和中文都按正文本身分页。
func FieldText(raw, path string) (string, error) {
	value := json.RawMessage(raw)
	if !json.Valid(value) {
		return "", fmt.Errorf("原件不是有效 JSON")
	}
	if path != "" {
		if !strings.HasPrefix(path, "/") {
			return "", fmt.Errorf("字段路径应以 / 开头")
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
					return "", fmt.Errorf("字段数组下标无效：%s", token)
				}
				value = items[index]
			default:
				return "", fmt.Errorf("该值没有子字段：%s", path)
			}
			if len(value) == 0 {
				return "", fmt.Errorf("字段路径不存在：%s", path)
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
