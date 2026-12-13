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

func Command() model.ToolDefinition {
	return tools.Define("run_command", "直接在 macOS 沙盒执行 sh 命令，可联网、编程、安装依赖和验证。默认 $WORK_DIR 随工作结束清理，$HOME、$PERSONAL_DIR 长期保留，$SHARED_DIR 供成员共享。可直接读 $SKILLS_DIR 下的技能。", map[string]any{
		"environment":     tools.Text("可选，指定 build_environment 已建立的运行环境名，省略使用默认环境。安装目录可用 $PACKAGE_DIR。"),
		"command":         tools.Text("完整 Shell 脚本"),
		"cwd":             tools.Text("默认当前工作目录，支持相对路径、绝对路径或上述目录变量开头的路径"),
		"stdin":           tools.Text("命令标准输入"),
		"env":             map[string]any{"type": "object", "additionalProperties": map[string]string{"type": "string"}, "description": "这次命令的环境变量"},
		"timeout_seconds": map[string]any{"type": "integer", "minimum": 0, "description": "本次超时秒数，0 只跟随工作取消"},
	}, "command")
}

// 非文本输出必须可还原。避免 JSON 编码器用替代字符覆盖原始字节。
func output(b []byte) any {
	if utf8.Valid(b) {
		return string(b)
	}
	return map[string]string{"base64": base64.StdEncoding.EncodeToString(b)}
}
