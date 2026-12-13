package mcptools

import (
	"encoding/json"

	"drop_by/internal/dropby/model"
	"drop_by/internal/dropby/tools"
)

type Args struct {
	ID        string          `json:"id"`
	Arguments json.RawMessage `json:"arguments"`
}

func Definition() model.ToolDefinition {
	return tools.Deferred(tools.Define("call_mcp_tool", "调用已连接的外部工具。用 search_capabilities 查找 mcp: 开头的 ID，parameters=true 可查看原始声明。", map[string]any{
		"id":        tools.Text("搜索结果的完整 ID，如 mcp:服务名:工具名"),
		"arguments": map[string]any{"type": "object", "additionalProperties": true, "description": "原生 inputSchema 对应的参数对象"},
	}, "id", "arguments"), "external_tools", "调用已接入的 MCP 外部工具")
}
