package dropby

import (
	"database/sql"
	"errors"
	"net/http"
	"time"
)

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

	// 直接和间接依据与当前结论来自同一次读取。
	sources, err := understandingSources(ctx, tx, item)
	if err != nil {
		a.fail(w, err)
		return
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
	TimeScope  string `json:"time_scope"`
	ValidUntil string `json:"valid_until"`
}

func (a *API) addUserUnderstanding(w http.ResponseWriter, r *http.Request) {
	var in userUnderstandingForm
	if !readBody(w, r, &in) {
		return
	}
	item, err := a.engine.Store.AddUserUnderstanding(r.Context(), in.Body, UserUnderstandingTiming{TimeScope: in.TimeScope, ValidUntil: in.ValidUntil})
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
		TimeScope  *string `json:"time_scope"`
		ValidUntil *string `json:"valid_until"`
		Confirm    bool    `json:"confirm"`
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
	if in.TimeScope != nil {
		timing.TimeScope = *in.TimeScope
	}
	if in.ValidUntil != nil {
		timing.ValidUntil = *in.ValidUntil
	}
	err = store.editUserUnderstanding(ctx, current.ID, in.Revision, current.Body, timing, in.Confirm)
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
