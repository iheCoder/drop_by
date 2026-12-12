package dropby

import (
	"encoding/json"
	"fmt"

	"drop_by/internal/dropby/tools/memory"
)

func (u *toolUse) recall() (any, error) {
	q, err := memory.ParseQuery(u.call.Function.Arguments)
	if err != nil {
		return nil, err
	}
	return u.box.Store.recall(u.ctx, u.member.ID, q)
}

// 受真人托付写入的记忆同步提交回执，重放时沿用原记录。
func (u *toolUse) rememberUser() (any, error) {
	result, err := u.box.Store.rememberUserRequest(u.ctx, u.room, u.member.ID, u.work.SourceID, u.call.Function.Arguments, u.run.ID)
	u.receiptSaved = err == nil
	return result, err
}

func (u *toolUse) remember() (any, error) {
	var args struct {
		memory.Write
		ConversationID string `json:"conversation_id"`
	}
	if err := json.Unmarshal(u.run.Arguments, &args); err != nil {
		return nil, fmt.Errorf("经历参数格式不正确")
	}
	room, err := u.targetRoom(args.ConversationID)
	if err != nil {
		return nil, err
	}
	return u.box.remember(u.ctx, room, u.member, u.work, args.Write)
}
