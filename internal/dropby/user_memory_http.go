package dropby

import (
	"database/sql"
	"errors"
	"net/http"
	"time"
)

// 个人中心代表真人。成员须从自己的访问入口按消息来源读取，这里的本人视图不会进入聊天状态快照。
func (a *API) userUnderstandingList(w http.ResponseWriter, r *http.Request) {
	items, err := a.engine.Store.UserUnderstandings(r.Context(), "", time.Now())
	if err != nil {
		a.fail(w, err)
		return
	}
	if items == nil {
		items = []UserUnderstanding{}
	}
	respond(w, http.StatusOK, items)
}

func (a *API) userUnderstandingSources(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tx, err := a.engine.Store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		a.fail(w, err)
		return
	}
	defer tx.Rollback()
	asOf := time.Now()
	item, err := loadUserUnderstanding(ctx, tx, r.PathValue("id"))
	if err != nil {
		a.userUnderstandingError(w, err)
		return
	}
	item = userUnderstandingAt(item, asOf)

	// 当前结论、间接依据和聊天原文取自同一次快照。只在本人展开详情时读取，
	// 即使本人分享了结论，成员的阅读工具仍沿其自己的可见范围取证。
	sources := []Message{}
	for _, id := range item.SourceIDs {
		row := tx.QueryRowContext(ctx, `SELECT `+chatMessageColumns+` FROM user_memory_messages m
			LEFT JOIN message_questions q ON q.message_id=m.id WHERE m.id=? AND NOT EXISTS(SELECT 1 FROM user_memory_blocked_sources b WHERE b.message_id=m.id)`, id)
		msg, err := scanChatMessage(row)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		} // 本人已要求这段聊天退出记忆依据。
		if err != nil {
			a.fail(w, err)
			return
		}
		sources = append(sources, msg)
	}
	// 旧页面停留期间，间接依据可能已经改写或撤回。详情引用本次读取中的版本。
	parents := []UserUnderstanding{}
	for _, id := range item.BasedOn {
		parent, err := loadUserUnderstanding(ctx, tx, id)
		if err != nil {
			a.fail(w, err)
			return
		}
		parents = append(parents, userUnderstandingAt(parent, asOf))
	}
	if err := tx.Commit(); err != nil {
		a.fail(w, err)
		return
	}
	respond(w, http.StatusOK, map[string]any{"item": item, "messages": sources, "parents": parents})
}

type userUnderstandingForm struct {
	Revision   int    `json:"revision"`
	Body       string `json:"body"`
	Shared     bool   `json:"shared"`
	TimeScope  string `json:"time_scope"`
	ValidUntil string `json:"valid_until"`
}

func (a *API) addUserUnderstanding(w http.ResponseWriter, r *http.Request) {
	var in userUnderstandingForm
	if !readBody(w, r, &in) {
		return
	}
	item, err := a.engine.Store.AddUserUnderstanding(r.Context(), in.Body, in.Shared, UserUnderstandingTiming{TimeScope: in.TimeScope, ValidUntil: in.ValidUntil})
	if err != nil {
		a.userUnderstandingError(w, err)
		return
	}
	respond(w, http.StatusCreated, item)
}

func (a *API) editUserUnderstanding(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Revision   int     `json:"revision"`
		Body       *string `json:"body"`
		Shared     *bool   `json:"shared"`
		TimeScope  *string `json:"time_scope"`
		ValidUntil *string `json:"valid_until"`
	}
	if !readBody(w, r, &in) {
		return
	}
	ctx, store := r.Context(), a.engine.Store
	current, err := loadUserUnderstanding(ctx, store.db, r.PathValue("id"))
	if err != nil {
		a.userUnderstandingError(w, err)
		return
	}
	// 表单未发送的字段沿用原值，显式提交空期限才清除。写事务会再次核对版本。
	timing := UserUnderstandingTiming{TimeScope: current.TimeScope, ValidUntil: current.ValidUntil}
	if in.Body != nil {
		current.Body = *in.Body
	}
	if in.Shared != nil {
		current.Shared = *in.Shared
	}
	if in.TimeScope != nil {
		timing.TimeScope = *in.TimeScope
	}
	if in.ValidUntil != nil {
		timing.ValidUntil = *in.ValidUntil
	}
	err = store.EditUserUnderstanding(ctx, current.ID, in.Revision, current.Body, current.Shared, timing)
	if err != nil {
		a.userUnderstandingError(w, err)
		return
	}
	respond(w, http.StatusOK, map[string]bool{"saved": true})
}

func (a *API) forgetUserUnderstanding(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Revision int `json:"revision"`
	}
	if !readBody(w, r, &in) {
		return
	}
	if err := a.engine.Store.ForgetUserUnderstanding(r.Context(), r.PathValue("id"), in.Revision); err != nil {
		a.userUnderstandingError(w, err)
		return
	}
	respond(w, http.StatusOK, map[string]bool{"forgotten": true})
}

func (a *API) userUnderstandingError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		respond(w, http.StatusNotFound, map[string]string{"error": "这条理解已移除，请返回查看最新内容。"})
	case errors.Is(err, ErrUserMemoryConflict):
		respond(w, http.StatusConflict, map[string]string{"error": "这条理解已有新版本，请返回查看后再修改。"})
	case errors.Is(err, ErrInvalidUserUnderstanding):
		respond(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	default:
		a.fail(w, err)
	}
}
