package dropby

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"drop_by/internal/dropby/tools/artifact"
	appruntime "drop_by/internal/dropby/tools/artifact/runtime"
)

const defaultAppTimeout = 5 * time.Second

func (u *toolUse) useApp(a artifact.AppArgs) (any, error) {
	if a.Op == "guide" {
		return artifact.Guide, nil
	}
	if a.ID == "" {
		return nil, errors.New("请提供网页作品 id")
	}
	room, err := u.targetRoom(a.Room)
	if err != nil {
		return nil, err
	}
	switch a.Op {
	case "read", "history", "describe", "invoke", "instances", "at", "create", "restore":
	default:
		return nil, errors.New("请指定 guide、describe、read、history、invoke、instances、at、create 或 restore")
	}
	r := appRequest{
		appKey: appKey{room.ID, a.ID, a.Instance}, Op: a.Op, Action: a.Action, Args: a.Args,
		Path: a.Path, From: a.From, Target: a.Target, After: a.After, Version: a.Version, Base: a.Base,
	}
	out, err := u.box.Store.appState(u.ctx, r, appActor{u.member.ID, u.member.Name}, u.box.Config.AppActionTimeout, u)
	if err == nil && out.changed {
		u.box.Hub.appChanged(r.appKey)
	}
	return out, err
}

// 动作可能运行一段时间。提交时在同一事务里重新核对原工作、发起场景和操作目标，
// 使暂停或离开聊天发生在执行中间时依旧生效。回执和修改一起落盘，不会重掷一次骰子。
func guardAppTool(tx *sql.Tx, u *toolUse, room string) error {
	if u == nil {
		return nil
	}
	if u.room.ID != "" {
		var current int64
		if err := tx.QueryRow("SELECT revision FROM conversations WHERE id=?", u.room.ID).Scan(&current); err != nil {
			return err
		}
		if current != u.room.Revision {
			return ErrStale
		}
	}
	if room != "" {
		var present bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM participants WHERE conversation_id=? AND member_id=?)", room, u.member.ID).Scan(&present); err != nil {
			return err
		}
		if !present {
			return ErrStale
		}
	}
	if u.work.ID != "" {
		var status string
		if err := tx.QueryRow("SELECT status FROM work WHERE id=?", u.work.ID).Scan(&status); err != nil {
			return err
		}
		if status == "stopped" || status == "superseded" {
			return errActionStopped
		}
	}
	return u.ctx.Err()
}

func (r *appRequest) evaluate(ctx context.Context, source Artifact, actor appActor, root any, timeout time.Duration) (json.RawMessage, []appChange, error) {
	if timeout <= 0 {
		timeout = defaultAppTimeout
	}
	child, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	name := ""
	if r.Op == "invoke" {
		if r.Action == "" {
			return nil, nil, errors.New("请通过 describe 查看可用动作，提供 action")
		}
		name = r.Action
	}
	raw, err := appruntime.Run(child, source.Content, name, json.RawMessage(asJSON(root)), json.RawMessage(asJSON(actor)), r.Args)
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, nil, fmt.Errorf("网页动作运行超过 %s，未保存进度", timeout)
	}
	if err != nil || r.Op == "describe" {
		return raw, nil, err
	}
	// 保留动作原始返回值，包括作者补充的字段，只提取 changes 用于写入。
	var result struct {
		Changes []appChange
		Caption string
	}
	if err = json.Unmarshal(raw, &result); err != nil {
		return nil, nil, fmt.Errorf("动作返回的 changes 格式有误: %w", err)
	}
	r.caption = result.Caption
	return raw, result.Changes, nil
}

// 进度号说明存档有没有人动过，不能说明数据是否还要迁移。拿到这一局的锁后，
// 用实际格式和当前程序核对迁移方向。只为执行脚本补齐省略的版次，回执仍匹配原请求。
func (r *appRequest) prepareMigration(stored, target int) error {
	if stored == target {
		return fmt.Errorf("存档已是第 %d 版格式，无需再次迁移。%w", stored, errAppConflict)
	}
	var args map[string]json.RawMessage
	if len(r.Args) != 0 {
		if err := json.Unmarshal(r.Args, &args); err != nil {
			return fmt.Errorf("迁移参数需要是对象，%w", err)
		}
	}
	if args == nil {
		args = make(map[string]json.RawMessage)
	}
	for key, version := range map[string]int{"fromVersion": stored, "toVersion": target} {
		if raw, ok := args[key]; ok {
			var supplied *int
			if json.Unmarshal(raw, &supplied) != nil || supplied == nil || *supplied != version {
				return fmt.Errorf("当前存档格式为第 %d 版，网页为第 %d 版。%w", stored, target, errAppConflict)
			}
		} else {
			args[key] = json.RawMessage(asJSON(version))
		}
	}
	r.Args = json.RawMessage(asJSON(args))
	return nil
}

func (s *Store) appState(ctx context.Context, r appRequest, actor appActor, timeout time.Duration, u *toolUse) (appSnapshot, error) {
	var out appSnapshot
	// 同一局的动作按顺序对最新状态求值。运行脚本期间释放数据库，其他聊天和其他局无需等待。
	if r.Op == "invoke" || r.Op == "patch" || r.Op == "restore" || r.Op == "create" {
		release, err := s.lockRequest(ctx, r.appKey)
		if err != nil {
			return out, err
		}
		defer release()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	if err = guardAppTool(tx, u, r.Room); err != nil {
		return out, err
	}
	script := r.Op == "invoke" || r.Op == "describe"
	source, err := r.source(tx, actor, script)
	if err != nil {
		return out, err
	}
	if saved, err := r.receipt(tx, actor); err != nil {
		return out, err
	} else if saved != nil {
		return *saved, nil
	}
	out.Version, out.Actor = source.Version, actor
	if r.Op == "instances" {
		out.Value, err = r.slots(tx)
		out.Found = true
		return out, err
	}
	root, rev, stored, err := r.load(tx)
	if err != nil {
		return out, err
	}
	out.Revision = rev
	out.DataVersion = stored
	// 改动其他字段不等于完成格式迁移。只有首次写入、显式迁移或恢复才切换数据版次。
	dataVersion := stored
	if stored == 0 {
		dataVersion = source.Version
	}
	patch := r
	patch.priorVersion = stored
	switch r.Op {
	case "read":
		out.Value, out.Found = appValue(root, r.Path)
		return out, nil
	case "history":
		out.Value, err = r.history(tx, r.After)
		out.Found = true
		return out, err
	case "at", "restore":
		value, version, err := r.at(tx, r.Target)
		if err != nil {
			return out, err
		}
		if r.Op == "at" {
			out.Value, out.Found = appValue(value, r.Path)
			out.Revision = *r.Target
			out.DataVersion = version
			return out, nil
		}
		if r.Base == nil || *r.Base != rev {
			return out, errAppConflict
		}
		patch.Action = fmt.Sprintf("恢复进度 · #%d", *r.Target)
		patch.Changes = []appChange{{Path: []string{}, Value: json.RawMessage(asJSON(value))}}
		dataVersion = version
		if version == 0 {
			dataVersion = source.Version
		}
	case "create":
		if r.Instance == "" {
			return out, errors.New("请为新存档取名")
		}
	case "patch":
		patch.Action = ""
	case "invoke", "describe":
		if r.Version != 0 && r.Version != source.Version {
			return out, errArtifactConflict
		}
		if r.Base != nil && *r.Base != rev {
			return out, errAppConflict
		}
		if r.Op == "invoke" && r.Action == "migrate" {
			if err = patch.prepareMigration(stored, source.Version); err != nil {
				return out, err
			}
			dataVersion = source.Version
		}
		if err = tx.Rollback(); err != nil {
			return out, err
		}
		out.Value, patch.Changes, err = patch.evaluate(ctx, source, actor, root, timeout)
		if err != nil {
			return out, err
		}
		out.Found = true
		if r.Op == "describe" {
			return out, nil
		}

		// 程序在脚本执行期间可能已被编辑。事务内重新确认，不用旧规则改写新程序的存档。
		tx, err = s.db.BeginTx(ctx, nil)
		if err != nil {
			return out, err
		}
		defer tx.Rollback()
		if err = guardAppTool(tx, u, r.Room); err != nil {
			return out, err
		}
		current, err := r.source(tx, actor, false)
		if err != nil {
			return out, err
		}
		if current.Version != source.Version {
			return out, errArtifactConflict
		}
		patch.Base, patch.Version = &rev, source.Version
	default:
		return out, errors.New("未知的应用操作")
	}
	if patch.Version == 0 && (u != nil || r.Op == "create" || r.Op == "restore") {
		patch.Version = source.Version
	}
	if r.Op == "create" {
		out.Revision, err = s.createAppSlot(tx, patch, source, actor)
	} else {
		_, out.Revision, err = s.updateApp(tx, patch, actor, source, root, rev, dataVersion)
	}
	if err != nil {
		return out, err
	}
	out.changed = out.Revision != rev || r.Op == "create"
	if out.changed {
		out.DataVersion = dataVersion
		if r.Op == "create" {
			_, _, out.DataVersion, err = r.load(tx)
			if err != nil {
				return out, err
			}
		}
	}
	if err = r.remember(tx, out); err != nil {
		return out, err
	}
	if u != nil {
		_, err = tx.Exec(`UPDATE tool_runs SET result=?,status='succeeded' WHERE id=?`, asJSON(out), u.run.ID)
		if err != nil {
			return out, err
		}
	}
	err = tx.Commit()
	// 持有同一存档的写锁直到索引更新。只登记已提交的事件，失败、空操作和
	// 重放旧回执都不改变索引。新建副本有独立的键，首次遇到旧依据时自行加载。
	if err == nil && out.Revision > rev && r.Op != "create" {
		if cached, ok := s.appPaths.Load(r.appKey); ok {
			index := cached.(*appPathIndex)
			for _, change := range patch.Changes {
				index.root.record(change.Path, out.Revision)
			}
		}
	}
	if u != nil {
		u.receiptSaved = err == nil
	}
	return out, err
}
