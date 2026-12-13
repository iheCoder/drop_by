package model

import (
	"maps"
	"strings"
)

// 不支持原生工具发现时，复用 search_capabilities 作为精简目录。成员点选
// 一个或多个名称后，下一份请求才带相应的参数。计数和生成均经此处。
func LocalTools(history []ChatMessage, defs []ToolDefinition) []ToolDefinition {
	var catalog ToolDefinition
	for _, d := range defs {
		if d.Function.Name == "search_capabilities" {
			catalog = d
			break
		}
	}
	// 模型也用于独立判断和专用任务，不给没有发现入口的请求添加工具。
	if catalog.Discovery == nil {
		return defs
	}
	loaded := map[string]bool{}
	for _, msg := range history {
		if msg.ToolChange != nil {
			for name, version := range msg.ToolChange.Deferred {
				if version == "" {
					delete(loaded, name)
				}
			}
		}
		for _, name := range msg.LoadedTools {
			loaded[name] = true
		}
	}
	var hints []string
	var result []ToolDefinition
	for _, d := range defs {
		name := d.Function.Name
		if d.Discovery != nil && !loaded[name] {
			hints = append(hints, name+" "+d.Discovery.Description)
			continue
		}
		if name != catalog.Function.Name {
			result = append(result, d)
		}
	}
	if len(hints) == 0 {
		return append(result, catalog)
	}
	// 选择完整检索后仍能继续展开其他能力。只修改本次发送的副本。
	schema := map[string]any{"type": "object", "required": []string{"load"}, "additionalProperties": false}
	props := map[string]any{}
	desc := "按名称用 load 展开所需工具的完整参数，下一轮即可调用。"
	if loaded[catalog.Function.Name] {
		schema = maps.Clone(catalog.Function.Parameters.(map[string]any))
		props = maps.Clone(schema["properties"].(map[string]any))
		desc = catalog.Function.Description + " 可用 load 展开其他工具。"
	}
	props["load"] = map[string]any{"type": "array", "items": map[string]string{"type": "string"}, "description": "要展开的工具名称，可多选"}
	schema["properties"] = props
	catalog.Function.Parameters = schema
	catalog.Function.Description = desc + strings.Join(hints, "。")
	catalog.Discovery = nil
	return append(result, catalog)
}
