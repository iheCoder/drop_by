package workspace

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// 每个版本在自己的最终路径安装，避免移动后破坏 venv、CLI 等写入的绝对路径。
// 构建进程只写这一个包，不能改动当前工作和已经可用的其他版本。
func InstallDir(dir string) (Sandbox, error) {
	s := Sandbox{Work: dir, Package: dir, Home: filepath.Join(dir, ".home"), Temp: filepath.Join(dir, ".tmp")}
	if err := os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
		return s, err
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return s, err
	}
	for _, child := range []string{s.Home, s.Temp} {
		if err := os.Mkdir(child, 0700); err != nil {
			os.RemoveAll(dir)
			return s, err
		}
	}
	return s, nil
}

func (s Sandbox) Build(ctx context.Context, setup, verify string, timeout time.Duration) (map[string]any, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	result := map[string]any{}
	for _, stage := range []struct{ name, script string }{{"setup", setup}, {"verify", verify}} {
		if stage.script == "" {
			continue
		}
		out, err := s.Run(ctx, Args{Command: stage.script}, 0)
		result[stage.name] = out
		if err != nil {
			return result, fmt.Errorf("安装环境 %s 失败 %w", stage.name, err)
		}
	}
	return result, nil
}
