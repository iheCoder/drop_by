package dropby

import (
	"database/sql"
	"encoding/json"
	"fmt"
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

// 读取历史与选择观察基准沿用同一来源范围，同群成员可以复用原件。
// 跨聊天分享的生成图按作者或实际分享到的聊天判定，不限于原生成会话。
func (s *Store) readableToolRun(member, id string) (ToolRun, error) {
	var run ToolRun
	var arguments string
	err := s.db.QueryRow(`SELECT member_id,name,result,arguments,created_at,reread_at FROM tool_runs t
		WHERE t.id=? AND (
			(t.name<>'generate_image' AND ((t.conversation_id='' AND t.member_id=?) OR t.conversation_id IN (SELECT conversation_id FROM participants WHERE member_id=?)))
			OR (t.name='generate_image' AND `+generatedImageRunVisibleSQL+`)
		)`, id, member, member, member, member).Scan(&run.MemberID, &run.Name, &run.Result, &arguments, &run.CreatedAt, &run.RereadAt)
	if err != nil || !toolResultVisibleTo(run, member) {
		return ToolRun{}, fmt.Errorf("当前聊天没有这条可读取的行动记录")
	}
	run.ID, run.Arguments = id, json.RawMessage(arguments)
	return run, nil
}
