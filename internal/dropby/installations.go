package dropby

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"drop_by/internal/dropby/tools/discovery"
	"drop_by/internal/shortid"
)

// 每次安装一条不可变记录。是否在用、是否启用从当前登记推导，
// 这样停用、移除以及回退版本均无需改写旧回执。
type installation struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Source    string `json:"source"`
	Origin    string `json:"origin"`
	Version   string `json:"version"`
	MemberID  string `json:"member_id"`
	CreatedAt string `json:"created_at"`
	Active    bool   `json:"active"`
	Enabled   bool   `json:"enabled"`
	spec      string
}

func (i installation) save(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO capability_installs(id,kind,name,source,origin,version,member_id,created_at,spec) VALUES(?,?,?,?,?,?,?,?,?)`, i.ID, i.Kind, i.Name, i.Source, i.Origin, i.Version, i.MemberID, i.CreatedAt, i.spec)
	return err
}

func (s *Store) installation(id string) (i installation, err error) {
	err = s.db.QueryRow("SELECT id,kind,name,source,origin,version,member_id,created_at,spec FROM capability_installs WHERE id=?", id).Scan(&i.ID, &i.Kind, &i.Name, &i.Source, &i.Origin, &i.Version, &i.MemberID, &i.CreatedAt, &i.spec)
	if errors.Is(err, sql.ErrNoRows) {
		err = errors.New("找不到已安装的版本")
	}
	return
}
func (a *API) installations(w http.ResponseWriter, r *http.Request) {
	rows, err := a.engine.Store.db.QueryContext(r.Context(), `SELECT i.id,i.kind,i.name,i.source,i.origin,i.version,i.member_id,i.created_at,
 (s.directory IS NOT NULL OR m.install_id IS NOT NULL),COALESCE(s.enabled,m.enabled,0) FROM capability_installs i
 LEFT JOIN managed_capabilities m ON m.install_id=i.id
 LEFT JOIN skill_settings s ON i.kind='skill' AND i.name=s.name AND i.spec=s.directory ORDER BY i.created_at DESC`)
	if err != nil {
		a.fail(w, err)
		return
	}
	defer rows.Close()
	list := []installation{}
	for rows.Next() {
		var i installation
		if err := rows.Scan(&i.ID, &i.Kind, &i.Name, &i.Source, &i.Origin, &i.Version, &i.MemberID, &i.CreatedAt, &i.Active, &i.Enabled); err != nil {
			a.fail(w, err)
			return
		}
		list = append(list, i)
	}
	if err := rows.Err(); err != nil {
		a.fail(w, err)
		return
	}
	respond(w, 200, map[string]any{"items": list, "workspace": a.engine.Tools.Config.Capabilities.Workspace.Enabled})
}

func (a *API) install(w http.ResponseWriter, r *http.Request) {
	var req discovery.InstallArgs
	if !readBody(w, r, &req) {
		return
	}
	u := toolUse{ctx: r.Context(), box: a.engine.Tools}
	result, err := u.obtainSkill(req)
	if err != nil {
		respond(w, 400, map[string]string{"error": err.Error()})
		return
	}
	respond(w, 200, result)
}

// 下载与解包期间不占数据库连接。仅在整包可读且工作仍有效时，
// 一起提交登记、版本记录和正式工具回执。未登记的目录不会进入自动扫描。
func (u *toolUse) obtainSkill(a discovery.InstallArgs) (any, error) {
	s := u.box.Store
	i := installation{ID: shortid.Random("pkg"), Kind: "skill", Source: a.Source, Origin: a.ID, MemberID: u.member.ID}
	var err error
	if a.Restore != "" {
		i, err = s.installation(a.Restore)
		if err != nil {
			return nil, err
		}
		if i.Kind != "skill" {
			if u.member.ID != "" {
				return nil, errors.New("请在个人中心恢复其他类型的安装记录")
			}
			return u.activate(i, false, true, nil)
		}
	} else {
		i.spec = filepath.Join(".versions", i.ID)
		dest := s.skillSource(i.spec)
		if err = os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
			return nil, err
		}
		defer func() {
			if !i.Active {
				_ = os.RemoveAll(dest)
			}
		}()
		if a.Source == "workspace" {
			if u.member.ID == "" || !u.box.Config.Capabilities.Workspace.Enabled {
				return nil, errors.New("自建技能需要成员工作区")
			}
			if err := u.saveWorkspaceSkill(a.Path, dest); err != nil {
				return nil, err
			}
			i.Version = i.ID
			i.Origin = u.member.ID
		} else {
			i.Version, err = a.Download(u.ctx, dest)
			if err != nil {
				return nil, err
			}
		}
		i.CreatedAt = now()
	}
	skill, err := discovery.Inspect(s.skillSource(i.spec))
	if err != nil {
		return nil, err
	}
	if i.Name != "" && i.Name != skill.Name {
		return nil, fmt.Errorf("历史技能 %s 已改名为 %s", i.Name, skill.Name)
	}
	i.Name = skill.Name
	idx, err := s.skillIndex()
	if err != nil {
		return nil, err
	}
	if old, exists := idx.entries[i.Name]; exists && !old.managed {
		return nil, fmt.Errorf("本机目录已有同名技能 %s", i.Name)
	}
	var undo func()
	err = s.Guard(u.room.ID, u.room.Revision, func(tx *sql.Tx) error {
		var existing string
		var enabled bool
		err := tx.QueryRowContext(u.ctx, "SELECT directory,enabled FROM skill_settings WHERE name=?", i.Name).Scan(&existing, &enabled)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			enabled = true
		case err != nil:
			return err
		default:
			if !a.Update && a.Restore == "" {
				return fmt.Errorf("技能 %s 已登记，更新同一来源可用 update", i.Name)
			}
			var source, origin string
			if err := tx.QueryRowContext(u.ctx, "SELECT source,origin FROM capability_installs WHERE kind='skill' AND name=? AND spec=?", i.Name, existing).Scan(&source, &origin); err != nil || source != i.Source || origin != i.Origin {
				return fmt.Errorf("另一个来源已登记 %s", i.Name)
			}
		}
		if a.Restore == "" {
			if err := i.save(u.ctx, tx); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(u.ctx, `INSERT INTO skill_settings(name,directory,enabled) VALUES(?,?,1) ON CONFLICT(name) DO UPDATE SET directory=excluded.directory`, i.Name, i.spec)
		if err != nil {
			return err
		}
		i.Enabled = enabled
		if err := u.installReceipt(tx, i); err != nil {
			return err
		}
		undo, err = s.switchSkill(i.Name, existing, i.spec)
		return err
	})
	if err != nil {
		if undo != nil {
			undo()
		}
		return nil, err
	}
	i.Active = true
	u.receiptSaved = u.run.ID != ""
	return i, nil
}
func (u *toolUse) installReceipt(tx *sql.Tx, i installation) error {
	if u.run.ID == "" {
		return u.ctx.Err()
	}
	i.Active = true
	_, err := tx.ExecContext(u.ctx, "UPDATE tool_runs SET result=?,status='succeeded' WHERE id=?", asJSON(i), u.run.ID)
	return err
}

func (u *toolUse) saveWorkspaceSkill(dir, dest string) error {
	work, err := u.workspaceDir()
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(work)
	if err != nil {
		return err
	}
	defer root.Close()
	pkg, err := root.OpenRoot(strings.TrimPrefix(dir, "/work/"))
	if err != nil {
		return err
	}
	defer pkg.Close()
	return os.CopyFS(dest, pkg.FS())
}

// 把已选技能复制成可修改的工作副本，依赖或脚本的本次改动不会覆盖原包。
func (u *toolUse) copySkill(dest *os.Root, path, name string) (any, error) {
	idx, err := u.box.Store.skillIndex()
	if err != nil {
		return nil, err
	}
	entry, ok := idx.entries[name]
	if !ok || !entry.available() {
		return nil, errors.New("技能未启用或无法读取")
	}
	src, err := os.OpenRoot(entry.Root)
	if err != nil {
		return nil, err
	}
	defer src.Close()
	tmp := ".skill-" + u.run.ID
	if err = dest.Mkdir(tmp, 0700); err != nil {
		return nil, err
	}
	defer dest.RemoveAll(tmp)
	err = fs.WalkDir(src.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err = u.ctx.Err(); err != nil {
			return err
		}
		target := filepath.Join(tmp, rel)
		if d.IsDir() {
			return dest.MkdirAll(target, 0700)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("技能中包含非常规文件 %s", rel)
		}
		data, err := src.ReadFile(rel)
		if err != nil {
			return err
		}
		return dest.WriteFile(target, data, 0600|info.Mode().Perm()&0111)
	})
	if err != nil {
		return nil, err
	}
	if err = dest.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	if err = dest.Rename(tmp, path); err != nil {
		return nil, fmt.Errorf("请指定新的技能目录 %w", err)
	}
	return map[string]any{"path": "/work/" + path, "name": name}, nil
}
