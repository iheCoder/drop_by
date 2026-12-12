// Package workspace 运行成员工作所需的命令。Docker 由本机应用调用，
// 模型只决定容器里的程序和参数，不需要知道宿主目录。
package workspace

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"drop_by/internal/dropby/model"
	"drop_by/internal/dropby/tools"
)

type Config struct {
	Owner   string        `yaml:"-"` // 当前数据目录的标识，仅用于异常退出后定位本应用的容器
	Enabled bool          `yaml:"enabled"`
	Image   string        `yaml:"image"`
	Timeout time.Duration `yaml:"timeout"`
}

func (c Config) Base() string {
	if c.Image != "" {
		return c.Image
	}
	return "node:22-bookworm"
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
	return tools.Define("run_command", "在这项工作的独立 Linux 环境执行 sh 命令，可联网获取开源项目、安装依赖、编程与验证。文件和安装的程序跨调用保留，后台进程不保留。", map[string]any{
		"environment":     tools.Text("可选，指定 build_environment 已建立的运行环境名，省略使用默认环境。各环境共享本次工作 /work。"),
		"command":         tools.Text("完整 Shell 脚本"),
		"cwd":             tools.Text("容器内绝对路径，默认 /work"),
		"stdin":           tools.Text("命令标准输入"),
		"env":             map[string]any{"type": "object", "additionalProperties": map[string]string{"type": "string"}, "description": "这次命令的环境变量"},
		"timeout_seconds": map[string]any{"type": "integer", "minimum": 0, "description": "本次超时秒数，0 只跟随工作取消"},
	}, "command")
}

type Container struct{ Name, Dir, Image, Owner string }

func docker(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", fmt.Errorf("Docker %s: %w %s", args[0], err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

// 每项工作使用稳定的容器名。服务重新启动后沿用原来的文件层，
// 仅在首次使用时拉取基础镜像。调用方串行访问同一容器。
func (c Container) create(ctx context.Context) error {
	ids, err := docker(ctx, "container", "ls", "-aq", "--filter", "name=^/"+c.Name+"$")
	if err != nil || ids != "" {
		return err
	}
	// 镜像可能继承构建容器的临时标签。工作容器必须保留安装层。
	_, err = docker(ctx, "create", "--name", c.Name, "--label", "dropby.temporary=", "--label", "dropby.workspace="+c.Owner, "--init", "-v", c.Dir+":/work", "-w", "/work", "--entrypoint", "sleep", c.Image, "infinity")
	return err
}
func (c Container) Remove(ctx context.Context) error {
	_, err := docker(ctx, "rm", "-f", c.Name)
	return err
}

// 非文本输出必须可还原。避免 JSON 编码器用替代字符覆盖原始字节。
func output(b []byte) any {
	if utf8.Valid(b) {
		return string(b)
	}
	return map[string]string{"base64": base64.StdEncoding.EncodeToString(b)}
}
func (c Container) Run(ctx context.Context, a Args, timeout time.Duration) (map[string]any, error) {
	if a.Timeout != nil {
		if *a.Timeout < 0 || int64(*a.Timeout) > int64((1<<63-1)/time.Second) {
			return nil, errors.New("timeout_seconds 超出有效范围")
		}
		timeout = time.Duration(*a.Timeout) * time.Second
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	if err := c.create(ctx); err != nil {
		return nil, err
	}
	// docker exec 的客户端退出并不意味着程序停止。无论正常返回、超时或用户
	// 取消，关闭本次容器的全部进程，保留安装层供下一次命令使用。
	defer func() {
		if _, err := docker(context.Background(), "kill", c.Name); err != nil {
			slog.Warn("停止工作容器", "name", c.Name, "error", err)
		}
	}()
	if _, err := docker(ctx, "start", c.Name); err != nil {
		return nil, err
	}
	args := []string{"exec", "-i"}
	if a.Cwd != "" {
		args = append(args, "-w", a.Cwd)
	}
	for _, k := range slices.Sorted(maps.Keys(a.Env)) {
		args = append(args, "-e", k+"="+a.Env[k])
	}
	cmd := exec.CommandContext(ctx, "docker", append(args, c.Name, "sh", "-c", a.Command)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr, cmd.Stdin = &stdout, &stderr, strings.NewReader(a.Stdin)
	err := cmd.Run()
	if cmd.ProcessState == nil {
		return nil, err
	}
	result := map[string]any{"stdout": output(stdout.Bytes()), "stderr": output(stderr.Bytes()), "exit_code": cmd.ProcessState.ExitCode()}
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	if err != nil {
		return result, fmt.Errorf("命令执行失败 %w", err)
	}
	return result, nil
}
