package artifact

import (
	"drop_by/internal/dropby/model"
	"drop_by/internal/dropby/tools"
)

type SaveArgs struct{ ID, Title, Content, Format string }

func Save(discover bool) model.ToolDefinition {
	def := tools.Define("save_artifact", "保存可查看的 Markdown 或 HTML 成果，如小卡片、文章、网页草稿。HTML 使用完整自包含文档和内联样式，不依赖 CDN 或外部资源。修改时提供原 id，新版本保留历史。", map[string]any{"id": tools.Text("修改已有成果的 ID，新建时省略"), "title": tools.Text("具体标题"), "format": map[string]any{"type": "string", "enum": []string{"markdown", "html"}, "description": "新建默认 markdown；修改省略时沿用原格式"}, "content": tools.Text("完整内容；HTML 使用完整源代码")}, "title", "content")
	if !discover {
		return def
	}
	return tools.Deferred(def, "saved_works", "保存或修改可打开的 Markdown 或 HTML 作品")
}
