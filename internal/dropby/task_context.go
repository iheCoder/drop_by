package dropby

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
)

// 工作只存原件的地址。作品在安排时选定版本，过一天再打开仍是当时那份表。
type workSourceRef struct {
	ID      string `json:"id"`
	Version int    `json:"version,omitempty"`
}

type workMaterial struct {
	workSourceRef
	Kind     string `json:"type"`
	Room     string `json:"conversation_id"`
	Author   string `json:"author_id,omitempty"`
	Title    string `json:"title,omitempty"`
	Status   string `json:"status,omitempty"`
	Preview  string `json:"preview,omitempty"`
	ReadWith string `json:"read_with,omitempty"`
}

// 有房间的工作是其参与者可读的记录；没有房间的工作只属于执行者。
func (s *Store) visibleWork(ctx context.Context, member, id string) (Work, error) {
	return scanWork(s.db.QueryRowContext(ctx, `SELECT `+workColumns+` FROM work WHERE id=? AND
		((conversation_id IS NULL AND member_id=?) OR conversation_id IN
		(SELECT conversation_id FROM participants WHERE member_id=?))`, id, member, member))
}

func (s *Store) workMaterial(ctx context.Context, member string, ref workSourceRef) (workMaterial, error) {
	item := workMaterial{workSourceRef: ref}
	if ref.ID == "" || ref.Version < 0 {
		return item, fmt.Errorf("请提供真实记录 ID 和有效的作品版本")
	}
	if ref.Version == 0 {
		w, err := s.visibleWork(ctx, member, ref.ID)
		if err == nil {
			w = roleWork(w)
			item.Kind, item.Room, item.Author, item.Status = "work", w.ConversationID, w.MemberID, w.Status
			item.Title, item.Preview, item.ReadWith = w.Instruction, clip(w.Result, recallPreviewChars), "read_work"
			return item, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return item, err
		}
		run := ToolRun{ID: ref.ID}
		err = s.db.QueryRowContext(ctx, `SELECT name,member_id,conversation_id,status,result FROM tool_runs WHERE id=? AND
			((conversation_id='' AND member_id=?) OR conversation_id IN (SELECT conversation_id FROM participants WHERE member_id=?))`,
			ref.ID, member, member).Scan(&run.Name, &run.MemberID, &run.ConversationID, &run.Status, &run.Result)
		if err == nil {
			if !toolResultVisibleTo(run, member) {
				return item, sql.ErrNoRows
			}
			item.Kind, item.Room, item.Author, item.Status = "tool", run.ConversationID, run.MemberID, run.Status
			item.Title, item.Preview, item.ReadWith = run.Name, clip(sharedToolResult(run.contextResult()), recallPreviewChars), "read_tool_result"
			return item, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return item, err
		}
	}
	// 沿用 recall 对聊天和作品各个版本的真实可见范围。预览和可回读的原件分开。
	rows, err := s.recallRows(ctx, member, recallRequest{ID: ref.ID, Version: ref.Version, Types: []string{"message", "artifact"}})
	if err != nil {
		return item, err
	}
	if len(rows) == 0 {
		return item, sql.ErrNoRows
	}
	r := rows[0]
	item.Kind, item.Room, item.Author, item.Version = r.Kind, r.Room, r.Author, r.Version
	item.Title, item.Preview, item.ReadWith = r.Title, r.body, "recall"
	return item, nil
}

func (s *Store) selectWorkSources(ctx context.Context, from, to string, refs []workSourceRef) ([]workSourceRef, error) {
	chosen := make([]workSourceRef, 0, len(refs))
	for _, ref := range refs {
		item, err := s.workMaterial(ctx, from, ref)
		if err == nil && from != to {
			// 引用不会改变原件的归属。按安排人看到的同一版，核对接手人能否打开。
			_, err = s.workMaterial(ctx, to, item.workSourceRef)
		}
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("找不到双方可打开的这份委托材料：%s", ref.ID)
		}
		if err != nil {
			return nil, err
		}
		if !slices.Contains(chosen, item.workSourceRef) {
			chosen = append(chosen, item.workSourceRef)
		}
	}
	return chosen, nil
}
