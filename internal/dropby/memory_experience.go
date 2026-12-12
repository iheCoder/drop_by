package dropby

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// 每次保存笔记时，正文、本版出处和可回读的修订快照在同一个事务中写入。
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
	if err != nil {
		return err
	}

	// 已发布的表把来源列表的首项另存了一列。旧库只在第一次打开时删列，
	// 并在同一事务里去掉修订快照中的重复键，保留每一版自己的完整来源。
	var hasSingleSource bool
	if err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('memories') WHERE name='source_id')`).Scan(&hasSingleSource); err != nil || !hasSingleSource {
		return err
	}
	return s.Guard("", 0, func(tx *sql.Tx) error {
		_, err := tx.Exec(`ALTER TABLE memories DROP COLUMN source_id;
UPDATE memory_versions SET snapshot=json_remove(snapshot,'$.source_id')
 WHERE snapshot->>'$.source_id' = snapshot->>'$.source_ids[0]'`)
		if err != nil {
			return fmt.Errorf("迁移成员笔记的来源字段：%w", err)
		}
		return nil
	})
}

const memoryFrom = " FROM memories m JOIN memory_details d ON d.memory_id=m.id"

const memorySelect = `SELECT m.id,m.member_id,m.conversation_id,m.body,m.updated_at,
 d.revision,d.subject_ids,d.source_ids` + memoryFrom

func scanMemory(row interface{ Scan(...any) error }) (Memory, error) {
	var m Memory
	var subjects, sources string
	err := row.Scan(&m.ID, &m.MemberID, &m.ConversationID, &m.Body, &m.UpdatedAt, &m.Revision, &subjects, &sources)
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal([]byte(subjects), &m.SubjectIDs); err != nil {
		return m, err
	}
	if err := json.Unmarshal([]byte(sources), &m.SourceIDs); err != nil {
		return m, err
	}
	return m, nil
}

func (s *Store) memory(member, id string) (Memory, error) {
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

func (s *Store) memorySource(member, id string, includeBody bool) (MemoryEvidence, error) {
	e := MemoryEvidence{ID: id, Kind: "message"}
	err := s.db.QueryRow(`SELECT conversation_id,author_id,created_at,CASE WHEN ? THEN body ELSE '' END FROM messages WHERE id=?`, includeBody, id).
		Scan(&e.ConversationID, &e.AuthorID, &e.CreatedAt, &e.Body)
	if errors.Is(err, sql.ErrNoRows) {
		run := ToolRun{ID: id}
		err = s.db.QueryRow(`SELECT conversation_id,member_id,created_at,reread_at,name,status,CASE WHEN ? THEN result ELSE '' END FROM tool_runs WHERE id=?`, includeBody, id).
			Scan(&e.ConversationID, &run.MemberID, &e.CreatedAt, &e.RereadAt, &run.Name, &run.Status, &run.Result)
		// 失败的行动和旧笔记也可以成为反思的来源，照实返回工具名称与状态。
		if err == nil {
			if !toolResultVisibleTo(run, member) {
				return MemoryEvidence{}, fmt.Errorf("这不是本人的记忆记录：%s", id)
			}
			// 展开截图出处时保留网页信息和原图 ID，避免把整张图片的编码复制到记忆正文。
			e.AuthorID, e.Body = run.MemberID, run.contextResult()
			e.Kind = "tool:" + run.Name + ":" + run.Status
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		// 无真人触发的自主工作也有真实来由，但工作计划不能证明已经完成。
		err = s.db.QueryRow(`SELECT coalesce(conversation_id,''),member_id,created_at,CASE WHEN ? THEN instruction || char(10) || '实际状态：' || status || char(10) || result ELSE '' END FROM work WHERE id=? AND member_id=?`, includeBody, id, member).
			Scan(&e.ConversationID, &e.AuthorID, &e.CreatedAt, &e.Body)
		e.Kind = "work"
	}
	if errors.Is(err, sql.ErrNoRows) {
		return MemoryEvidence{}, fmt.Errorf("找不到经历的真实来源：%s", id)
	}
	if err != nil {
		return MemoryEvidence{}, err
	}
	// 成员可跨聊天回忆自己参与过的事，原话按来源聊天当前的参与关系读取。
	if e.ConversationID != "" {
		if _, err := s.accessibleConversation(member, e.ConversationID); err != nil {
			return MemoryEvidence{}, err
		}
	} else if e.AuthorID != member {
		return MemoryEvidence{}, fmt.Errorf("这不是本人的个人记录：%s", id)
	}
	return e, nil
}

// 资料页和 recall 都按这一版保存的顺序展开出处。单条读不到时只留编号和状态，
// 即使所有出处都已失效，成员仍可以读到自己当时写下的正文。
func (s *Store) memoryEvidence(member string, ids []string, includeBodies bool) []MemoryEvidence {
	sources := make([]MemoryEvidence, len(ids))
	for i, id := range ids {
		source, err := s.memorySource(member, id, includeBodies)
		if err != nil {
			source = MemoryEvidence{ID: id, Kind: "unavailable"}
		}
		sources[i] = source
	}
	return sources
}

func (s *Store) readMemory(member, id string, revision *int, includeBodies bool) (any, error) {
	m, err := s.memory(member, id)
	if err != nil {
		return nil, err
	}
	current := m.Revision
	if revision != nil && *revision != current {
		var raw string
		if err := s.db.QueryRow(`SELECT snapshot FROM memory_versions WHERE memory_id=? AND revision=?`, id, *revision).Scan(&raw); err != nil {
			return nil, fmt.Errorf("没有这版经历记录")
		}
		// 只用该版快照。某版未记录涉及的人，也不能从最新版补进去。
		var snapshot Memory
		if err := json.Unmarshal([]byte(raw), &snapshot); err != nil {
			return nil, err
		}
		m = snapshot
	}
	evidence := s.memoryEvidence(member, m.SourceIDs, includeBodies)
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
		previous, err = t.Store.memory(m.ID, args.ID)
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
		// 没有显式列出来源时绑定本次触发的消息或行动。每个修订保存自己的依据。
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
		// 新写入的修订逐条核对实际引用的出处。
		for _, id := range next.SourceIDs {
			if _, err := t.Store.memorySource(m.ID, id, false); err != nil {
				return nil, err
			}
		}
	}
	next.Revision, next.UpdatedAt = previous.Revision+1, now()
	err = t.Store.Guard(c.ID, c.Revision, func(tx *sql.Tx) error {
		if previous.ID != "" {
			var revision int
			if err := tx.QueryRow("SELECT d.revision"+memoryFrom+" WHERE m.id=? AND m.member_id=?", previous.ID, m.ID).Scan(&revision); err != nil {
				return err
			}
			if revision != previous.Revision {
				return fmt.Errorf("经历在保存期间有了新修正，请重新读取后再更新")
			}
			if next.Body == "" {
				_, err := tx.Exec(`DELETE FROM memories WHERE id=?`, next.ID)
				return err // 附表级联删除；聊天原文不因删除笔记而消失。
			}
		}
		_, err := tx.Exec(`INSERT INTO memories(id,member_id,conversation_id,body,updated_at) VALUES(?,?,?,?,?)
			ON CONFLICT(id) DO UPDATE SET conversation_id=excluded.conversation_id,body=excluded.body,updated_at=excluded.updated_at`,
			next.ID, m.ID, next.ConversationID, next.Body, next.UpdatedAt)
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
