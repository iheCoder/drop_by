package dropby

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"drop_by/internal/dropby/tools/mcptools"
	"drop_by/internal/dropby/tools/workspace"
	"drop_by/internal/shortid"
)

// 本机 YAML 中受信任的服务保持原状。成员安装的命令只在独立环境内运行，
// 目录保留安装时实际返回的声明，查询目录不再重复下载安装或唤起进程。
type managedSpec struct {
	MCP         mcptools.InstallArgs `json:"mcp"`
	Directory   string               `json:"directory,omitempty"`
	Tools       []json.RawMessage    `json:"tools,omitempty"`
	Description string               `json:"description,omitempty"`
}

func (s *Store) managed(ctx context.Context, kind, name string) (managedSpec, error) {
	var spec managedSpec
	var raw []byte
	err := s.db.QueryRowContext(ctx, `SELECT i.spec FROM managed_capabilities m JOIN capability_installs i ON m.install_id=i.id WHERE m.kind=? AND m.name=? AND m.enabled=1`, kind, name).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return spec, fmt.Errorf("%s %q 未登记或已停用", kind, name)
	}
	if err == nil {
		err = json.Unmarshal(raw, &spec)
	}
	return spec, err
}

func (a *API) changeManaged(w http.ResponseWriter, r *http.Request) {
	kind := "mcp"
	if strings.HasPrefix(r.URL.Path, "/api/managed-environments/") {
		kind = "environment"
	}

	name := r.PathValue("name")
	var res sql.Result
	var err error
	if r.Method == http.MethodDelete {
		res, err = a.engine.Store.db.ExecContext(r.Context(), "DELETE FROM managed_capabilities WHERE kind=? AND name=?", kind, name)
	} else {
		var body struct {
			Enabled *bool `json:"enabled"`
		}
		if !readBody(w, r, &body) {
			return
		}
		if body.Enabled == nil {
			respond(w, 400, map[string]string{"error": "缺少 enabled"})
			return
		}
		res, err = a.engine.Store.db.ExecContext(r.Context(), "UPDATE managed_capabilities SET enabled=? WHERE kind=? AND name=?", *body.Enabled, kind, name)
	}
	if err != nil {
		a.fail(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		respond(w, 404, map[string]string{"error": "登记不存在"})
		return
	}
	respond(w, 200, map[string]bool{"ok": true})
}

// 验证成功后才切换版本。旧版本继续可恢复，且更新不能改变用户的开关。
func (u *toolUse) activate(i installation, update, restore bool, details any) (any, error) {
	// 历史目录可能已被清理。不可用时不能切换当前版本或重跑安装脚本。
	if restore && i.Source != "http" {
		var spec managedSpec
		if err := json.Unmarshal([]byte(i.spec), &spec); err != nil {
			return nil, err
		}
		if _, err := u.box.Store.packageDir(spec); err != nil {
			return nil, err
		}
	}
	if i.Kind == "mcp" {
		if _, exists := u.box.Config.Capabilities.MCP[i.Name]; exists {
			return nil, errors.New("配置中已有同名服务")
		}
	}
	var result any
	err := u.box.Store.Guard(u.room.ID, u.room.Revision, func(tx *sql.Tx) error {
		if !restore {
			if err := i.save(u.ctx, tx); err != nil {
				return err
			}
		}
		sqlText := `INSERT INTO managed_capabilities(kind,name,install_id,enabled) VALUES(?,?,?,1) ON CONFLICT(kind,name) `
		if update || restore {
			sqlText += "DO UPDATE SET install_id=excluded.install_id"
		} else {
			sqlText += "DO NOTHING"
		}
		res, err := tx.ExecContext(u.ctx, sqlText, i.Kind, i.Name, i.ID)
		if err != nil {
			return err
		}
		if count, _ := res.RowsAffected(); count == 0 {
			return fmt.Errorf("%s 已登记，可用 update 更新", i.Name)
		}
		i.Active = true
		if err := tx.QueryRowContext(u.ctx, "SELECT enabled FROM managed_capabilities WHERE kind=? AND name=?", i.Kind, i.Name).Scan(&i.Enabled); err != nil {
			return err
		}
		result = struct {
			installation
			Details any `json:"details,omitempty"`
		}{i, details}
		if u.run.ID != "" {
			_, err = tx.ExecContext(u.ctx, "UPDATE tool_runs SET result=?,status='succeeded' WHERE id=?", asJSON(result), u.run.ID)
		}
		return err
	})
	u.receiptSaved = err == nil && u.run.ID != ""
	return result, err
}

// 只记录数据根目录下的相对位置。安装位置缺失时不把旧命令放到系统 PATH 上重试。
func (s *Store) packageDir(spec managedSpec) (string, error) {
	if spec.Directory == "" {
		return "", errors.New("缺少本机安装目录，请重新安装此版本")
	}
	base, err := s.dataRoot()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(base, spec.Directory)
	info, err := os.Stat(dir)
	if err != nil {
		return "", fmt.Errorf("本机安装目录不可用 %w", err)
	}
	if !info.IsDir() {
		return "", errors.New("安装目录已被替换")
	}
	return dir, nil
}

// MCP 和可复用 CLI 使用相同的安装方式，各自保存版本。只有探测、验证、
// 入库和回执全部成功后，安装目录才成为可在下一次工作中使用的版本。
func (u *toolUse) preparePackage(i installation, spec *managedSpec, setup, verify string) (map[string]any, func(), error) {
	base, err := u.box.Store.dataRoot()
	if err != nil {
		return nil, nil, err
	}
	kind := "tools"
	if i.Kind == "mcp" {
		kind = "mcp"
	}
	spec.Directory = filepath.Join(kind, i.ID)
	s, err := workspace.InstallDir(filepath.Join(base, spec.Directory))
	if err != nil {
		return nil, nil, err
	}
	cleanup := func() {
		if !u.receiptSaved {
			os.RemoveAll(s.Work)
		}
	}
	result, err := s.Build(u.ctx, setup, verify, u.box.Config.Capabilities.Workspace.Timeout)
	if err != nil {
		cleanup()
		u.evidence = json.RawMessage(asJSON(result))
		return nil, nil, err
	}
	return result, cleanup, nil
}

// 先查询服务实际提供的声明，成功后才切换到新版本。
func (u *toolUse) installMCP(a mcptools.InstallArgs) (any, error) {
	if a.Name == "" || strings.Contains(a.Name, ":") || (a.URL == "") == (a.Command == "") {
		return nil, errors.New("需要不含冒号的名称，并选择 command 或 url 其中之一")
	}
	if a.Timeout != nil && (*a.Timeout < 0 || int64(*a.Timeout) > int64((1<<63-1)/time.Second)) {
		return nil, fmt.Errorf("timeout_seconds 超出有效范围")
	}
	if a.URL != "" && (a.Setup != "" || len(a.Args) > 0 || len(a.Env) > 0) {
		return nil, errors.New("远程 MCP 使用 url，本地安装和启动参数仅用于 command")
	}
	i := installation{ID: shortid.Random("pkg"), Name: a.Name, Kind: "mcp", Source: "local", Origin: a.Origin, MemberID: u.member.ID, Version: a.Version}
	if i.Version == "" {
		i.Version = i.ID
	}
	var sandbox *workspace.Sandbox
	spec := managedSpec{MCP: a}
	details := map[string]any{}
	if a.URL != "" {
		i.Source = "http"
		if i.Origin == "" {
			i.Origin = a.URL
		}
	} else {
		if i.Origin == "" {
			i.Origin = a.Command
		}
		built, cleanup, err := u.preparePackage(i, &spec, a.Setup, "")
		if err != nil {
			return nil, err
		}
		defer cleanup()
		details["build"] = built
		s, err := u.sandbox()
		if err != nil {
			return nil, err
		}
		s.Package, err = u.box.Store.packageDir(spec)
		if err != nil {
			return nil, err
		}
		// 服务将由不同成员在各自工作目录启动。探测时保留安装包和共享资源，
		// 用空目录代替安装者的工作与个人文件，避免临时脚本碰巧能运行。
		probeDir, err := os.MkdirTemp(filepath.Dir(s.Work), ".probe-")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(probeDir)
		s.Work, s.Temp = filepath.Join(probeDir, "work"), filepath.Join(probeDir, "tmp")
		s.Home, s.Personal = filepath.Join(probeDir, "home"), filepath.Join(probeDir, "personal")
		for _, dir := range []string{s.Work, s.Temp, s.Home, s.Personal} {
			if err := os.Mkdir(dir, 0700); err != nil {
				return nil, err
			}
		}
		sandbox = &s
	}
	probe := a.Config(sandbox)
	declarations, err := mcptools.List(u.ctx, probe)
	if err != nil {
		u.evidence = json.RawMessage(asJSON(details))
		return nil, fmt.Errorf("MCP 未能列出工具 %w", err)
	}
	spec.Tools = declarations
	details["tools"] = declarations
	i.CreatedAt = now()
	i.spec = asJSON(spec)
	return u.activate(i, a.Update, false, details)
}
