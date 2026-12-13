package dropby

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// 一份网页可以在不同聊天中使用，也可以在同一聊天开多局。版次属于程序，
// 不参与存档主键。仅打开网页时，从空对象读起，不为它生成任何存档。
type appKey struct {
	Room     string `json:"room"`
	ID       string `json:"id"`
	Instance string `json:"instance"`
}

type appActor struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type appChange struct {
	Path   []string        `json:"path"`
	Value  json.RawMessage `json:"value,omitempty"`
	Remove bool            `json:"remove,omitempty"`
}

type appRequest struct {
	caption      string
	priorVersion int
	appKey
	Action    string          `json:"action,omitempty"`
	Args      json.RawMessage `json:"args,omitempty"`
	From      *string         `json:"from,omitempty"`
	Target    *int64          `json:"target,omitempty"`
	RequestID string          `json:"request_id,omitempty"`
	After     int64           `json:"after,omitempty"`
	Op        string          `json:"op"`
	Version   int             `json:"version"`
	Path      []string        `json:"path,omitempty"`
	Base      *int64          `json:"base,omitempty"`
	Changes   []appChange     `json:"changes,omitempty"`
	AutoBases []int64         `json:"auto_bases,omitempty"`
}

type appSnapshot struct {
	changed     bool
	DataVersion int      `json:"data_version,omitempty"`
	Revision    int64    `json:"revision"`
	Value       any      `json:"value"`
	Found       bool     `json:"found"`
	Version     int      `json:"version"`
	Actor       appActor `json:"actor"`
}

var (
	errAppMissing  = errors.New("当前聊天中找不到这个网页应用")
	errAppConflict = errors.New("进度已变化，请查看最新内容后重试")
)

func (s *Store) initApps() error {
	// 当前状态供每次打开直接读取。历史只追加实际提交的补丁，不为每次点击复制整份状态。
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS app_states(
		room TEXT NOT NULL, artifact_id TEXT NOT NULL, instance TEXT NOT NULL,
		revision INTEGER NOT NULL, value TEXT NOT NULL, PRIMARY KEY(room,artifact_id,instance));
	CREATE TABLE IF NOT EXISTS app_events(
		room TEXT NOT NULL, artifact_id TEXT NOT NULL, instance TEXT NOT NULL,
		revision INTEGER NOT NULL, version INTEGER NOT NULL, actor TEXT NOT NULL,
		changes TEXT NOT NULL, created_at TEXT NOT NULL,action TEXT NOT NULL DEFAULT '',
		data_version INTEGER, caption TEXT NOT NULL DEFAULT '',
		PRIMARY KEY(room,artifact_id,instance,revision));
	CREATE TABLE IF NOT EXISTS app_receipts(
		room TEXT NOT NULL, artifact_id TEXT NOT NULL, instance TEXT NOT NULL,
		actor_id TEXT NOT NULL, request_id TEXT NOT NULL, digest BLOB NOT NULL,
		response TEXT NOT NULL, PRIMARY KEY(room,artifact_id,instance,actor_id,request_id));`)
	if err != nil {
		return err
	}
	// 前两个阶段写入的进度没有单独的数据格式号，读取时沿用当时的程序版次。
	for name, definition := range map[string]string{"action": "TEXT NOT NULL DEFAULT ''", "data_version": "INTEGER", "caption": "TEXT NOT NULL DEFAULT ''"} {
		var exists bool
		if err = s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info('app_events') WHERE name=?)", name).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			if _, err = s.db.Exec("ALTER TABLE app_events ADD COLUMN " + name + " " + definition); err != nil {
				return err
			}
		}
	}
	return nil
}

// 房间收到的是分享的那一版，原作者后来私下改过的版本不能借此运行。
// 个人探索没有房间，沿用原作者的个人作品范围。
func (k appKey) source(tx *sql.Tx, actor appActor, withCode bool) (Artifact, error) {
	var a Artifact
	query := `SELECT a.version,a.format,CASE WHEN ? THEN a.content ELSE '' END FROM artifacts a WHERE a.id=? AND `
	args := []any{withCode, k.ID}
	if k.Room == "" {
		query += "a.conversation_id IS NULL AND a.member_id=?"
		args = append(args, actor.ID)
	} else {
		query += visibleArtifactSQL
		args = append(args, k.Room, "", k.Room)
	}
	err := tx.QueryRow(query+" ORDER BY a.version DESC LIMIT 1", args...).Scan(&a.Version, &a.Format, &a.Content)
	if errors.Is(err, sql.ErrNoRows) || err == nil && a.Format != "html" {
		return a, errAppMissing
	}
	return a, err
}

func decodeAppValue(raw []byte) (any, error) {
	// 非本次写入的数字需逐字保留，包括 JS 安全整数范围外的工具数据。
	var value any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	err := d.Decode(&value)
	return value, err
}

func (k appKey) load(tx *sql.Tx) (any, int64, int, error) {
	var rev int64
	var raw []byte
	var version int
	err := tx.QueryRow(`SELECT s.revision,s.value,coalesce(e.data_version,e.version,0)
 FROM app_states s LEFT JOIN app_events e USING(room,artifact_id,instance,revision)
 WHERE room=? AND artifact_id=? AND instance=?`, k.Room, k.ID, k.Instance).Scan(&rev, &raw, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return map[string]any{}, 0, 0, nil
	}
	if err != nil {
		return nil, 0, 0, err
	}
	value, err := decodeAppValue(raw)
	return value, rev, version, err
}

func appValue(value any, path []string) (any, bool) {
	for _, key := range path {
		obj, _ := value.(map[string]any)
		var ok bool
		value, ok = obj[key]
		if !ok {
			return nil, false
		}
	}
	return value, true
}

// 路径按对象键逐段走，点号、斜杠也可作为键名。数组整体替换，以免移动后的下标指向另一项。
// 在内存中顺序应用，任意一步失败都不落库。显式写入 null 和删除字段是两种不同操作。
func applyAppChanges(root any, changes []appChange) (any, error) {
	for i, c := range changes {
		if (len(c.Value) > 0) == c.Remove || c.Path == nil {
			return nil, fmt.Errorf("第 %d 项修改需提供 path 以及 value 或 remove", i+1)
		}
		var value any
		if !c.Remove {
			var err error
			value, err = decodeAppValue(c.Value)
			if err != nil {
				return nil, err
			}
		}
		if len(c.Path) == 0 {
			root = value
			if c.Remove {
				root = map[string]any{}
			}
			continue
		}
		parent := root
		for j, key := range c.Path {
			obj, ok := parent.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("路径 %v 不是对象，无法写入子项", c.Path[:j])
			}
			if j == len(c.Path)-1 {
				if c.Remove {
					delete(obj, key)
				} else {
					obj[key] = value
				}
				break
			}
			if _, ok := obj[key]; !ok {
				if c.Remove {
					break
				}
				obj[key] = map[string]any{}
			}
			parent = obj[key]
		}
	}
	return root, nil
}

func (s *Store) updateApp(tx *sql.Tx, r appRequest, actor appActor, source Artifact, root any, rev int64, dataVersion int) (any, int64, error) {
	if source.Version != r.Version {
		return nil, rev, errArtifactConflict
	}
	if err := s.checkAppBase(tx, r, rev); err != nil {
		return nil, rev, err
	}
	before := asJSON(root)
	next, err := applyAppChanges(root, r.Changes)
	if err != nil {
		return nil, rev, err
	}
	raw := asJSON(next)
	// 迁移允许声明新格式与现有数据兼容，不强求作者为升级版号改动某个业务字段。
	formatChanged := rev > 0 && dataVersion != r.priorVersion
	// createAppSlot 已跳过从未写入的来源。复制已有进度时，即使内容清空成了 {}，
	// 也要通过副本的第一条事件保留原来的格式，供列表、历史和后续迁移读取。
	copying := r.Op == "create" && r.From != nil
	if raw == before && !formatChanged && !copying {
		return next, rev, nil
	}

	rev++
	_, err = tx.Exec(`INSERT INTO app_states(room,artifact_id,instance,revision,value) VALUES(?,?,?,?,?)
		ON CONFLICT(room,artifact_id,instance) DO UPDATE SET revision=excluded.revision,value=excluded.value`,
		r.Room, r.ID, r.Instance, rev, raw)
	if err != nil {
		return nil, rev, err
	}
	_, err = tx.Exec(`INSERT INTO app_events(room,artifact_id,instance,revision,version,actor,changes,created_at,action,data_version,caption)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`, r.Room, r.ID, r.Instance, rev, source.Version, asJSON(actor), asJSON(r.Changes), now(), r.Action, dataVersion, r.caption)
	return next, rev, err
}
