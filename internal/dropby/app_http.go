package dropby

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

// 网页请求始终代表本机真人。成员从自己的工具调用进入，网页不能提交一个名字冒充操作者。
func (a *API) artifactApp(w http.ResponseWriter, req *http.Request) {
	var r appRequest
	decoder := json.NewDecoder(req.Body)
	decoder.DisallowUnknownFields()
	if decoder.Decode(&r) != nil || decoder.Decode(new(any)) != io.EOF {
		respond(w, 400, map[string]string{"error": "应用请求格式不正确"})
		return
	}
	r.ID = req.PathValue("id")
	s := a.engine.Store
	if r.Room == "" {
		// 单独打开原始预览链接时仍可回到所属聊天。
		if err := s.db.QueryRow("SELECT coalesce(conversation_id,'') FROM artifacts WHERE id=? AND (?=0 OR version=?) ORDER BY version DESC LIMIT 1", r.ID, r.Version, r.Version).Scan(&r.Room); err != nil {
			respond(w, 404, map[string]string{"error": errAppMissing.Error()})
			return
		}
	}
	profile, err := s.UserProfile()
	if err != nil {
		a.fail(w, err)
		return
	}
	out, err := s.appState(req.Context(), r, appActor{"user", profile.Name})
	if err != nil {
		code := 400
		if errors.Is(err, errAppConflict) || errors.Is(err, errArtifactConflict) {
			code = 409
		}
		if errors.Is(err, errAppMissing) {
			code = 404
		}
		respond(w, code, map[string]string{"error": err.Error()})
		return
	}
	respond(w, 200, out)
}
