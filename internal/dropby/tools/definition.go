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
