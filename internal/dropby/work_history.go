package dropby

import (
	"database/sql"
	"errors"
	"fmt"
)

func (s *Store) initWorkHistory() error {
	for _, name := range []string{"assigned_by", "parent_id", "first_speakers"} {
		var exists int
		if err := s.db.QueryRow(`SELECT count(*) FROM pragma_table_info('work') WHERE name=?`, name).Scan(&exists); err != nil {
			return err
		}
		if exists == 0 {
			if _, err := s.db.Exec(`ALTER TABLE work ADD COLUMN ` + name + ` TEXT NOT NULL DEFAULT ''`); err != nil {
				return err
			}
		}
	}
	// 旧版本没有保存中间委托父链，但保存了同群触发根。迁移只恢复这个确知
	// 的祖先关系，使取消旧事项也能覆盖已存在的后续，不捏造更细的交接顺序。
	if _, err := s.db.Exec(`UPDATE work SET parent_id=root_id WHERE parent_id='' AND root_id<>'' AND root_id<>id AND EXISTS(SELECT 1 FROM work parent WHERE parent.id=work.root_id AND parent.conversation_id=work.conversation_id)`); err != nil {
		return err
	}
	return nil
}

// 取消事项收束其后续和分享，晚到结果不能把已取消的话题重新拉起来。
func stopWorkFamily(tx *sql.Tx, room, id string) error {
	_, err := tx.Exec(`WITH RECURSIVE family(id) AS (SELECT id FROM work WHERE id=? AND coalesce(conversation_id,'')=? UNION SELECT w.id FROM work w JOIN family f ON w.parent_id=f.id WHERE coalesce(w.conversation_id,'')=?)
 UPDATE work SET status='stopped',result=CASE WHEN result='' THEN '用户已取消这件事，保留现有成果。' ELSE result END WHERE id IN (SELECT id FROM family) AND (status IN ('pending','running','waiting_budget','paused') OR id=?)`, id, room, room, id)
	return err
}

func (s *Store) checkMembership(c Conversation, member string) error {
	if c.ID == "" && c.Kind == "personal" {
		_, err := s.Member(member)
		return err
	}
	var present int
	err := s.db.QueryRow(`SELECT count(*) FROM conversations c JOIN participants p ON p.conversation_id=c.id WHERE c.id=? AND c.revision=? AND p.member_id=?`, c.ID, c.Revision, member).Scan(&present)
	if err != nil {
		return err
	}
	if present != 1 {
		return ErrStale
	}
	return nil
}

// 工作属于当前会话的共享执行记录，读取不能越过群聊/私聊边界。
func (s *Store) ReadWork(room, id string) (Work, error) {
	w, err := scanWork(s.db.QueryRow(`SELECT `+workColumns+` FROM work WHERE coalesce(conversation_id,'')=? AND id=?`, room, id))
	if errors.Is(err, sql.ErrNoRows) {
		return w, fmt.Errorf("当前聊天没有这项工作")
	}
	if err == nil && w.Kind == "research" && room != "" {
		err = s.db.QueryRow("SELECT coalesce((SELECT call_id FROM voice_requests WHERE work_id=?),0)", id).Scan(&w.voiceCall)
	}
	return w, err
}

// 活跃工作不能因为创建得早就被最近 50 条已完成记录挤掉。调用者按需给出
// 简短索引，详情仍用 ReadWork 读取，而不是把每项任务全文塞进所有上下文。
func (s *Store) OpenWork(room string, personal ...bool) ([]Work, error) {
	includeExploration := room == "" && len(personal) > 0 && personal[0]
	rows, err := s.db.Query(`SELECT `+workColumns+` FROM work WHERE coalesce(conversation_id,'')=? AND status IN ('pending','running','waiting_budget','paused') AND (kind IN ('research','revisit') OR (? AND kind='explore')) ORDER BY due_at,created_at`, room, includeExploration)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Work{}
	for rows.Next() {
		w, err := scanWork(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, w)
	}
	return list, rows.Err()
}
