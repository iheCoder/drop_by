package workspace

import (
	"drop_by/internal/dropby/model"
	"drop_by/internal/dropby/tools"
)

type BuildArgs struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Setup       string `json:"setup"`
	Verify      string `json:"verify"`
	Update      bool   `json:"update"`
}

func Environment() model.ToolDefinition {
	return tools.Deferred(tools.Define("build_environment", "在 macOS 沙盒的独立目录 $PACKAGE_DIR 安装共享 CLI 或程序库。其他工作可用 run_command 的 environment 选择，bin 和 node_modules/.bin 自动加入 PATH。", map[string]any{
		"name":        tools.Text("环境名称"),
		"description": tools.Text("提供的能力和用法，供以后检索"),
		"setup":       tools.Text("在新目录中执行的安装脚本，可联网"),
		"verify":      tools.Text("可选的独立验证命令。失败时保留旧版本"),
		"update":      map[string]any{"type": "boolean", "description": "更新已有环境"},
	}, "name", "description", "setup"), "software_environments", "为后续工作安装、验证和复用 CLI 或运行环境。")
}
