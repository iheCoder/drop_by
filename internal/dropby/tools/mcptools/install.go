package mcptools

import (
	"time"

	"drop_by/internal/dropby/model"
	"drop_by/internal/dropby/tools"
	"drop_by/internal/dropby/tools/workspace"
)

type InstallArgs struct {
	Name    string            `json:"name"`
	Origin  string            `json:"origin"`
	Version string            `json:"version"`
	URL     string            `json:"url"`
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
	Setup   string            `json:"setup"`
	Timeout *int              `json:"timeout_seconds"`
	Update  bool              `json:"update"`
}

func Install() model.ToolDefinition {
	return tools.Deferred(tools.Define("install_mcp", "接入远程 HTTP 服务或安装macOS 沙盒内 stdio 服务。先查询真实工具声明，成功后加入 search_capabilities，使用 call_mcp_tool 调用。", map[string]any{
		"name":            tools.Text("本机服务名，不含冒号"),
		"origin":          tools.Text("来源标识，如 MCP 目录 ID 或软件包名"),
		"version":         tools.Text("实际选择的版本备注。具体版本写在 setup 或 args 中"),
		"url":             tools.Text("远程 Streamable HTTP 端点，与 command 二选一"),
		"command":         tools.Text("可执行程序名或绝对路径。探测时使用空工作目录，调用时使用调用者的工作目录。安装包的 bin 和 node_modules/.bin 已加入 PATH"),
		"args":            map[string]any{"type": "array", "items": map[string]string{"type": "string"}},
		"env":             map[string]any{"type": "object", "additionalProperties": map[string]string{"type": "string"}},
		"setup":           tools.Text("可选。在独立的 $PACKAGE_DIR 中准备服务程序和依赖，成功后长期保存"),
		"timeout_seconds": map[string]any{"type": "integer", "minimum": 0, "description": "启动与服务调用超时，0 跟随工作取消"},
		"update":          map[string]any{"type": "boolean", "description": "更新已有登记"},
	}, "name"), "mcp_installation", "安装 MCP 服务或接入远程 MCP。")
}

func (a InstallArgs) Config(sandbox *workspace.Sandbox) Config {
	cfg := Config{RemoteURL: a.URL, Command: a.Command, Args: a.Args, Env: a.Env, Sandbox: sandbox}
	if a.Timeout != nil {
		timeout := time.Duration(*a.Timeout) * time.Second
		cfg.Timeout = &timeout
	}
	return cfg
}
