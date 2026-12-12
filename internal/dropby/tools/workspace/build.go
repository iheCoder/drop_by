package workspace

import (
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
)

// Build 只从配置的基础镜像开始。生成独立容器名，不挂工作目录，避免将任务
// 附件、聊天文件或已有工作容器的安装层带入可供其他工作复用的镜像。
func (c Config) Build(ctx context.Context, tag string, setup, verify string) (map[string]any, error) {
	if c.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.Timeout)
		defer cancel()
	}
	tmp := Container{Name: "dropby-build-" + rand.Text(), Image: c.Base()}
	result := map[string]any{"base": tmp.Image, "tag": tag, "cwd": "/opt/dropby"}

	// 先显式创建不带挂载的容器。即使在 create 期间取消，也尝试回收这个名字
	// 对应的临时资源，清理操作不沿用已取消的上下文。
	_, err := docker(ctx, "create", "--name", tmp.Name, "--label", "dropby.temporary="+c.Owner, "--init", "-w", "/opt/dropby", "--entrypoint", "sleep", tmp.Image, "infinity")
	if err == nil || ctx.Err() != nil {
		defer func() {
			if _, removeErr := docker(context.WithoutCancel(ctx), "rm", "-fv", tmp.Name); removeErr != nil {
				slog.Warn("清理临时构建容器", "name", tmp.Name, "error", removeErr)
			}
		}()
	}
	if err != nil {
		return result, err
	}

	// Run 复用刚刚创建的容器，保留各阶段的标准流与退出码。安装进程退出后
	// 再从相同文件层启动验证，确认验证不依赖上个脚本留下的后台进程。
	result["setup"], err = tmp.Run(ctx, Args{Command: setup}, 0)
	if err != nil {
		return result, fmt.Errorf("安装环境失败：%w", err)
	}
	if verify != "" {
		result["verify"], err = tmp.Run(ctx, Args{Command: verify}, 0)
		if err != nil {
			return result, fmt.Errorf("验证环境失败：%w", err)
		}
	}
	id, err := docker(ctx, "commit", tmp.Name, tag)
	if err != nil {
		return result, err
	}
	result["image_id"] = id
	return result, nil
}

// 恢复登记前确认历史安装层还在。只读本机，不能重新下载同名镜像冒充原版本。
func CheckImage(ctx context.Context, tag string) error {
	_, err := docker(ctx, "image", "inspect", "--format", "{{.Id}}", tag)
	return err
}

// 仅清理由本次安装生成但未能登记的镜像，历史版本由安装记录持有。
func DiscardImage(tag string) {
	if _, err := docker(context.Background(), "image", "rm", tag); err != nil {
		slog.Warn("清理未登记的镜像", "tag", tag, "error", err)
	}
}
