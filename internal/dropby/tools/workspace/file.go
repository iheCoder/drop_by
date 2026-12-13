package workspace

import (
	"drop_by/internal/dropby/model"
	"drop_by/internal/dropby/tools"
)

type FileArgs struct {
	Name   string `json:"name"`
	Action string `json:"action"`
	URL    string `json:"url"`
	Path   string `json:"path"`
}

// 聊天只传原件地址，工作区只用容器可见的路径。导出不代替成员发言。
func File() model.ToolDefinition {
	return tools.Define("workspace_file", "在 Drop By 与本机工作区间传递文件。import 把聊天附件或已有导出文件复制到工作区。export 保存文件快照并返回下载地址，可在 send_message 中用 [文件名](地址) 分享。", map[string]any{
		"name":   tools.Text("skill 时填写已启用的技能名，将完整包复制到 path 指定的新目录"),
		"action": map[string]any{"type": "string", "enum": []string{"import", "export", "skill"}},
		"url":    tools.Text("导入时填写聊天 images 或 media 里的 url，或先前导出的 url"),
		"path":   tools.Text("工作区文件路径，默认相对当前工作目录。也可使用 $PERSONAL_DIR/、$SHARED_DIR/ 或 $HOME/ 前缀。导入写到这里，替换同名文件。导出读取这里的文件。"),
	}, "action", "path")
}
