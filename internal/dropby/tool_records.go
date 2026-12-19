package dropby

import "database/sql"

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
