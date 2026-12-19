package records

import (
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
	ConversationID        string `json:"conversation_id"`
	MemberID              string `json:"member_id"`
	WorkID                string `json:"work_id"`
	StartTime             string `json:"start_time"`
	EndTime               string `json:"end_time"`
	Keyword               tools.Keywords
	Pattern               string
	Structure             bool
	Ranges                [][]int
	Tools                 []string
	Status, ID, Path, SQL string
	Limit, Length, Offset int
}

func ExternalRecall() model.ToolDefinition {
	return tools.Define("external_recall", "检索使用工具时留下的调用日志，包括提交的参数、执行过程中保存的信息和返回的结果。可以组合筛选条件浏览最近的调用，也可以按原词或正则表达式查找。找到记录后，可以查看结构、在其中搜索或分段阅读。", tools.RecallFields(map[string]any{
		"tools":           map[string]any{"description": "按工具名称筛选，可多选。", "type": "array", "items": map[string]any{"type": "string"}},
		"status":          map[string]any{"description": "按调用状态查。running 执行中，succeeded 已成功，failed 已失败，cancelled 已取消，not_executed 未执行，unconfirmed 执行结果未确认。", "type": "string", "enum": []string{"running", "succeeded", "failed", "cancelled", "not_executed", "unconfirmed"}},
		"conversation_id": tools.Text("查指定聊天中发起的调用。省略时跨聊天和个人活动查找。"),
		"member_id":       tools.Text("查这位成员发起的调用。"),
		"work_id":         tools.Text("查这次工作中的工具调用。"),
		"start_time":      tools.Text("查这个时刻及之后发起的调用。填带时区的 RFC 3339 时间。"),
		"end_time":        tools.Text("查这个时刻及之前发起的调用。填带时区的 RFC 3339 时间。"),
		"id":              tools.Text("打开一次工具调用，填写该次调用的 tool_run_id。"),
		"path":            tools.Text("用 JSON Pointer 选择查找或读取的内容。/arguments 选提交的参数，/result 选返回的结果。可继续指定字段或数组元素，如 /arguments/content 或 /result/pages/0。省略时选择整条调用记录。"),
	}))
}
