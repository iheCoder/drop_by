package dropby

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"drop_by/internal/dropby/tools/work"
)

func (u *toolUse) readWork(args work.ReadArgs) (any, error) {
	t, m := u.box, u.member
	if args.Limit < 0 {
		return nil, fmt.Errorf("读取数量不能为负数")
	}
	c := u.room
	if args.ConversationID != nil {
		var err error
		c, err = u.targetRoom(*args.ConversationID)
		if err != nil {
			return nil, err
		}
	}
	personal := args.ConversationID != nil && *args.ConversationID == ""
	roomID := c.ID
	if personal {
		roomID = ""
	}
	if args.ID != "" {
		w, err := t.Store.ReadWork(roomID, args.ID)
		if err == nil && roomID == "" && w.MemberID != m.ID {
			return nil, fmt.Errorf("这不是你的个人行动")
		}
		return roleWork(w), err
	}
	jobs, err := t.Store.OpenWork(roomID, personal)
	if err != nil {
		return nil, err
	}
	filtered := jobs[:0]
	for _, job := range jobs {
		if (roomID != "" || job.MemberID == m.ID) && (args.MemberID == "" || args.MemberID == job.MemberID) {
			filtered = append(filtered, job)
		}
	}
	if args.Offset < 0 || args.Offset > len(filtered) {
		return nil, fmt.Errorf("读取位置无效")
	}
	limit := args.Limit
	if limit == 0 {
		limit = 20
	}
	end := args.Offset + min(limit, len(filtered)-args.Offset)
	page := filtered[args.Offset:end]
	for i := range page {
		page[i] = roleWork(page[i])
	}
	return map[string]any{"work": page, "next_offset": end, "has_more": end < len(filtered)}, nil
}

// 研究与回访共享材料选择，各自保留原来的时刻语义及入库流程。
func (u *toolUse) schedule(a work.ScheduleArgs) (any, error) {
	if len(a.ContextSources) > 0 {
		selected, err := u.box.Store.selectWorkSources(u.ctx, u.member.ID, u.member.ID, a.ContextSources)
		if err != nil {
			return nil, err
		}
		a.ContextSources = selected
	}
	if a.Kind != "followup" && a.Kind != "exploration" {
		return nil, fmt.Errorf("kind 请选择 followup 或 exploration")
	}
	followup := a.Kind == "followup"
	due, err := a.Due(time.Now(), followup)
	if err != nil {
		return nil, err
	}
	if followup {
		return u.box.Store.ScheduleFollowup(u.room, u.member, u.work, a.Instruction, a.Reason, due, a.ContextSources...)
	}
	return u.box.Schedule(u.ctx, u.room, u.member, u.work, a.Instruction, a.Reason, due, a.ContextSources...)
}

func (u *toolUse) delegate(a work.DelegateArgs) (any, error) {
	if len(a.ContextSources) > 0 {
		selected, err := u.box.Store.selectWorkSources(u.ctx, u.member.ID, a.MemberID, a.ContextSources)
		if err != nil {
			return nil, err
		}
		a.ContextSources = selected
	}
	assigned, err := u.box.Store.delegateWork(u.room, u.member, u.work, a.MemberID, a.Instruction, a.Reason, a.ContextSources, a.Coordinate)
	return map[string]any{"work_id": assigned.ID, "work": assigned}, err
}

func (u *toolUse) closeResponsibility(a work.IDArgs) (any, error) {
	return map[string]string{"responsibility_id": a.ID, "status": "closed"}, u.box.Store.CloseResponsibility(u.room, u.member, u.work, a.ID)
}

func (u *toolUse) cancel(a work.IDArgs) (any, error) {
	return u.box.Store.CancelOwnWork(u.room, u.member, a.ID)
}

func (t *Toolbox) Schedule(ctx context.Context, c Conversation, m Member, source Work, instruction, reason string, due time.Time, materials ...workSourceRef) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if c.ResearchPaused {
		return nil, fmt.Errorf("研究已停止")
	}
	if strings.TrimSpace(instruction) == "" {
		return nil, fmt.Errorf("后台行动需要具体内容")
	}
	w := Work{ID: t.Store.ids.New("work"), ParentID: source.ID, ConversationID: c.ID, MemberID: m.ID, RootID: rootOf(source), Autonomous: autonomousWork(source), Kind: "research", Instruction: instruction, Reason: reason, SourceID: source.SourceID, Status: "pending", DueAt: due.UnixMilli(), CreatedAt: now()}
	w.ContextSources = materials
	err := t.Store.Guard(c.ID, c.Revision, func(tx *sql.Tx) error {
		return insertWork(tx, w)
	})
	return map[string]any{"work_id": w.ID, "due_at": w.DueAt, "status": "pending"}, err
}
