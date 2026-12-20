package dropby

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"drop_by/internal/dropby/tools/member"
)

// PersonalActivity 只保存本人近期在意的事情，不建立另一套人格或群任务。
// 时钟提供活动机会，不决定必须说话，也不累计发言次数。
type PersonalActivity struct {
	Body      string `json:"body"`
	UpdatedAt string `json:"updated_at"`
}

func (s *Store) initPersonalActivity() error {
	// 探索和作品可以先属于一个人，还没有分享对象。用 NULL 表达这个归属，
	// 不创建隐藏房间或伪造用户消息。旧行、索引和外键关系完整保留。
	for _, table := range []string{"work", "artifacts"} {
		var required int
		if err := s.db.QueryRow(`SELECT "notnull" FROM pragma_table_info(?) WHERE name='conversation_id'`, table).Scan(&required); err != nil {
			return err
		}
		if required == 0 {
			continue
		}
		var definition string
		if err := s.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&definition); err != nil {
			return err
		}
		rows, err := s.db.Query(`SELECT sql FROM sqlite_master WHERE type='index' AND tbl_name=? AND sql IS NOT NULL`, table)
		if err != nil {
			return err
		}
		var indexes []string
		for rows.Next() {
			var index string
			if err = rows.Scan(&index); err != nil {
				rows.Close()
				return err
			}
			indexes = append(indexes, index)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		definition = strings.Replace(definition, "conversation_id TEXT NOT NULL REFERENCES conversations(id)", "conversation_id TEXT REFERENCES conversations(id)", 1)
		if _, err = s.db.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
			return err
		}
		err = func() error {
			tx, err := s.db.Begin()
			if err != nil {
				return err
			}
			defer tx.Rollback()
			temporary := table + "_personal_migration"
			if _, err = tx.Exec("CREATE TABLE " + temporary + definition[strings.Index(definition, "("):]); err != nil {
				return err
			}
			if _, err = tx.Exec("INSERT INTO " + temporary + " SELECT * FROM " + table); err != nil {
				return err
			}
			if _, err = tx.Exec("DROP TABLE " + table); err != nil {
				return err
			}
			if _, err = tx.Exec("ALTER TABLE " + temporary + " RENAME TO " + table); err != nil {
				return err
			}
			for _, index := range indexes {
				if _, err = tx.Exec(index); err != nil {
					return err
				}
			}
			return tx.Commit()
		}()
		_, fkErr := s.db.Exec(`PRAGMA foreign_keys=ON`)
		if err != nil {
			return err
		}
		if fkErr != nil {
			return fkErr
		}
	}
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS personal_activity(
 member_id TEXT PRIMARY KEY REFERENCES members(id), body TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL DEFAULT '', next_at INTEGER NOT NULL DEFAULT 0,
 rhythm_enabled INTEGER NOT NULL DEFAULT 1, rhythm_timezone TEXT NOT NULL DEFAULT 'Asia/Shanghai', rhythm_windows TEXT NOT NULL DEFAULT '');
 INSERT OR IGNORE INTO personal_activity(member_id) SELECT id FROM members;
 UPDATE work SET status='superseded' WHERE kind='explore' AND member_id='' AND status IN ('pending','waiting_budget');`)
	if err != nil {
		return err
	}
	return s.ensureWakeColumns()
}

func (s *Store) personalActivity(member string) (PersonalActivity, error) {
	var a PersonalActivity
	err := s.db.QueryRow(`SELECT body,updated_at FROM personal_activity WHERE member_id=?`, member).Scan(&a.Body, &a.UpdatedAt)
	if err == sql.ErrNoRows {
		err = nil
	}
	return a, err
}

// 人和房间是可以交流的对象，不默认携带所有聊天原文。成员想去哪里交流，
// 再用 read_conversation 看现场；个人方向不被某个房间的旧话题占满。
func (s *Store) memberRooms(member string) ([]Conversation, error) {
	rows, err := s.db.Query(`SELECT p.conversation_id FROM participants p JOIN conversations c ON c.id=p.conversation_id WHERE p.member_id=? AND c.archived_at='' ORDER BY p.rowid`, member)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	rooms := []Conversation{}
	for _, id := range ids {
		c, err := s.Conversation(id)
		if err != nil {
			return nil, err
		}
		c.Avatar = ""
		c.LastMessage = ""
		rooms = append(rooms, c)
	}
	return rooms, nil
}

func (s *Store) personalConversation(member string) (Conversation, error) {
	if _, err := s.Member(member); err != nil {
		return Conversation{}, err
	}
	rooms, err := s.memberRooms(member)
	if err != nil {
		return Conversation{}, err
	}
	c := Conversation{Kind: "personal", MemberIDs: []string{member}}
	for _, room := range rooms {
		for _, id := range room.MemberIDs {
			if !contains(c.MemberIDs, id) {
				c.MemberIDs = append(c.MemberIDs, id)
			}
		}
	}
	return c, nil
}

const personalFocusTool = member.FocusName

// 空字符串是本人明确清空，缺少 body 的调用不能误删。关注和回执一起提交，
// 中断后重放已完成的调用只取原回执，不会把后来改过的关注写回去。
func (s *Store) setPersonalFocus(ctx context.Context, c Conversation, member, arguments, runID string) (map[string]bool, error) {
	var args struct {
		Body *string `json:"body"`
	}
	if err := json.Unmarshal([]byte(arguments), &args); err != nil || args.Body == nil {
		return nil, fmt.Errorf("body 需要填写字符串，清空时传空字符串")
	}
	body := strings.TrimSpace(*args.Body)
	var receipt map[string]bool
	err := s.Guard(c.ID, c.Revision, func(tx *sql.Tx) error {
		// 同样的正文不刷新日期，也不触碰同表里的唤醒安排。
		result, err := tx.ExecContext(ctx, `INSERT INTO personal_activity(member_id,body,updated_at) VALUES(?,?,?)
 ON CONFLICT(member_id) DO UPDATE SET body=excluded.body,updated_at=excluded.updated_at WHERE personal_activity.body<>excluded.body`, member, body, now())
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		receipt = map[string]bool{"changed": n != 0}
		_, err = tx.ExecContext(ctx, `UPDATE tool_runs SET status='succeeded',result=? WHERE id=?`, asJSON(receipt), runID)
		return err
	})
	return receipt, err
}

// 当前关注和相关关系以有界索引进入上下文，完整经历和行动保留回读入口。
// 不把所有长期记忆塞进每一次活动。
func (e *Engine) personalContext(m Member, w Work) (map[string]any, error) {
	a, err := e.Store.personalActivity(m.ID)
	if err != nil {
		return nil, err
	}
	rooms, err := e.Store.memberRooms(m.ID)
	if err != nil {
		return nil, err
	}
	people := []map[string]string{{"id": "user", "name": "你（真人）"}}
	known := map[string]bool{m.ID: true}
	destinations := []map[string]any{}
	for _, room := range rooms {
		destinations = append(destinations, map[string]any{"id": room.ID, "name": room.Name, "kind": room.Kind, "member_ids": room.MemberIDs, "discussion_paused": room.DiscussionPaused})
		for _, id := range room.MemberIDs {
			if known[id] {
				continue
			}
			other, err := e.Store.Member(id)
			if err != nil {
				return nil, err
			}
			people = append(people, map[string]string{"id": id, "name": other.Name})
			known[id] = true
		}
	}
	rhythm, err := e.Store.WakeRhythm(m.ID)
	if err != nil {
		return nil, err
	}
	// 个人活动同样不自动加载旧经历、工具索引和工作正文，按需使用已有读取工具。
	return map[string]any{"time": now(), "local_time": time.Now().Format(time.RFC3339), "self": e.memberIdentity(m, Conversation{Kind: "personal"}), "wakeup": rhythm.contextValue(time.Now()), "personal_focus": PersonalActivity{Body: a.Body, UpdatedAt: a.UpdatedAt}, "people": people, "conversations": destinations, "trigger": map[string]string{"id": w.ID, "kind": w.Kind}}, nil
}

func (s *Store) personalToolRuns(member string) ([]ToolRun, error) {
	rows, err := s.db.Query(`SELECT id,work_id,member_id,name,arguments,result,status,created_at,reread_at FROM tool_runs WHERE conversation_id='' AND member_id=? ORDER BY rowid DESC`, member)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var runs []ToolRun
	for rows.Next() {
		var r ToolRun
		var args string
		if err = rows.Scan(&r.ID, &r.WorkID, &r.MemberID, &r.Name, &args, &r.Result, &r.Status, &r.CreatedAt, &r.RereadAt); err != nil {
			return nil, err
		}
		r.Arguments = []byte(args)
		runs = append(runs, r)
	}
	return runs, rows.Err()
}

func (s *Store) accessibleConversation(member, id string) (Conversation, error) {
	c, err := s.Conversation(id)
	if err != nil {
		return c, err
	}
	if !contains(c.MemberIDs, member) {
		return c, fmt.Errorf("你不在这个聊天中")
	}
	return c, nil
}

// 用户可在朋友动态看到个人行动；它们不被伪装成当前群的委托。
func (s *Store) personalWorks(members []string) ([]Work, error) {
	rows, err := s.db.Query(`SELECT `+workColumns+` FROM work WHERE conversation_id IS NULL AND member_id IN(SELECT value FROM json_each(?)) ORDER BY created_at DESC LIMIT 50`, asJSON(members))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	jobs := []Work{}
	for rows.Next() {
		job, err := scanWork(rows)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}

func (s *Store) personalFocuses() (map[string]PersonalActivity, error) {
	rows, err := s.db.Query(`SELECT member_id,body,updated_at FROM personal_activity WHERE body<>''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	focus := map[string]PersonalActivity{}
	for rows.Next() {
		var id string
		var a PersonalActivity
		if err := rows.Scan(&id, &a.Body, &a.UpdatedAt); err != nil {
			return nil, err
		}
		focus[id] = a
	}
	return focus, rows.Err()
}
