// Package workspace 负责本机沙盒与成员文件工具。
package workspace

import (
	"encoding/base64"
	"time"
	"unicode/utf8"

	"drop_by/internal/dropby/model"
	"drop_by/internal/dropby/tools"
)

type Config struct {
	Enabled bool          `yaml:"enabled"`
	Timeout time.Duration `yaml:"timeout"`
}

type Args struct {
	Environment string            `json:"environment"`
	Command     string            `json:"command"`
	Cwd         string            `json:"cwd"`
	Stdin       string            `json:"stdin"`
	Env         map[string]string `json:"env"`
	Timeout     *int              `json:"timeout_seconds"`
}

func Definition() model.ToolDefinition {
	return tools.Deferred(tools.Define("workspace", "import 用 url 和 path 导入附件或已导出文件，export 将 path 保存为可分享的下载快照。run（默认）用 command 直接在 macOS 沙盒执行 sh 命令，可联网、编程、安装依赖和验证。默认 $WORK_DIR 随工作结束清理，$HOME、$PERSONAL_DIR 长期保留，$SHARED_DIR 供成员共享。可直接读 $SKILLS_DIR 下的技能。", map[string]any{
		"action":          map[string]any{"type": "string", "enum": []string{"run", "import", "export"}},
		"url":             tools.Text("导入时填写聊天 images 或 media 里的 url，或先前导出的 url"),
		"path":            tools.Text("工作区文件路径，默认相对当前工作目录。也可使用 $PERSONAL_DIR/、$SHARED_DIR/ 或 $HOME/ 前缀。导入写到这里，替换同名文件。导出读取这里的文件。"),
		"environment":     tools.Text("可选，指定 install_capability 已建立的运行环境名，省略使用默认环境。安装目录可用 $PACKAGE_DIR。"),
		"command":         tools.Text("完整 Shell 脚本"),
		"cwd":             tools.Text("默认当前工作目录，支持相对路径、绝对路径或上述目录变量开头的路径"),
		"stdin":           tools.Text("命令标准输入"),
		"env":             map[string]any{"type": "object", "additionalProperties": map[string]string{"type": "string"}, "description": "这次命令的环境变量"},
		"timeout_seconds": map[string]any{"type": "integer", "minimum": 0, "description": "本次超时秒数，0 只跟随工作取消"},
	}), "local_workspace", "运行命令、编写程序、导入附件和导出文件")
}

// 非文本输出必须可还原。避免 JSON 编码器用替代字符覆盖原始字节。
func output(b []byte) any {
	if utf8.Valid(b) {
		return string(b)
	}
	return map[string]string{"base64": base64.StdEncoding.EncodeToString(b)}
}
