package workspace

import (
	"context"
	"strings"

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
	return tools.Deferred(tools.Define("build_environment", "把可复用的 CLI、程序库或系统依赖装在新环境中供以后使用。安装时不挂载工作文件，在 /opt/dropby 执行。构建成功后用 run_command 的 environment 选择。", map[string]any{
		"name":        tools.Text("环境名称"),
		"description": tools.Text("提供的能力和用法，供以后检索"),
		"setup":       tools.Text("从基础镜像开始的安装脚本"),
		"verify":      tools.Text("可选的独立验证命令。失败时保留旧版本"),
		"update":      map[string]any{"type": "boolean", "description": "更新已有环境"},
	}, "name", "description", "setup"), "software_environments", "为后续工作安装、验证和复用 CLI 或运行环境。")
}

// 一个工作目录可以先后选择不同镜像。只释放该目录对应的临时容器，
// 镜像与已交付文件另行保存，其他成员的工作不受影响。
func (c Container) RemoveVersions(ctx context.Context) error {
	ids, err := docker(ctx, "container", "ls", "-aq", "--filter", "name=^/"+c.Name+"(-[a-f0-9]+)?$")
	if err != nil || ids == "" {
		return err
	}
	_, err = docker(ctx, append([]string{"rm", "-f"}, strings.Fields(ids)...)...)
	return err
}

// Docker 守护进程的寿命可能超过应用。只停止本数据库的工作进程，
// 保留持久安装层；构建及 MCP 使用的临时进程则连同容器一起回收。
func Recover(ctx context.Context, owner string) error {
	ids, err := docker(ctx, "container", "ls", "-q", "--filter", "label=dropby.workspace="+owner)
	if err != nil {
		return err
	}
	if ids != "" {
		if _, err = docker(ctx, append([]string{"kill"}, strings.Fields(ids)...)...); err != nil {
			return err
		}
	}
	ids, err = docker(ctx, "container", "ls", "-aq", "--filter", "label=dropby.temporary="+owner)
	if err != nil || ids == "" {
		return err
	}
	_, err = docker(ctx, append([]string{"rm", "-fv"}, strings.Fields(ids)...)...)
	return err
}
