package dropby

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

type appEvent struct {
	DataVersion int         `json:"data_version"`
	Caption     string      `json:"caption,omitempty"`
	Action      string      `json:"action,omitempty"`
	Revision    int64       `json:"revision"`
	Version     int         `json:"version"`
	Actor       appActor    `json:"actor"`
	Changes     []appChange `json:"changes"`
	CreatedAt   string      `json:"created_at"`
}

// 每一次实际修改都可追溯。数据历史与作品源码历史分别编号，阅读不会追加记录。
func (k appKey) history(tx *sql.Tx, after int64) ([]appEvent, error) {
	rows, err := tx.Query(`SELECT revision,version,actor,changes,created_at,action,coalesce(data_version,version),caption FROM app_events
		WHERE room=? AND artifact_id=? AND instance=? AND revision>? ORDER BY revision`,
		k.Room, k.ID, k.Instance, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := []appEvent{}
	for rows.Next() {
		var event appEvent
		var actor, changes []byte
		if err = rows.Scan(&event.Revision, &event.Version, &actor, &changes, &event.CreatedAt, &event.Action, &event.DataVersion, &event.Caption); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(actor, &event.Actor); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(changes, &event.Changes); err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, rows.Err()
}

// 两人基于同一份清单勾选不同物品可以同时成功。父对象覆盖、删除和回写同一项
// 都会丢掉别人的修改，连同这次提交的其他修改一并退回。
func (r appRequest) checkBase(tx *sql.Tx, rev int64) error {
	// 显式 base 适用于整批，SDK 自动推导的依据与 changes 一一对应。
	// 从最早的依据读取一次历史，再按各项自己的起点判断冲突。
	earliest := rev
	if r.Base != nil {
		earliest = *r.Base
		if earliest < 0 || earliest > rev {
			return errAppConflict
		}
	} else {
		if r.AutoBases == nil || len(r.AutoBases) != len(r.Changes) {
			return errAppConflict
		}
		for _, base := range r.AutoBases {
			if base < 0 || base > rev {
				return errAppConflict
			}
			earliest = min(earliest, base)
		}
	}
	if earliest == rev {
		return nil
	}
	events, err := r.history(tx, earliest)
	if err != nil {
		return err
	}
	for _, event := range events {
		for i, change := range r.Changes {
			if r.Base == nil && event.Revision <= r.AutoBases[i] {
				continue
			}
			for _, old := range event.Changes {
				n := min(len(change.Path), len(old.Path))
				if slices.Equal(change.Path[:n], old.Path[:n]) {
					return errAppConflict
				}
			}
		}
	}
	return nil
}

// 自动推导的路径进度只在首次写入时参与冲突检查。重开网页可能重新推导出
// 不同的进度，已保存的操作仍是同一次。显式 base 和完整业务参数继续参与比对。
func (r appRequest) receiptDigest() [sha256.Size]byte {
	if r.Op == "patch" {
		r.AutoBases = nil
	}
	return sha256.Sum256([]byte(asJSON(r)))
}

// 同一请求跨断线重试时返回首次提交的结果。操作号由每次动作生成，不按内容去重。
// 无变化的动作也保留回执，避免另一个人修改后重试却产生意外的新操作。
func (r appRequest) receipt(tx *sql.Tx, actor appActor) (*appSnapshot, error) {
	if r.RequestID == "" {
		return nil, nil
	}
	var digest, raw []byte
	err := tx.QueryRow(`SELECT digest,response FROM app_receipts WHERE room=? AND artifact_id=? AND instance=? AND actor_id=? AND request_id=?`,
		r.Room, r.ID, r.Instance, actor.ID, r.RequestID).Scan(&digest, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sum := r.receiptDigest()
	if !slices.Equal(digest, sum[:]) {
		return nil, errors.New("操作号已用于不同请求")
	}
	var out appSnapshot
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	err = dec.Decode(&out)
	return &out, err
}

func (r appRequest) remember(tx *sql.Tx, out appSnapshot) error {
	if r.RequestID == "" {
		return nil
	}
	sum := r.receiptDigest()
	_, err := tx.Exec(`INSERT INTO app_receipts(room,artifact_id,instance,actor_id,request_id,digest,response)
		VALUES(?,?,?,?,?,?,?)`, r.Room, r.ID, r.Instance, out.Actor.ID, r.RequestID, sum[:], asJSON(out))
	return err
}

// 存档名在同一聊天和作品内唯一。默认进度即使从未写入也可以打开，不为列表创建空记录。
type appSlot struct {
	DataVersion int    `json:"data_version"`
	Instance    string `json:"instance"`
	Revision    int64  `json:"revision"`
	Version     int    `json:"version"`
	UpdatedAt   string `json:"updated_at"`
}

func (k appKey) slots(tx *sql.Tx) ([]appSlot, error) {
	rows, err := tx.Query(`SELECT s.instance,s.revision,coalesce(e.version,0),coalesce(e.data_version,e.version,0),coalesce(e.created_at,'')
	 FROM app_states s LEFT JOIN app_events e USING(room,artifact_id,instance,revision)
	 WHERE room=? AND artifact_id=? ORDER BY (instance='') DESC,created_at DESC,instance`, k.Room, k.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	slots := []appSlot{{}}
	for rows.Next() {
		var slot appSlot
		if err = rows.Scan(&slot.Instance, &slot.Revision, &slot.Version, &slot.DataVersion, &slot.UpdatedAt); err != nil {
			return nil, err
		}
		if slot.Instance == "" {
			slots[0] = slot
		} else {
			slots = append(slots, slot)
		}
	}
	return slots, rows.Err()
}

// 回到指定时刻只重放当时实际提交的补丁，不重新执行网页的随机动作或外部操作。
func (k appKey) at(tx *sql.Tx, target *int64) (any, int, error) {
	if target == nil || *target < 0 {
		return nil, 0, errors.New("请提供原进度序号 target")
	}
	var root any = map[string]any{}
	if *target == 0 {
		return root, 0, nil
	}
	rows, err := tx.Query(`SELECT revision,coalesce(data_version,version),changes FROM app_events
	WHERE room=? AND artifact_id=? AND instance=? AND revision<=? ORDER BY revision`, k.Room, k.ID, k.Instance, *target)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var revision int64
	var version int
	for rows.Next() {
		var raw []byte
		if err = rows.Scan(&revision, &version, &raw); err != nil {
			return nil, 0, err
		}
		var changes []appChange
		if err = json.Unmarshal(raw, &changes); err != nil {
			return nil, 0, err
		}
		root, err = applyAppChanges(root, changes)
		if err != nil {
			return nil, 0, err
		}
	}
	if err = rows.Err(); err != nil {
		return nil, 0, err
	}
	if revision != *target {
		return nil, 0, errors.New("找不到该进度记录")
	}
	return root, version, nil
}

// 只有明确新建时才占用名字；两个同时发起的创建不能互相覆盖。
// 复制时保留数据格式所属的程序版次，后续各自操作互不影响。
func (r appRequest) createSlot(tx *sql.Tx, source Artifact, actor appActor) (int64, error) {
	if r.Version != source.Version {
		return 0, errArtifactConflict
	}
	result, err := tx.Exec(`INSERT INTO app_states(room,artifact_id,instance,revision,value)
	 VALUES(?,?,?,0,'{}') ON CONFLICT DO NOTHING`, r.Room, r.ID, r.Instance)
	if err != nil {
		return 0, err
	}
	if n, err := result.RowsAffected(); err != nil {
		return 0, err
	} else if n == 0 {
		return 0, errors.New("已有同名存档，请直接打开或另取名字")
	}
	if r.From == nil {
		return 0, nil
	}
	key := r.appKey
	key.Instance = *r.From
	if key == r.appKey {
		return 0, errors.New("请另取一个存档名")
	}
	value, rev, version, err := key.load(tx)
	if err != nil {
		return 0, err
	}
	if r.Base != nil && *r.Base != rev {
		return 0, errAppConflict
	}
	if rev == 0 {
		if key.Instance != "" {
			var exists bool
			if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM app_states WHERE room=? AND artifact_id=? AND instance=?)", key.Room, key.ID, key.Instance).Scan(&exists); err != nil {
				return 0, err
			}
			if !exists {
				return 0, errors.New("找不到要复制的存档")
			}
		}
		return 0, nil
	}
	zero := int64(0)
	r.Action = "复制进度"
	r.Base = &zero
	r.Changes = []appChange{{Path: []string{}, Value: json.RawMessage(asJSON(value))}}
	_, rev, err = r.update(tx, actor, source, map[string]any{}, 0, version)
	return rev, err
}
