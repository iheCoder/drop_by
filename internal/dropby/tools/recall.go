package tools

import "encoding/json"

// 单个原词和多个候选词共用一套匹配逻辑。
type Keywords []string

func (k *Keywords) UnmarshalJSON(raw []byte) error {
	if len(raw) > 0 && raw[0] == '"' {
		var word string
		if err := json.Unmarshal(raw, &word); err != nil {
			return err
		}
		*k = Keywords{word}
		return nil
	}
	return json.Unmarshal(raw, (*[]string)(k))
}

// 两个检索入口使用同一套记录阅读参数。各自的来源、筛选和路径说明留在各自的声明中。
func RecallFields(fields map[string]any) map[string]any {
	fields["keyword"] = map[string]any{"description": "按原词查找。传多个词时，命中任意一个即可。指定 id 时，返回这条记录中的匹配位置和附近原文。", "anyOf": []any{map[string]any{"type": "string"}, map[string]any{"type": "array", "items": map[string]string{"type": "string"}}}}
	fields["pattern"] = Text("用正则表达式查找，采用 RE2 语法。支持 (?i) 忽略大小写、(?m) 按行匹配。与 keyword 分开使用。指定 id 时，在这条记录中查找。")
	fields["structure"] = map[string]any{"type": "boolean", "description": "指定 id 后传 true，查看记录或 path 所指内容的结构，列出字段路径、类型、文本长度或子项数量，不展开长原文。"}
	size := func(description string) any {
		return map[string]any{"description": description, "type": "integer", "anyOf": []any{map[string]any{"enum": []any{-1}}, map[string]any{"minimum": 1}}}
	}
	fields["limit"] = size("每页返回的记录条数。在指定记录内搜索时，控制返回的匹配处数。查看结构时控制返回的子项数。默认 12，填 -1 返回全部。")
	fields["offset"] = map[string]any{"type": "integer", "description": "浏览记录、查看匹配或结构时，跳过相应数量的结果。直接阅读时，从第几个字符开始，0 表示开头，负数从末尾倒数。默认 0。续读或翻页可使用返回的 next_offset。"}
	fields["length"] = size("直接阅读时取多少个字符，默认 3000。搜索时控制每条记录的预览长度或每处匹配的片段长度，默认 200。填 -1 读取所选内容的完整原文。")
	fields["ranges"] = map[string]any{"type": "array", "items": map[string]any{"type": "array", "minItems": 2, "maxItems": 2, "items": map[string]any{"type": "integer"}}, "description": "指定 id 后选择一个或多个字符区间，每项为 [起点, 终点)，从 0 计数，终点填 -1 表示到末尾。直接读取这些区间，或配合 keyword、pattern 只在这些区间内搜索。"}
	fields["sql"] = Text("对 Drop By 业务数据库执行只读 SQLite 查询。可用 sqlite_schema 查看表和索引，用 PRAGMA table_info(表名) 查看字段。筛选、排序和分页直接写在 SQL 中。可查所有成员的记录，使用和分享时请留意来源与私密性。默认预览查询结果，配合 length=-1 完整读取。")
	return fields
}
