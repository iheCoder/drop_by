package dropby

import (
	"database/sql"
	"encoding/json"
)

// 每个路径只保留两个版次，不保存字段值。覆盖父对象要看整棵子树最近的改动，
// 写子项时只检查祖先本身是否被替换或删除，兄弟项的修改仍可以合并。
type appPathNode struct {
	direct, subtree int64
	children        map[string]*appPathNode
}

func (node *appPathNode) record(path []string, revision int64) {
	for _, key := range path {
		if node.direct >= revision {
			return // 该祖先已经整体替换，更早的子项修改不会再影响判断。
		}
		node.subtree = max(node.subtree, revision)
		if node.children == nil {
			node.children = make(map[string]*appPathNode)
		}
		if node.children[key] == nil {
			node.children[key] = &appPathNode{}
		}
		node = node.children[key]
	}
	node.direct = max(node.direct, revision)
	if revision >= node.subtree {
		node.subtree = revision
		node.children = nil
	}
}

func (node *appPathNode) conflicts(path []string, base int64) bool {
	for _, key := range path {
		if node.direct > base {
			return true
		}
		node = node.children[key]
		if node == nil {
			return false
		}
	}
	return node.subtree > base
}

// 历史是唯一持久化依据。某个存档首次遇到过期提交时才建立索引，
// 只读取提交依据之后的路径。后续提交在事务成功后直接登记。
// 如果另一份更早的草稿到来，再向前补齐尚未读过的一段。
type appPathIndex struct {
	after int64
	root  appPathNode
}

func (idx *appPathIndex) extend(tx *sql.Tx, k appKey, after int64) error {
	if after >= idx.after {
		return nil
	}
	rows, err := tx.Query(`SELECT revision,changes FROM app_events
		WHERE room=? AND artifact_id=? AND instance=? AND revision>? AND revision<=?`,
		k.Room, k.ID, k.Instance, after, idx.after)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var revision int64
		var raw []byte
		var changes []struct{ Path []string }
		if err = rows.Scan(&revision, &raw); err != nil {
			return err
		}
		if err = json.Unmarshal(raw, &changes); err != nil {
			return err
		}
		for _, change := range changes {
			idx.root.record(change.Path, revision)
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	idx.after = after
	return nil
}

func (s *Store) checkAppBase(tx *sql.Tx, r appRequest, rev int64) error {
	// 显式 base 适用于整批。自动依据与 changes 一一对应，取最早版本
	// 仅用于确定索引范围，每项仍独立判断，再整批提交或拒绝。
	bases := r.AutoBases
	if r.Base != nil {
		bases = []int64{*r.Base}
	} else if bases == nil || len(bases) != len(r.Changes) {
		return errAppConflict
	}
	earliest := rev
	for _, base := range bases {
		if base < 0 || base > rev {
			return errAppConflict
		}
		earliest = min(earliest, base)
	}
	if earliest == rev {
		return nil
	}

	cached, _ := s.appPaths.LoadOrStore(r.appKey, &appPathIndex{after: rev})
	index := cached.(*appPathIndex)
	if err := index.extend(tx, r.appKey, earliest); err != nil {
		return err
	}
	for i, change := range r.Changes {
		base := earliest
		if r.Base == nil {
			base = bases[i]
		}
		if index.root.conflicts(change.Path, base) {
			return errAppConflict
		}
	}
	return nil
}
