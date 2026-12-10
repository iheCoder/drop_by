package dropby

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestUserMemoryCorrectDeadlineReopensOnlyDateExpiry(t *testing.T) {
	for _, writer := range []string{"个人中心", "后台整理"} {
		for _, archived := range []bool{false, true} {
			name := writer + "/仅到期"
			if archived {
				name = writer + "/明确结束"
			}
			t.Run(name, func(t *testing.T) {
				s, room, member := fixture(t)
				body := "这次驻场在上海"
				past := time.Now().Add(-24 * time.Hour).UTC().Format(time.RFC3339)
				future := time.Now().AddDate(0, 1, 0).UTC().Format(time.RFC3339)
				source := memoryStoreMessage(t, s, room, body, past)
				memoryStoreApply(t, s, source, UserMemoryChange{Action: "upsert", Kind: "stated", Body: body, SourceIDs: []string{source.ID}, ValidUntil: &past})
				item := memoryStoreRead(t, s, "", now())[body]
				// 后台以前已经碰过这条记录。日期重算要能区分补述旧事和确实结束。
				detail := memoryStoreMessage(t, s, room, "那次驻场在浦东。", now())
				action := "upsert"
				if archived {
					action = "archive"
				}
				memoryStoreApply(t, s, detail, UserMemoryChange{Action: action, ID: item.ID, SourceIDs: []string{detail.ID}})
				item = memoryStoreRead(t, s, "", now())[body]
				before, err := s.recallUnderstandingRows(t.Context(), member.ID, recallRequest{})
				if err != nil || !item.Historical || len(before) != 0 {
					t.Fatal(item, before, err)
				}

				if writer == "个人中心" {
					h := NewHandler(NewEngine(s, nil, testConfig()))
					res := preferenceRequest(h, http.MethodPatch, "/api/profile/understanding/"+item.ID, map[string]any{"revision": item.Revision, "valid_until": future, "shared": true})
					if res.Code != http.StatusOK {
						t.Fatal(res.Body)
					}
				} else {
					correction := memoryStoreMessage(t, s, room, "是同一次驻场，我上次填错了截止日。", now())
					memoryStoreApply(t, s, correction, UserMemoryChange{Action: "upsert", ID: item.ID, ValidUntil: &future, SourceIDs: []string{correction.ID}})
				}
				got := memoryStoreRead(t, s, "", now())[body]
				rows, err := s.recallUnderstandingRows(t.Context(), member.ID, recallRequest{})
				wantRows := 1
				if archived {
					wantRows = 0
				}
				if err != nil || got.ID != item.ID || got.ValidUntil != future || got.Historical != archived ||
					!slices.Contains(got.SourceIDs, source.ID) || len(rows) != wantRows {
					t.Fatal(got, rows, err)
				}
				if !archived && rows[0].ID != item.ID {
					t.Fatal(rows)
				}
			})
		}
	}
}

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
		Action: "upsert", Kind: "stated", Body: "最近喜欢用炭笔画建筑", TimeScope: new("最近"),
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

func TestUserUnderstandingEditingHistoryKeepsEventAndSources(t *testing.T) {
	for _, scenario := range []string{"明确归档", "截止已过"} {
		t.Run(scenario, func(t *testing.T) {
			s, room, actor := fixture(t)
			handler := NewHandler(NewEngine(s, nil, testConfig()))
			const original = "在北景学版画"
			const corrected = "在北京学版画"
			m := memoryStoreMessage(t, s, room, "我在北京学版画", "2020-04-01T00:00:00Z")
			end := "2020-06-01T00:00:00Z"
			add := UserMemoryChange{Action: "upsert", Kind: "stated", Body: original, SourceIDs: []string{m.ID},
				TimeScope: new("春季"), Cues: []string{"北景", "版画"}}
			if scenario == "截止已过" {
				add.ValidUntil = &end
			}
			memoryStoreApply(t, s, m, add)
			item := memoryStoreRead(t, s, "", now())[original]
			if scenario == "明确归档" {
				last := memoryStoreMessage(t, s, room, "春季的课已经结束。", end)
				memoryStoreApply(t, s, last, UserMemoryChange{Action: "archive", ID: item.ID, SourceIDs: []string{last.ID}})
				item = memoryStoreRead(t, s, "", now())[original]
			}

			// 整理者先补述同一次历史经历，再由本人从个人中心改错字。两次
			// 写入都要保留最初的依据时间；只有依然出现在正文的线索可以沿用。
			later := memoryStoreMessage(t, s, room, "当时在胡同里的工作室上课。", "2021-01-01T00:00:00Z")
			memoryStoreApply(t, s, later, UserMemoryChange{Action: "upsert", ID: item.ID, SourceIDs: []string{later.ID}})
			amended := memoryStoreRead(t, s, "", now())[original]
			if !amended.Historical || amended.ObservedAt != item.ObservedAt {
				t.Fatalf("补述旧事变成了新近况：%+v", amended)
			}
			path := "/api/profile/understanding/" + item.ID
			resp := preferenceRequest(handler, http.MethodPatch, path, map[string]any{"revision": amended.Revision, "body": corrected})
			if resp.Code != http.StatusOK {
				t.Fatal(resp.Body)
			}
			fixed := memoryStoreRead(t, s, "", now())[corrected]
			if !fixed.Historical || fixed.ObservedAt != item.ObservedAt || fixed.CorrectedAt == "" ||
				!slices.Equal(fixed.SourceIDs, amended.SourceIDs) || !slices.Equal(fixed.Cues, []string{"版画"}) || fixed.ValidUntil != item.ValidUntil {
				t.Fatalf("订正历史丢失了时间、出处或仍有效的线索：%+v", fixed)
			}
			// 修订历史上的具体日期即便移除旧截止时刻，也不能重新开启旧行程。
			resp = preferenceRequest(handler, http.MethodPatch, path, map[string]any{"revision": fixed.Revision, "time_scope": "当年春季", "valid_until": ""})
			timed := memoryStoreRead(t, s, "", now())[corrected]
			details := preferenceRequest(handler, http.MethodGet, path+"/sources", nil)
			if resp.Code != http.StatusOK || timed.TimeScope != "当年春季" || timed.ValidUntil != "" || !timed.Historical ||
				timed.ObservedAt != item.ObservedAt || !strings.Contains(details.Body.String(), m.Body) {
				t.Fatalf("历史时间修正不完整：%+v, %s", timed, details.Body)
			}
			// 聊天发生在旧事之后、本人本次纠正之前。后台刚补整理它，
			// 不能覆盖这次编辑。后来本人真的重返北京，可以独立建立新近况。
			backfill := memoryStoreMessage(t, s, room, "当时也是一个春天。", "2021-02-01T00:00:00Z")
			memoryStoreApply(t, s, backfill, UserMemoryChange{Action: "upsert", ID: item.ID, Body: original, SourceIDs: []string{backfill.ID}})
			current := memoryStoreMessage(t, s, room, "我现在又回北京学版画了。", now())
			memoryStoreApply(t, s, current, UserMemoryChange{Action: "upsert", Kind: "stated", Body: current.Body, SourceIDs: []string{current.ID}})
			all := memoryStoreRead(t, s, "", now())
			if len(all) != 2 || !all[corrected].Historical || all[corrected].Revision != timed.Revision || all[current.Body].Historical {
				t.Fatalf("旧事和新近况混淆：%+v", all)
			}
			rows, err := s.recallUnderstandingRows(t.Context(), actor.ID, recallRequest{})
			if err != nil || len(rows) != 1 || rows[0].ID != all[current.Body].ID {
				t.Fatalf("成员读到的当前情况不正确：%+v %v", rows, err)
			}
		})
	}
}
