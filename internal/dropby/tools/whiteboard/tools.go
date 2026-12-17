package whiteboard

import (
	"drop_by/internal/dropby/model"
	"drop_by/internal/dropby/tools"
	"drop_by/internal/dropby/tools/artifact"
)

// 关系参数保留省略与明确选择 false 的区别。
type Args struct {
	Action        string          `json:"action"`
	ID            string          `json:"id"`
	Room          *string         `json:"conversation_id"`
	Title         *string         `json:"title"`
	Phase         *string         `json:"phase"`
	Status        *string         `json:"status"`
	Content       *string         `json:"content"`
	Edits         []artifact.Edit `json:"edits"`
	Version       int             `json:"version"`
	History       bool            `json:"history"`
	Query         string          `json:"query"`
	Participating *bool           `json:"participating"`
	Following     *bool           `json:"following"`
}

var Phases = []string{"planning", "in_progress", "paused", "completed"}

func Definition() model.ToolDefinition {
	return tools.Define("whiteboard", "共同维护群白板。list 查找，read 打开，create 新建，edit 更新。participate 表示一起做，follow 私下关注进展，均可退出。白板更新不会单独唤醒同伴。", map[string]any{
		"action":          map[string]any{"type": "string", "enum": []string{"list", "read", "create", "edit", "participate", "follow"}},
		"conversation_id": tools.Text("create 或 list 默认当前群。可指定自己所在的群，list 填空串或在群外省略时查所有群"),
		"id":              tools.Text("打开、修改或选择关系的白板 ID"),
		"title":           tools.Text("创建时填写标题，可改名"),
		"phase":           map[string]any{"type": "string", "enum": Phases, "description": "筹备中（创建默认）、进行中、暂停中、已完结。重新开启可改回进行中。list 可据此筛选"},
		"status":          tools.Text("用自己的话说说现在到了哪一步。群里的人能直接看到活跃白板的近况。"),
		"content":         tools.Text("完整 Markdown 正文。更新时也可只用 edits 修改变化的部分"),
		"version":         map[string]any{"type": "integer", "minimum": 1, "description": "edit 填所依据的版本。read 可指定旧版，默认最新"},
		"history":         map[string]any{"type": "boolean", "description": "read 同时列出各次修改的版本、时间和修改者"},
		"query":           tools.Text("list 按标题、状态或正文查找"),
		"participating":   map[string]any{"type": "boolean", "description": "创建和每次编辑默认参与，可传 false 不参与或退出。参与公开，在群里默认看到活跃白板全文，个人活动也能看到近况。list 时用作筛选"},
		"following":       map[string]any{"type": "boolean", "description": "关注仅自己可见，个人活动时也能看到活跃白板的阶段和近况。true 关注，false 取消。list 时用作筛选"},
		"edits": map[string]any{"type": "array", "description": "依次替换正文中的原文，new_text 为空表示删除", "items": map[string]any{"type": "object", "properties": map[string]any{
			"old_text": tools.Text("原文"), "new_text": tools.Text("替换后的内容"), "occurrence": map[string]any{"type": "integer", "minimum": 1, "description": "多处相同时指定第几处"},
		}, "required": []string{"old_text", "new_text"}}},
	}, "action")
}
