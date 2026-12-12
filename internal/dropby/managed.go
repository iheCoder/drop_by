package dropby

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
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
	Image       string               `json:"image,omitempty"`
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
	// 用户在 Docker 中清理过本地镜像后，不能只切换登记就宣称恢复成功。
	// 远程服务和直接使用基础镜像的命令没有独立的历史安装层。
	if restore && i.Source == "docker" {
		var spec managedSpec
		if err := json.Unmarshal([]byte(i.spec), &spec); err != nil {
			return nil, err
		}
		if spec.Image == "dropby-env:"+i.ID {
			if err := workspace.CheckImage(u.ctx, spec.Image); err != nil {
				return nil, fmt.Errorf("历史镜像 %s 不可用，已保留当前登记。%w", spec.Image, err)
			}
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

// 运行依赖在没有任务文件的独立构建容器中安装。验证或登记失败不会换掉已用版本。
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
	i := installation{ID: shortid.Random("pkg"), Name: a.Name, Kind: "mcp", Source: "docker", Origin: a.Origin, MemberID: u.member.ID, Version: a.Version}
	if i.Version == "" {
		i.Version = i.ID
	}
	cfg := u.box.Config.Capabilities.Workspace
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
		spec.Image = cfg.Base()
		if a.Setup != "" {
			spec.Image = "dropby-env:" + i.ID
			built, err := cfg.Build(u.ctx, spec.Image, a.Setup, "")
			details["build"] = built
			if err != nil {
				u.evidence = json.RawMessage(asJSON(details))
				return nil, err
			}
			defer func() {
				if !u.receiptSaved {
					workspace.DiscardImage(spec.Image)
				}
			}()
		}
	}
	probe, cleanup := a.Config(spec.Image, "", cfg.Owner)
	defer cleanup()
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
