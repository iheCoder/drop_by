package dropby

import (
	"database/sql"
	"encoding/json"
	"fmt"

	"drop_by/internal/dropby/tools/browser"
	"drop_by/internal/dropby/tools/records"
)

func (u *toolUse) organize() (any, error) {
	store := u.box.Store
	organized, err := store.organizeContext(u.room, u.member, u.call.Function.Arguments)
	if err != nil || len(organized.NextExplorationMemoryIDs) == 0 {
		return organized, err
	}
	// 选入下次探索的经历与成功回执一起提交。故障恢复只取原回执，不再排入一次。
	err = store.Guard(u.room.ID, u.room.Revision, func(tx *sql.Tx) error {
		for _, id := range organized.NextExplorationMemoryIDs {
			if err := selectExplorationMemory(tx, u.member.ID, id); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`UPDATE tool_runs SET status='succeeded',result=?,reread_at=? WHERE id=?`, asJSON(organized), u.run.RereadAt, u.run.ID)
		return err
	})
	u.receiptSaved = err == nil
	return organized, err
}

func (u *toolUse) readResult(args records.ReadArgs) (any, error) {
	t, m := u.box, u.member
	if args.Length < 0 || args.Limit < 0 {
		return nil, fmt.Errorf("读取数量不能为负数")
	}
	c, err := u.targetRoom(args.ConversationID)
	if err != nil {
		return nil, err
	}
	if args.ID == "" {
		if args.ArgumentsPath != nil || args.ResultPath != nil {
			return nil, fmt.Errorf("读取字段需要工具记录 ID")
		}
		return t.toolIndex(c.ID, m.ID, args.Query, args.Offset, args.Limit)
	}
	run, err := t.Store.readableToolRun(m.ID, args.ID)
	if err != nil {
		return nil, err
	}
	originalArguments := string(run.Arguments)
	// 原结果与入参字段共用字符坐标。按字段读取时只回传该页，
	// 避免把数据库里的完整草稿再附在响应旁边。
	body := run.Result
	page := map[string]any{"tool_run_id": args.ID, "name": run.Name, "created_at": run.CreatedAt}
	// 同伴回读到的是同一份现场，保留最初观察者，避免把回读当成第二次独立访问。
	if run.Name == "browser" && run.MemberID != m.ID {
		page["member_id"] = run.MemberID
	}
	if run.RereadAt != "" {
		page["reread_at"] = run.RereadAt
	}
	if args.ArgumentsPath != nil && args.ResultPath != nil {
		return nil, fmt.Errorf("请指定要读取的入参或结果路径")
	}
	if args.ArgumentsPath != nil {
		body, err = records.FieldText(originalArguments, *args.ArgumentsPath)
		if err != nil {
			return nil, err
		}
		page["arguments_path"] = *args.ArgumentsPath
	} else if args.ResultPath != nil {
		body, err = records.FieldText(body, *args.ResultPath)
		if err != nil {
			return nil, err
		}
		page["result_path"] = *args.ResultPath
	} else {
		page["arguments"] = json.RawMessage(originalArguments)
		if run.Name == "browser" {
			summary, image := browser.Original(args.ID, json.RawMessage(body))
			if image {
				page["browser_image_id"] = args.ID
				body = string(summary)
			}
		}
	}
	return args.Page(body, page)
}

// 读取历史与选择观察基准沿用同一来源范围，同群成员可以复用原件。
func (s *Store) readableToolRun(member, id string) (ToolRun, error) {
	var run ToolRun
	var arguments string
	err := s.db.QueryRow(`SELECT member_id,name,result,arguments,created_at,reread_at FROM tool_runs WHERE id=? AND ((conversation_id='' AND member_id=?) OR conversation_id IN (SELECT conversation_id FROM participants WHERE member_id=?))`, id, member, member).Scan(&run.MemberID, &run.Name, &run.Result, &arguments, &run.CreatedAt, &run.RereadAt)
	if err != nil || !toolResultVisibleTo(run, member) {
		return ToolRun{}, fmt.Errorf("当前聊天没有这条可读取的行动记录")
	}
	run.ID, run.Arguments = id, json.RawMessage(arguments)
	return run, nil
}
