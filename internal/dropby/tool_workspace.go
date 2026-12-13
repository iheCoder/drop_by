package dropby

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"drop_by/internal/dropby/tools/workspace"
)

// 工作结束只清理 tmp 下本次工作的目录。HOME、项目和共享文件跨工作保留。
func (s *Store) workspacesDir() string { return filepath.Join(filepath.Dir(s.path), "tmp") }
func (s *Store) workRoot(id string) string {
	return filepath.Join(s.workspacesDir(), callDigest(id, "", ""))
}

// 先解析数据根目录（macOS 的 /var、/tmp 本身是链接），再按成员和工作
// 派生固定目录。不能把命令传进来的 cwd 或 env 用作沙盒的授权根。
func (s *Store) dataRoot() (string, error) {
	dir, err := filepath.Abs(filepath.Dir(s.path))
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(dir)
}

func (u *toolUse) workspacePaths() (workspace.Sandbox, error) {
	var paths workspace.Sandbox
	base, err := u.box.Store.dataRoot()
	if err != nil {
		return paths, err
	}
	id := u.member.ID
	if !filepath.IsLocal(id) || filepath.Base(id) != id || id == "." {
		return paths, errors.New("工作区缺少有效成员标识")
	}
	member := filepath.Join(base, "members", id)
	work := filepath.Join(base, "tmp", callDigest(u.work.ID, "", ""), id)
	paths = workspace.Sandbox{
		Work: work, Home: filepath.Join(member, "home"), Personal: filepath.Join(member, "workspace"),
		Shared: filepath.Join(base, "shared"), Temp: filepath.Join(work, ".tmp"),
		Skills: filepath.Join(base, "skills"), Tools: filepath.Join(base, "tools"),
	}
	for _, dir := range []string{paths.Work, paths.Home, paths.Personal, paths.Shared, paths.Temp} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return paths, err
		}
		// 文件传递也会打开这些根目录，不能让先前的链接重定向宿主端读写。
		real, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return paths, err
		}
		if real != dir {
			return paths, errors.New("工作目录已被符号链接替换")
		}
	}
	return paths, nil
}

// 沿用点名和加载技能的目录选择，只交给本次命令已启用的当前版本。
// macOS 按实际文件位置授权，因此统一解析本机目录和已安装版本的链接。
func (u *toolUse) sandbox() (workspace.Sandbox, error) {
	paths, err := u.workspacePaths()
	if err != nil {
		return paths, err
	}
	idx, err := u.box.Store.skillIndex()
	if err != nil {
		// 命令独立于技能库。索引读取失败时仍可运行程序，不提供技能文件。
		slog.Warn("命令无法加载技能目录", "work", u.work.ID, "error", err)
		return paths, nil
	}
	versions := filepath.Join(paths.Skills, ".versions")
	local := make(map[string]bool)
	for _, entry := range idx.entries {
		if !entry.available() {
			continue
		}
		real, err := filepath.EvalSymlinks(entry.Root)
		if err != nil {
			continue
		}
		if parent := filepath.Dir(real); parent == paths.Skills || parent == versions {
			local[real] = true
		} else {
			paths.ReadableSkills = append(paths.ReadableSkills, real)
		}
	}

	// 给几百个目录逐项生成沙盒规则会拖慢每一条命令。对数据目录内的
	// 包比较两种等价写法，选「只读这些包」和「除这些包外可读」中较短的一种。
	// 数据目录外的本机原件始终只按已启用的单个目录开放。
	var excluded []string
	complete := true
	for _, parent := range []string{paths.Skills, versions} {
		dirs, err := os.ReadDir(parent)
		if err != nil && !os.IsNotExist(err) {
			complete = false
			break
		}
		for _, d := range dirs {
			path := filepath.Join(parent, d.Name())
			if path != versions && d.Type()&os.ModeSymlink == 0 && !local[path] {
				excluded = append(excluded, path)
			}
		}
	}
	if complete && len(excluded)+1 < len(local) {
		paths.ReadableSkills = append(paths.ReadableSkills, paths.Skills)
		paths.ExcludedSkills = excluded
	} else {
		for dir := range local {
			paths.ReadableSkills = append(paths.ReadableSkills, dir)
		}
	}
	return paths, nil
}

func (u *toolUse) runCommand(a workspace.Args) (any, error) {
	s, err := u.sandbox()
	if err != nil {
		return nil, err
	}
	release, err := u.box.Store.lockRequest(u.ctx, s.Work)
	if err != nil {
		return nil, err
	}
	defer release()
	if a.Environment != "" {
		spec, err := u.box.Store.managed(u.ctx, "environment", a.Environment)
		if err != nil {
			return nil, err
		}
		s.Package, err = u.box.Store.packageDir(spec)
		if err != nil {
			return nil, err
		}
	}
	result, err := s.Run(u.ctx, a, u.box.Config.Capabilities.Workspace.Timeout)
	if err != nil && result != nil {
		u.evidence, _ = json.Marshal(result)
	}
	return result, err
}

// 只为文件交付解释固定的目录别名。不经 Shell 展开用户文件名，
// 后续读写由 os.Root 限定在当前成员可用的位置。
func (u *toolUse) workFile(name string) (*os.Root, string, error) {
	s, err := u.workspacePaths()
	if err != nil {
		return nil, "", err
	}
	dir := s.Work
	for prefix, root := range s.Dirs() {
		if path, ok := strings.CutPrefix(name, prefix+"/"); ok {
			dir, name = root, path
			break
		}
		if path, ok := strings.CutPrefix(name, root+"/"); ok {
			dir, name = root, path
			break
		}
	}
	if !filepath.IsLocal(name) || filepath.Clean(name) == "." {
		return nil, "", errors.New("请指定工作目录、个人目录或共享目录中的文件")
	}
	root, err := os.OpenRoot(dir)
	return root, name, err
}

func (s *Store) finishWorkspace(work string) {
	// failed 仍可通过恢复按钮续接，和暂停、等待预算一样保留本次工作文件。
	var status string
	if err := s.db.QueryRow("SELECT status FROM work WHERE id=?", work).Scan(&status); err != nil || (status != "done" && status != "superseded" && status != "stopped") {
		return
	}
	if err := os.RemoveAll(s.workRoot(work)); err != nil {
		slog.Warn("清理工作目录", "work", work, "error", err)
	}
}

// 工作在等待预算或暂停期间也可能被停止或替代，此时没有执行者调用 finishWork。
// 在独占数据库的启动阶段按实际残留目录补收。保留可恢复的失败和暂停工作。
func (s *Store) collectFinishedWorkspaces() error {
	dirs, err := os.ReadDir(s.workspacesDir())
	if os.IsNotExist(err) || (len(dirs) == 0 && err == nil) {
		return nil
	}
	if err != nil {
		return err
	}
	present := make(map[string]bool, len(dirs))
	for _, d := range dirs {
		if d.IsDir() {
			present[d.Name()] = true
		}
	}
	rows, err := s.db.Query("SELECT id FROM work WHERE status IN ('done','stopped','superseded')")
	if err != nil {
		return err
	}
	defer rows.Close()
	var finished []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		if present[filepath.Base(s.workRoot(id))] {
			finished = append(finished, id)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range finished {
		s.finishWorkspace(id)
	}
	return nil
}

// 此时已独占数据库。服务退出时没有拿到回执的写操作，恢复时不能盲目重发。
func (s *Store) recoverWorkspace() error {
	if err := s.collectFinishedWorkspaces(); err != nil {
		slog.Warn("启动时清理已结束工作失败", "error", err)
	}
	_, err := s.db.Exec(`UPDATE tool_runs SET status='unconfirmed',result='{"error":"上一次服务退出时操作未取得回执，结果未确认"}'
		WHERE status='running' AND (name IN ('run_command','install_mcp','build_environment','call_mcp_tool') OR (name='workspace' AND coalesce(json_extract(arguments,'$.action'),'run')='run') OR (name='install_capability' AND json_extract(arguments,'$.kind') IN ('environment','mcp')))`)
	return err
}
