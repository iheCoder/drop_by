package dropby

import (
	"drop_by/internal/dropby/tools/memory"
)

func (u *toolUse) recall() (any, error) {
	q, err := memory.ParseQuery(u.call.Function.Arguments)
	if err != nil {
		return nil, err
	}
	return u.box.Store.recall(u.ctx, u.member.ID, q)
}

// 和记忆变更一起写入回执，中断重放不重复应用。
func (u *toolUse) remember() (any, error) {
	result, err := u.box.Store.rememberUserRequest(u.ctx, u.room, u.member.ID, u.work.ID, u.call.Function.Arguments, u.run.ID)
	u.receiptSaved = err == nil
	return result, err
}
