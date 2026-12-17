package dropby

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"drop_by/internal/dropby/tools/whiteboard"
	"drop_by/internal/dropby/tools/work"
)

// 工作只存原件的地址。作品在安排时选定版本，过一天再打开仍是当时那份表。
type workSourceRef = work.Source

type workMaterial struct {
	workSourceRef
	Kind     string `json:"type"`
	Room     string `json:"conversation_id"`
	Author   string `json:"author_id,omitempty"`
	Title    string `json:"title,omitempty"`
	Phase    string `json:"phase,omitempty"`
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
		return item, fmt.Errorf("请提供真实记录 ID 和有效的版本")
	}
	// 白板按开工时的成员资格和版本读取，完结或暂停的板也能作为材料。
	// 这里只交付出处与进度，避免把现场中已有的整篇白板再放进工作说明。
	if strings.HasPrefix(ref.ID, "board_") {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return item, err
		}
		defer tx.Rollback()
		boards, err := boardViews(tx, member, "", whiteboard.Args{Action: "read", ID: ref.ID, Version: ref.Version}, false)
		if err != nil {
			return item, err
		}
		if len(boards) == 0 {
			return item, sql.ErrNoRows
		}
		b := boards[0]
		item.Kind, item.Room, item.Author, item.Version = "whiteboard", b.Room, b.Editor, b.Version
		item.Title, item.Phase, item.Status, item.ReadWith = b.Title, b.Phase, b.Status, "whiteboard"
		return item, nil
	}
	if ref.Version == 0 {
		w, err := s.visibleWork(ctx, member, ref.ID)
		if err == nil {
			w = roleWork(w)
			item.Kind, item.Room, item.Author, item.Status = "work", w.ConversationID, w.MemberID, w.Status
			item.Title, item.Preview, item.ReadWith = w.Instruction, clip(w.Result, recallPreviewChars), "recall"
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

func (s *Store) selectWorkSources(ctx context.Context, member string, refs []workSourceRef) ([]workSourceRef, error) {
	chosen := make([]workSourceRef, 0, len(refs))
	for _, ref := range refs {
		item, err := s.workMaterial(ctx, member, ref)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("找不到可打开的工作材料：%s", ref.ID)
		}
		if err != nil {
			return nil, err
		}
		// 作品默认锁定安排时的版本。白板没指定版本时保留这个选择，
		// 让开工时看到期间发生的交接，也允许同时引用一份指定的旧版。
		if item.Kind != "whiteboard" {
			ref = item.workSourceRef
		}
		if !slices.Contains(chosen, ref) {
			chosen = append(chosen, ref)
		}
	}
	return chosen, nil
}
