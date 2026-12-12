package dropby

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"

	"drop_by/internal/dropby/tools/workspace"
)

// 同一份数据库可能同时存在多位成员的多个工作。文件按工作、成员分开，
// 让一次工具往返或引擎重启不丢失文件，也不把其他聊天目录挂进容器。
func (s *Store) workRoot(id string) string {
	return filepath.Join(filepath.Dir(s.path), "workspaces", callDigest(id, "", ""))
}
func (u *toolUse) workspaceDir() (string, error) {
	dir, err := filepath.Abs(filepath.Join(u.box.Store.workRoot(u.work.ID), callDigest("", u.member.ID, "")))
	if err != nil {
		return "", err
	}
	return dir, os.MkdirAll(dir, 0700)
}
func (u *toolUse) container() (workspace.Container, error) {
	dir, err := u.workspaceDir()
	return workspace.Container{Name: "dropby-" + callDigest(dir, "", ""), Dir: dir, Image: u.box.Config.Capabilities.Workspace.Base()}, err
}

func (u *toolUse) runCommand(a workspace.Args) (any, error) {
	c, err := u.container()
	if err != nil {
		return nil, err
	}
	release, err := u.box.Store.lockRequest(u.ctx, c.Name)
	if err != nil {
		return nil, err
	}
	defer release()
	if a.Environment != "" {
		spec, err := u.box.Store.managed(u.ctx, "environment", a.Environment)
		if err != nil {
			return nil, err
		}
		c.Image = spec.Image
		c.Name += "-" + callDigest(spec.Image, "", "")
	}
	result, err := c.Run(u.ctx, a, u.box.Config.Capabilities.Workspace.Timeout)
	if err != nil && result != nil {
		u.evidence, _ = json.Marshal(result)
	}
	return result, err
}

// 只有已终结的工作才释放临时环境。导出的附件另有原件，
// 暂停、等待预算、正在续接的工作保留安装层和 /work。
func (s *Store) finishWorkspace(work string) {
	root, err := filepath.Abs(s.workRoot(work))
	if err != nil {
		return
	}
	dirs, err := os.ReadDir(root)
	if err != nil {
		return
	}
	// failed 仍可通过恢复按钮按原工作 ID 续接。
	var status string
	if err := s.db.QueryRow("SELECT status FROM work WHERE id=?", work).Scan(&status); err != nil || (status != "done" && status != "superseded" && status != "stopped") {
		return
	}
	for _, d := range dirs {
		dir := filepath.Join(root, d.Name())
		c := workspace.Container{Name: "dropby-" + callDigest(dir, "", "")}
		if err := c.RemoveVersions(context.Background()); err != nil {
			slog.Warn("释放工作容器", "work", work, "error", err)
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			slog.Warn("清理工作目录", "work", work, "error", err)
		}
	}
	_ = os.Remove(root)
}
