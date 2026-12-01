package dropby

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// 保留原 memories 表及已有数据。附表只补足笔记的出处和修订关系，旧笔记
// 视为第 0 版，首次修改时才存入版本档案；不会凭空给旧数据制造依据。
func (s *Store) initMemories() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS memory_details(
 memory_id TEXT PRIMARY KEY REFERENCES memories(id) ON DELETE CASCADE,
 revision INTEGER NOT NULL, subject_ids TEXT NOT NULL, source_ids TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS memory_versions(
 memory_id TEXT NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
 revision INTEGER NOT NULL, snapshot TEXT NOT NULL, PRIMARY KEY(memory_id,revision));
CREATE TABLE IF NOT EXISTS exploration_memory_picks(
 pick INTEGER PRIMARY KEY AUTOINCREMENT, memory_id TEXT NOT NULL UNIQUE REFERENCES memories(id) ON DELETE CASCADE);
CREATE INDEX IF NOT EXISTS memories_owner_scope ON memories(member_id,conversation_id);`)
	return err
}

const memorySelect = `SELECT m.id,m.member_id,m.conversation_id,m.body,m.source_id,m.updated_at,
 coalesce(d.revision,0),coalesce(d.subject_ids,'[]'),coalesce(d.source_ids,'[]')
 FROM memories m LEFT JOIN memory_details d ON d.memory_id=m.id`

func scanMemory(row interface{ Scan(...any) error }, prefix ...any) (Memory, error) {
	var m Memory
	var subjects, sources string
	fields := append(prefix, &m.ID, &m.MemberID, &m.ConversationID, &m.Body, &m.SourceID, &m.UpdatedAt,
		&m.Revision, &subjects, &sources)
	err := row.Scan(fields...)
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal([]byte(subjects), &m.SubjectIDs); err != nil {
		return m, err
	}
	if err := json.Unmarshal([]byte(sources), &m.SourceIDs); err != nil {
		return m, err
	}
	if len(m.SourceIDs) == 0 && m.SourceID != "" {
		m.SourceIDs = []string{m.SourceID}
	}
	return m, nil
}

func (s *Store) memory(member, room, id string) (Memory, error) {
	m, err := scanMemory(s.db.QueryRow(memorySelect+` WHERE m.id=? AND m.member_id=?`, id, member))
	if errors.Is(err, sql.ErrNoRows) {
		return m, fmt.Errorf("当前没有权限读取这条经历，或这条经历已被删除")
	}
	return m, err
}

// 读记忆先提供可定位的来源。成员核对时可以选择单条来源的阅读范围，
// 或显式展开原文。保留归属和状态，区分别人的说法、自己的经历和工作回执。
type MemoryEvidence struct {
	ID             string `json:"id"`
	ConversationID string `json:"conversation_id"`
	AuthorID       string `json:"author_id"`
	Kind           string `json:"kind"`
	CreatedAt      string `json:"created_at"`
	RereadAt       string `json:"reread_at,omitempty"`
	Body           string `json:"body,omitempty"`
}

func (s *Store) memoryEvidence(member string, ids []string, includeBodies bool) ([]MemoryEvidence, error) {
	result := []MemoryEvidence{}
	for _, id := range ids {
		e := MemoryEvidence{ID: id}
		err := s.db.QueryRow(`SELECT conversation_id,author_id,created_at,CASE WHEN ? THEN body ELSE '' END FROM messages WHERE id=?`, includeBodies, id).
			Scan(&e.ConversationID, &e.AuthorID, &e.CreatedAt, &e.Body)
		e.Kind = "message"
		if errors.Is(err, sql.ErrNoRows) {
			var name, status string
			err = s.db.QueryRow(`SELECT conversation_id,member_id,created_at,reread_at,name,status,CASE WHEN ? THEN result ELSE '' END FROM tool_runs WHERE id=?`, includeBodies, id).
				Scan(&e.ConversationID, &e.AuthorID, &e.CreatedAt, &e.RereadAt, &name, &status, &e.Body)
			e.Kind = "tool:" + name
			// 失败和旧笔记也可以成为反思的来源；保留真实种类与状态，
			// 不由代码替成员判断该材料能支持什么结论。
			if err == nil {
				if !toolResultVisibleTo(ToolRun{Name: name, MemberID: e.AuthorID}, member) {
					return nil, fmt.Errorf("这不是本人的记忆记录：%s", id)
				}
				e.Kind += ":" + status
			}
		}
		if errors.Is(err, sql.ErrNoRows) {
			// 无真人触发的自主工作也有真实来由，但工作计划不能证明已经完成。
			err = s.db.QueryRow(`SELECT coalesce(conversation_id,''),member_id,created_at,CASE WHEN ? THEN instruction || char(10) || '实际状态：' || status || char(10) || result ELSE '' END FROM work WHERE id=? AND member_id=?`, includeBodies, id, member).
				Scan(&e.ConversationID, &e.AuthorID, &e.CreatedAt, &e.Body)
			e.Kind = "work"
		}
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("找不到经历的真实来源：%s", id)
		}
		if err != nil {
			return nil, err
		}
		// 来源由真实参与关系决定；当前在哪个聊天回忆不改变本人已知的经历。
		if e.ConversationID != "" {
			if _, err := s.accessibleConversation(member, e.ConversationID); err != nil {
				return nil, err
			}
		} else if e.AuthorID != member {
			return nil, fmt.Errorf("这不是本人的个人记录：%s", id)
		}
		result = append(result, e)
	}
	return result, nil
}

func (s *Store) readMemory(member, room, id string, revision *int, includeBodies bool) (any, error) {
	m, err := s.memory(member, room, id)
	if err != nil {
		return nil, err
	}
	current := m.Revision
	if revision != nil && *revision != current {
		var raw string
		if err := s.db.QueryRow(`SELECT snapshot FROM memory_versions WHERE memory_id=? AND revision=?`, id, *revision).Scan(&raw); err != nil {
			return nil, fmt.Errorf("没有这版经历记录")
		}
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			return nil, err
		}
	}
	evidence, err := s.memoryEvidence(member, m.SourceIDs, includeBodies)
	if err != nil && m.Revision != 0 {
		return nil, err
	}
	return map[string]any{"memory": m, "evidence": evidence, "current_revision": current,
		"historical": current != m.Revision}, nil
}

type memoryWrite struct {
	ID              string    `json:"id"`
	Revision        *int      `json:"revision"`
	Scope           string    `json:"scope"`
	Body            string    `json:"body"`
	SubjectIDs      *[]string `json:"subject_ids"`
	SourceIDs       []string  `json:"source_ids"`
	NextExploration *bool     `json:"next_exploration"`
}

func (t *Toolbox) remember(ctx context.Context, c Conversation, m Member, w Work, args memoryWrite) (any, error) {
	var previous Memory
	var err error
	if args.ID != "" {
		previous, err = t.Store.memory(m.ID, c.ID, args.ID)
		if err != nil {
			return nil, err
		}
		// 更新者必须确认自己读到的版本；另一个会话刚保存的纠正不能被老草稿覆盖。
		if args.Revision == nil || *args.Revision != previous.Revision {
			return nil, fmt.Errorf("经历已有版本 %d；请 recall 后带 revision 更新原 ID", previous.Revision)
		}
	}
	next := previous
	if next.ID == "" {
		next = Memory{ID: t.Store.ids.New("memory"), MemberID: m.ID, ConversationID: c.ID}
	}
	switch args.Scope {
	case "": // 更新时沿用原范围，不因省略 scope 把个人经历悄悄搬回当前房间。
	case "member":
		next.ConversationID = ""
	case "conversation":
		next.ConversationID = c.ID
	default:
		return nil, fmt.Errorf("记忆范围无效")
	}
	next.Body = strings.TrimSpace(args.Body)
	if next.Body == "" && previous.ID == "" {
		return nil, fmt.Errorf("经历需要非空正文；删除已有笔记需提供 ID 和 revision")
	}
	if args.SubjectIDs != nil {
		next.SubjectIDs = uniqueMemoryIDs(*args.SubjectIDs)
	}
	if next.Body != "" {
		// 没有显式列出来源时仍绑定本次真实触发，兼容原有工具调用。原来的
		// 依据留在版本档案；本版来源去重，绝不按转述次数增加“信任分”。
		next.SourceIDs = uniqueMemoryIDs(args.SourceIDs)
		if len(next.SourceIDs) == 0 {
			source := w.SourceID
			if source == "" {
				source = w.ID
			}
			next.SourceIDs = uniqueMemoryIDs([]string{source})
		}
		if len(next.SourceIDs) == 0 {
			return nil, fmt.Errorf("经历需引用真实消息或行动来源")
		}
		_, err := t.Store.memoryEvidence(m.ID, next.SourceIDs, false)
		if err != nil {
			return nil, err
		}
		next.SourceID = next.SourceIDs[0]
	}
	next.Revision, next.UpdatedAt = previous.Revision+1, now()
	err = t.Store.Guard(c.ID, c.Revision, func(tx *sql.Tx) error {
		if previous.ID != "" {
			var revision int
			if err := tx.QueryRow(`SELECT coalesce(d.revision,0) FROM memories m LEFT JOIN memory_details d ON d.memory_id=m.id WHERE m.id=? AND m.member_id=?`, previous.ID, m.ID).Scan(&revision); err != nil {
				return err
			}
			if revision != previous.Revision {
				return fmt.Errorf("经历在保存期间有了新修正，请重新读取后再更新")
			}
			if next.Body == "" {
				_, err := tx.Exec(`DELETE FROM memories WHERE id=?`, next.ID)
				return err // 附表级联删除；聊天原文不因删除笔记而消失。
			}
			if _, err := tx.Exec(`INSERT OR IGNORE INTO memory_versions VALUES(?,?,?)`, previous.ID, previous.Revision, asJSON(previous)); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`INSERT INTO memories VALUES(?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET conversation_id=excluded.conversation_id,body=excluded.body,source_id=excluded.source_id,updated_at=excluded.updated_at`,
			next.ID, m.ID, next.ConversationID, next.Body, next.SourceID, next.UpdatedAt)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(`INSERT INTO memory_details VALUES(?,?,?,?) ON CONFLICT(memory_id) DO UPDATE SET revision=excluded.revision,subject_ids=excluded.subject_ids,source_ids=excluded.source_ids`,
			next.ID, next.Revision, asJSON(next.SubjectIDs), asJSON(next.SourceIDs)); err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO memory_versions VALUES(?,?,?)`, next.ID, next.Revision, asJSON(next))
		if err == nil && args.NextExploration != nil {
			if *args.NextExploration {
				return selectExplorationMemory(tx, m.ID, next.ID)
			}
			_, err = tx.Exec(`DELETE FROM exploration_memory_picks WHERE memory_id=?`, next.ID)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"memory_id": next.ID, "revision": next.Revision, "memory": next, "deleted": next.Body == ""}, nil
}

func uniqueMemoryIDs(ids []string) []string {
	result := []string{}
	for _, id := range ids {
		if id != "" && !contains(result, id) {
			result = append(result, id)
		}
	}
	return result
}
