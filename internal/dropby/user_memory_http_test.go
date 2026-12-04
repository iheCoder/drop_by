package dropby

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestUserUnderstandingPersonalCenter(t *testing.T) {
	s, room, person := fixture(t)
	handler := NewHandler(NewEngine(s, nil, testConfig()))
	const path = "/api/profile/understanding"

	// 聊天里形成的理解可以在个人中心展开，证据保留当时的原话、时间及作者。
	source := userMessage(room, "最近喜欢用炭笔画老房子。")
	if err := s.AddUserMessage(source, time.Hour); err != nil {
		t.Fatal(err)
	}
	var seq int64
	if err := s.db.QueryRow("SELECT seq FROM messages WHERE id=?", source.ID).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	snap, err := s.UserMemorySnapshot(t.Context(), room.ID)
	if err != nil {
		t.Fatal(err)
	}
	const reason = "用户主动介绍了近期爱好"
	if err := s.ApplyUserMemory(t.Context(), room.ID, snap, seq, []UserMemoryChange{{
		Action: "upsert", Kind: "stated", Body: "最近喜欢用炭笔画建筑", TimeScope: "最近",
		SourceIDs: []string{source.ID}, Reason: reason,
	}}); err != nil {
		t.Fatal(err)
	}
	list := func() []UserUnderstanding {
		t.Helper()
		resp := preferenceRequest(handler, http.MethodGet, path, nil)
		var got []UserUnderstanding
		if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &got) != nil {
			t.Fatalf("取回个人中心列表失败：%s", resp.Body)
		}
		return got
	}
	items := list()
	if len(items) != 1 {
		t.Fatalf("个人中心未展示聊天中形成的理解：%+v", items)
	}
	entry := items[0]
	resp := preferenceRequest(handler, http.MethodGet, path+"/"+entry.ID+"/sources", nil)
	var details struct {
		Item     UserUnderstanding `json:"item"`
		Messages []Message         `json:"messages"`
	}
	if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &details) != nil ||
		details.Item.Reason != reason || len(details.Messages) != 1 || details.Messages[0].Body != source.Body ||
		details.Messages[0].AuthorID != "user" || details.Messages[0].CreatedAt != source.CreatedAt || details.Messages[0].ConversationID != room.ID {
		t.Fatalf("展开时未拿到原始依据：%s", resp.Body)
	}

	// 从个人中心主动告知和分享，产生一条独立的自述。截止时间过去后，成员仍能读到它的历史状态。
	cutoff := "2022-01-01T00:00:00+08:00"
	resp = preferenceRequest(handler, http.MethodPost, path, map[string]any{"body": "在云南写生", "shared": true, "time_scope": "这次行程", "valid_until": cutoff})
	var added UserUnderstanding
	if resp.Code != http.StatusCreated || json.Unmarshal(resp.Body.Bytes(), &added) != nil || !added.Historical || added.ID == "" {
		t.Fatalf("主动告知后没得到带有效期的条目：%s", resp.Body)
	}
	memberView, err := s.UserUnderstandings(t.Context(), person.ID, time.Now())
	if err != nil || !slices.ContainsFunc(memberView, func(item UserUnderstanding) bool { return item.ID == added.ID && item.Historical }) {
		t.Fatalf("成员没读到已分享的历史情况：%v %+v", err, memberView)
	}
	resp = preferenceRequest(handler, http.MethodGet, "/api/state", nil)
	if resp.Code != http.StatusOK || strings.Contains(resp.Body.String(), added.Body) {
		t.Fatalf("普通聊天状态不应附带真人理解：%s", resp.Body)
	}

	// API 单独撤销分享不能误改正文、有效期或把历史情况重新确认为现状。
	resp = preferenceRequest(handler, http.MethodPatch, path+"/"+added.ID, map[string]any{"revision": added.Revision, "shared": false})
	if resp.Code != http.StatusOK {
		t.Fatal(resp.Body)
	}
	items = list()
	privateIndex := slices.IndexFunc(items, func(item UserUnderstanding) bool { return item.ID == added.ID })
	if privateIndex < 0 || items[privateIndex].Body != added.Body || items[privateIndex].Shared || items[privateIndex].ValidUntil != cutoff ||
		items[privateIndex].ObservedAt != added.ObservedAt || !items[privateIndex].Historical {
		t.Fatalf("只修改分享时清空了原始信息：%+v", items)
	}

	// 两个窗口操作同一条：旧版本的遗忘不能清除刚纠正的正文，用户再打开才能操作最新版本。
	url := path + "/" + entry.ID
	resp = preferenceRequest(handler, http.MethodPatch, url, map[string]any{"revision": entry.Revision, "body": "现在最常用水彩", "shared": false})
	if resp.Code != http.StatusOK {
		t.Fatal(resp.Body)
	}
	resp = preferenceRequest(handler, http.MethodDelete, url, map[string]any{"revision": entry.Revision})
	if resp.Code != http.StatusConflict {
		t.Fatalf("旧版本应收到冲突响应：%d", resp.Code)
	}
	items = list()
	idx := slices.IndexFunc(items, func(item UserUnderstanding) bool { return item.ID == entry.ID })
	if idx < 0 || items[idx].Body != "现在最常用水彩" || len(items[idx].SourceIDs) > 0 || items[idx].ObservedAt == "" {
		t.Fatalf("用户纠正未生效：%+v", items)
	}
	resp = preferenceRequest(handler, http.MethodDelete, url, map[string]any{"revision": items[idx].Revision})
	if resp.Code != http.StatusOK || len(list()) != 1 || list()[0].ID != added.ID {
		t.Fatalf("遗忘影响范围不正确：%s", resp.Body)
	}
	resp = preferenceRequest(handler, http.MethodGet, url+"/sources", nil)
	if resp.Code != http.StatusNotFound {
		t.Fatalf("已遗忘条目的详情仍可打开：%d", resp.Code)
	}
	resp = preferenceRequest(handler, http.MethodPost, path, map[string]any{"body": "   "})
	if resp.Code != http.StatusBadRequest {
		t.Fatalf("主动告知缺少正文应可在表单修正：%d", resp.Code)
	}
}
