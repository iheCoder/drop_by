// Package tools 定义成员工具共用的模型声明格式。调用身份、授权和事务由宿主负责。
package tools

import "drop_by/internal/dropby/model"

func Define(name, desc string, properties map[string]any, required ...string) model.ToolDefinition {
	// JSON Schema 的 required 必须是数组；无必填参数的检索工具传 []，不能传 null。
	if required == nil {
		required = []string{}
	}
	return model.ToolDefinition{Type: "function", Function: model.ToolFunction{Name: name, Description: desc, Parameters: map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}}}
}

func Text(desc string) any { return map[string]string{"type": "string", "description": desc} }

// Deferred 只改变工具的发现方式。成员授权及当前场景仍由工具箱决定。
func Deferred(def model.ToolDefinition, group, hint string) model.ToolDefinition {
	def.Discovery = &model.ToolGroup{Name: group, Description: hint}
	return def
}

func Room() any { return Text("可选，自己参与的聊天 ID；省略使用当前场景") }
func Limit() any {
	return map[string]any{"type": "integer", "minimum": 1, "description": "列表条数；省略使用默认值"}
}
