package artifact

import (
	"fmt"
	"strconv"
	"strings"

	"drop_by/internal/dropby/model"
	"drop_by/internal/dropby/tools"
)

type SaveArgs struct {
	ID, Title, Content, Format string
	BaseVersion                int    `json:"base_version"`
	Edits                      []Edit `json:"edits"`
}

func Save(discover bool) model.ToolDefinition {
	def := tools.Define("save_artifact", "保存可查看的 Markdown 或 HTML 成果，如小卡片、文章、网页草稿。Markdown 的图文和音视频写法与 send_message 相同。HTML 使用完整网页，可用聊天附件的 url、外部资源和嵌入播放器。需要跨次保存进度或与其他人共同操作时，用 artifact_app 的 guide 查看制作接口。修改时给原 id 和所读的 base_version（省略按初版），可用 recall 读原件。可整篇重写或按 edits 顺序局部修改，省略标题和格式沿用原稿。", map[string]any{
		"id":           tools.Text("修改已有成果的 ID，新建时省略"),
		"title":        tools.Text("具体标题"),
		"format":       map[string]any{"type": "string", "enum": []string{"markdown", "html"}, "description": "新建默认 markdown；修改省略时沿用原格式"},
		"content":      tools.Text("新建或整篇重写时的完整内容；HTML 使用完整源代码"),
		"base_version": map[string]any{"type": "integer", "description": "本次修改依据的原稿版本"},
		"edits": map[string]any{"type": "array", "description": "局部修改，与 content 二选一。将原始 Markdown 或 HTML 中的原文换成新文，空新文表示删除。",
			"items": map[string]any{"type": "object",
				"properties": map[string]any{
					"old_text":   tools.Text("精确原文，可包含上下文"),
					"new_text":   tools.Text("替换后的文本"),
					"occurrence": map[string]any{"type": "integer", "description": "原文多次出现时指定第几次，从 1 开始"},
				},
				"required": []string{"old_text", "new_text"}, "additionalProperties": false,
			},
		},
	})
	if !discover {
		return def
	}
	return tools.Deferred(def, "saved_works", "保存或修改可打开的 Markdown 或 HTML 作品")
}

type Edit struct {
	Old        string  `json:"old_text"`
	New        *string `json:"new_text"`
	Occurrence int     `json:"occurrence"`
}

// 所有替换先在内存里完成。任何一处定位失败都不写半份作品。
func ApplyEdits(content string, edits []Edit) (string, error) {
	for i, e := range edits {
		if e.Old == "" || e.New == nil {
			return "", fmt.Errorf("第 %d 处需要 old_text 和 new_text", i+1)
		}
		n := strings.Count(content, e.Old)
		if e.Occurrence == 0 && n == 1 {
			e.Occurrence = 1
		}
		if e.Occurrence < 1 || e.Occurrence > n {
			return "", fmt.Errorf("第 %d 处原文匹配 %d 次，请核对原件或指定 occurrence", i+1, n)
		}
		start := 0
		for j := 1; j < e.Occurrence; j++ {
			start += strings.Index(content[start:], e.Old) + len(e.Old)
		}
		start += strings.Index(content[start:], e.Old)
		content = content[:start] + *e.New + content[start+len(e.Old):]
	}
	return content, nil
}

// Receipt 只回传可核对的版本与入口。完整正文保存在作品和原始参数中，可由成员主动回读。
func Receipt(origin, id, title, format string, version int) map[string]any {
	base := origin + "/api/artifacts/" + id
	result := map[string]any{"artifact_id": id, "title": title, "version": version, "format": format, "url": base, "download_url": base + "/download?version=" + strconv.Itoa(version)}
	if format == "html" {
		result["preview_url"] = base + "/preview?version=" + strconv.Itoa(version)
	}
	return result
}
