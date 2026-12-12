package mcptools

import (
	"context"
	"maps"
	"os/exec"
	"slices"
	"time"

	"drop_by/internal/dropby/model"
	"drop_by/internal/dropby/tools"
	"drop_by/internal/shortid"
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
	return tools.Deferred(tools.Define("install_mcp", "接入远程 HTTP 服务或安装容器内 stdio 服务。先查询真实工具声明，成功后加入 search_capabilities，使用 call_mcp_tool 调用。", map[string]any{
		"name":            tools.Text("本机服务名，不含冒号"),
		"origin":          tools.Text("来源标识，如 MCP 目录 ID 或软件包名"),
		"version":         tools.Text("实际选择的版本备注。具体版本写在 setup 或 args 中"),
		"url":             tools.Text("远程 Streamable HTTP 端点，与 command 二选一"),
		"command":         tools.Text("容器中可执行程序。工作文件在 /work"),
		"args":            map[string]any{"type": "array", "items": map[string]string{"type": "string"}},
		"env":             map[string]any{"type": "object", "additionalProperties": map[string]string{"type": "string"}},
		"setup":           tools.Text("可选的依赖安装脚本，在全新基础环境 /opt/dropby 内执行，安装层长期保存"),
		"timeout_seconds": map[string]any{"type": "integer", "minimum": 0, "description": "启动与服务调用超时，0 跟随工作取消"},
		"update":          map[string]any{"type": "boolean", "description": "更新已有登记"},
	}, "name"), "mcp_installation", "安装 MCP 服务或接入远程 MCP。")
}

func (a InstallArgs) Config(image, dir, owner string) (Config, func()) {
	cfg := Config{RemoteURL: a.URL}
	if a.Timeout != nil {
		timeout := time.Duration(*a.Timeout) * time.Second
		cfg.Timeout = &timeout
	}
	if a.URL != "" {
		return cfg, func() {}
	}
	name := shortid.Random("dropby-mcp")
	args := []string{"run", "--rm", "--init", "-i", "--label", "dropby.temporary=" + owner, "--name", name, "-w", "/work"}
	if dir != "" {
		args = append(args, "-v", dir+":/work")
	}
	for _, k := range slices.Sorted(maps.Keys(a.Env)) {
		args = append(args, "-e", k+"="+a.Env[k])
	}
	cfg.Command = "docker"
	cfg.Args = append(append(args, "--entrypoint", a.Command, image), a.Args...)
	return cfg, func() { _ = exec.CommandContext(context.Background(), "docker", "rm", "-f", name).Run() }
}
