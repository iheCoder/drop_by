package dropby

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

type appEvent struct {
	Action    string      `json:"action,omitempty"`
	Revision  int64       `json:"revision"`
	Version   int         `json:"version"`
	Actor     appActor    `json:"actor"`
	Changes   []appChange `json:"changes"`
	CreatedAt string      `json:"created_at"`
}

// 每一次实际修改都可追溯。数据历史与作品源码历史分别编号，阅读不会追加记录。
func (k appKey) history(tx *sql.Tx, after int64) ([]appEvent, error) {
	rows, err := tx.Query(`SELECT revision,version,actor,changes,created_at,action FROM app_events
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
		if err = rows.Scan(&event.Revision, &event.Version, &actor, &changes, &event.CreatedAt, &event.Action); err != nil {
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
	if r.Base == nil || *r.Base < 0 || *r.Base > rev {
		return errAppConflict
	}
	if *r.Base == rev {
		return nil
	}
	events, err := r.history(tx, *r.Base)
	if err != nil {
		return err
	}
	for _, event := range events {
		for _, old := range event.Changes {
			for _, change := range r.Changes {
				n := min(len(change.Path), len(old.Path))
				if slices.Equal(change.Path[:n], old.Path[:n]) {
					return errAppConflict
				}
			}
		}
	}
	return nil
}

// 同一请求跨断线重试时返回首次提交的结果。操作号由每次动作生成，不按内容去重。
// 只为确实改变状态的请求保存回执，和状态、历史一起提交。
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
	sum := sha256.Sum256([]byte(asJSON(r)))
	if !slices.Equal(digest, sum[:]) {
		return nil, errors.New("操作号已用于不同请求")
	}
	var out appSnapshot
	err = json.Unmarshal(raw, &out)
	return &out, err
}

func (r appRequest) remember(tx *sql.Tx, out appSnapshot) error {
	if r.RequestID == "" {
		return nil
	}
	sum := sha256.Sum256([]byte(asJSON(r)))
	_, err := tx.Exec(`INSERT INTO app_receipts(room,artifact_id,instance,actor_id,request_id,digest,response)
		VALUES(?,?,?,?,?,?,?)`, r.Room, r.ID, r.Instance, out.Actor.ID, r.RequestID, sum[:], asJSON(out))
	return err
}
