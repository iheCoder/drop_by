package dropby

import (
	"context"
	"fmt"
)

// 先由各来源解析真实版本和依据。分段只作用于选中的原文，保留消息附件、表情和修订信息。
func (s *Store) openRecall(ctx context.Context, member string, r recallRecord, plan recallPlan) (any, error) {
	q := plan.q
	page := map[string]any{}
	read := func(text string) (string, error) { return readRecallText(text, q.Offset, q.Length, page) }
	var err error
	// 普通打开保留各记录原有的完整回执。明确选字段、查找或分段时，仅交付所选内容和来源信息。
	if q.Path != "" || plan.re != nil || q.Structure || len(q.Ranges) > 0 {
		page["type"], page["id"] = r.Kind, r.ID
		if r.Version > 0 {
			page["version"] = r.Version
		}
		if r.Evidence != "" {
			page["save_run_id"] = r.Evidence
		}
		if r.Status != "" {
			page["status"] = r.Status
		}
		if r.Kind == "memory" {
			raw, e := s.openRecallMemory(ctx, member, r, q)
			if e != nil {
				return nil, e
			}
			data := raw.(map[string]any)
			m := data["memory"].(Memory)
			r.body = m.Body
			page["revision"] = m.Revision
			if q.SourceBodies {
				page["evidence"] = data["evidence"]
			}
		}
		if r.Context != nil {
			// 保留用户了解的版本和来源标记，续接窗口才能处理真人撤回。
			u := *r.Context
			u.Reason, u.TimeScope = "", ""
			page[recallContextKind] = u
			if q.SourceBodies {
				raw, e := s.recallUnderstandingSources(ctx, member, u)
				if e != nil {
					return nil, e
				}
				page["messages"] = raw
			}
		}
		all := r.fields()
		fields, e := selectRecallFields(all, q.Path)
		if e != nil {
			return nil, e
		}
		err = plan.open(fields, all[0], page)
	} else {
		switch r.Kind {
		case recallContextKind:
			return s.openRecallUnderstanding(ctx, member, r, q)
		case "memory":
			raw, e := s.openRecallMemory(ctx, member, r, q)
			if e != nil {
				return nil, e
			}
			page = raw.(map[string]any)
			m := page["memory"].(Memory)
			m.Body, err = read(m.Body)
			page["memory"] = m
		case "message":
			raw, e := s.readMessageForRecall(r.Room, r.ID, q.Offset, q.Length, dreamingRecall(ctx, member))
			if e != nil {
				return nil, e
			}
			page = raw.(map[string]any)
		case "work":
			var w Work
			var e error
			if dreamingRecall(ctx, member) {
				w, e = scanWork(s.db.QueryRowContext(ctx, "SELECT "+workColumns+" FROM work WHERE id=?", r.ID))
			} else {
				w, e = s.visibleWork(ctx, member, r.ID)
			}
			if e != nil {
				return nil, e
			}
			// 自动带入的工作视图仍走 roleWork。主动回看保留原状态，失败说明不作为已完成的成果。
			w.FirstSpeakers = nil
			w.Attempts = 0
			w.Result, err = read(w.Result)
			if (w.Status == "failed" || w.Status == "waiting_budget") && w.Result != "" {
				page["error"] = w.Result
				w.Result = ""
			}
			page["work"] = w
		case "whiteboard":
			b := boardView{ID: r.ID, Room: r.Room, Title: r.Title, Phase: r.Phase, Status: r.Status, boardRevision: boardRevision{Version: r.Version, Editor: r.Author, Updated: r.Date}}
			b.Content, err = read(r.body)
			page["whiteboard"] = b
		case "artifact":
			var a Artifact
			err = s.db.QueryRowContext(ctx, `SELECT id,coalesce(conversation_id,''),member_id,title,content,version,source_id,created_at,format FROM artifacts WHERE id=? AND version=?`, r.ID, r.Version).Scan(&a.ID, &a.ConversationID, &a.MemberID, &a.Title, &a.Content, &a.Version, &a.SourceID, &a.CreatedAt, &a.Format)
			if err != nil {
				return nil, err
			}
			a.Content, err = read(a.Content)
			page["artifact"], page["save_run_id"] = a, r.Evidence
		default:
			return nil, fmt.Errorf("未知记录类型 %q", r.Kind)
		}
	}
	if err != nil {
		return nil, err
	}
	if r.WorkID != "" {
		page["work_id"] = r.WorkID
	}
	if q.History {
		// 目录沿用同一来源的分享范围。指定一个旧版不应把其他可读版本从目录里过滤掉。
		versions, e := s.recallRows(ctx, member, recallRequest{ID: r.ID, Types: []string{r.Kind}, Room: q.Room})
		if e != nil {
			return nil, e
		}
		history := []map[string]any{}
		for _, v := range versions {
			item := map[string]any{"version": v.Version}
			if r.Kind == "whiteboard" {
				item["editor_id"], item["updated_at"] = v.Author, v.Date
			} else {
				item["author_id"], item["created_at"], item["save_run_id"] = v.Author, v.Date, v.Evidence
			}
			history = append(history, item)
		}
		page["history"] = history
	}
	return page, nil
}

// 成员经历按保存者和指定修订读取。后台展开其中的聊天出处时，使用与直接查消息
// 相同的记忆摘录，避免经由个人笔记再次带入已撤出的原话。
func (s *Store) openRecallMemory(ctx context.Context, member string, r recallRecord, q recallRequest) (any, error) {
	if !dreamingRecall(ctx, member) {
		return s.readMemory(member, r.ID, q.Revision, q.SourceBodies)
	}
	raw, err := s.readMemory(r.Author, r.ID, q.Revision, q.SourceBodies)
	if err != nil || !q.SourceBodies {
		return raw, err
	}
	data := raw.(map[string]any)
	sources := data["evidence"].([]MemoryEvidence)
	msgs, err := s.userMemoryMessages(ctx, "m.id IN (SELECT value FROM json_each(?))", asJSON(data["memory"].(Memory).SourceIDs))
	if err != nil {
		return nil, err
	}
	bodies := map[string]string{}
	for _, m := range msgs {
		bodies[m.ID] = m.Text
	}
	for i, e := range sources {
		if e.Kind != "message" {
			continue
		}
		body, ok := bodies[e.ID]
		if !ok {
			sources[i] = MemoryEvidence{ID: e.ID, Kind: "unavailable"}
			continue
		}
		sources[i].Body = body
	}
	return data, nil
}
