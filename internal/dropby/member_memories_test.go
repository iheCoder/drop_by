package dropby

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"
)

func TestMemberMemoryProfile(t *testing.T) {
	s, room, people := groupWithMembers(t, 2)
	member, peer := people[0], people[1]
	other, err := s.CreateConversation("临时小组", "group", []string{member.ID, peer.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	walk, err := s.CreateConversation("散步小组", "group", []string{member.ID, peer.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	firstMessage := memoryStoreMessage(t, s, room, "昨天散步时看到了松鼠。", now())
	newMessage := memoryStoreMessage(t, s, room, "今天又走了同一条路。", now())
	groupMessage := memoryStoreMessage(t, s, other, "小组约在河边碰头。", now())
	walkMessage := memoryStoreMessage(t, s, walk, "明天走北岸。", now())
	room, err = s.Conversation(room.ID)
	if err != nil {
		t.Fatal(err)
	}

	e := NewEngine(s, nil, testConfig())
	work := addWork(t, s, room, member, "chat")
	write := func(args memoryWrite) Memory {
		t.Helper()
		raw, err := e.Tools.Execute(t.Context(), room, member, work, toolCall("remember", args))
		var saved struct {
			Status string
			Result struct{ Memory Memory }
		}
		if err != nil || json.Unmarshal([]byte(raw), &saved) != nil || saved.Status != "succeeded" || saved.Result.Memory.ID == "" {
			t.Fatalf("remember 写入失败：%s，%v", raw, err)
		}
		return saved.Result.Memory
	}
	one := write(memoryWrite{Body: "约在河边碰头", SourceIDs: []string{groupMessage.ID}})
	two := write(memoryWrite{Body: "留意路边的松针", SourceIDs: []string{firstMessage.ID}})

	// 两条实际保存的笔记取相同更新时间，确保翻页会用 ID 打破平手。
	stamp := now()
	if _, err := s.db.Exec("UPDATE memories SET updated_at=? WHERE member_id=?", stamp, member.ID); err != nil {
		t.Fatal(err)
	}
	h := NewHandler(e)
	path := "/api/members/" + member.ID + "/memories"
	get := func(path string, dest any) {
		t.Helper()
		w := preferenceRequest(h, http.MethodGet, path, nil)
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), dest) != nil {
			t.Fatalf("读取 %s 失败：%d %s", path, w.Code, w.Body)
		}
	}
	var page struct {
		Entries []Memory
		More    bool
	}
	get(path+"?limit=1", &page)
	if len(page.Entries) != 1 || page.Entries[0].ID != max(one.ID, two.ID) || !page.More {
		t.Fatal(page)
	}
	get(path+"?before="+url.QueryEscape(stamp)+"&before_id="+page.Entries[0].ID, &page)
	if len(page.Entries) != 1 || page.Entries[0].ID != min(one.ID, two.ID) || page.More {
		t.Fatal(page)
	}
	get(path+"?q="+url.QueryEscape("松针"), &page)
	if len(page.Entries) != 1 || page.Entries[0].ID != two.ID {
		t.Fatal(page)
	}

	// 第一版只引用临时小组，第二版按顺序引用三个群。退群后，每版按自己的出处回读。
	revised := write(memoryWrite{ID: one.ID, Revision: &one.Revision, Body: "几次散步都沿河，明天走北岸", SourceIDs: []string{newMessage.ID, groupMessage.ID, walkMessage.ID}})
	type detail struct {
		Memory  Memory
		Sources []MemoryEvidence
	}
	var current detail
	get(path+"/"+one.ID, &current)
	if current.Memory.ID != one.ID || current.Memory.Revision != one.Revision+1 || current.Memory.Body != revised.Body ||
		len(current.Sources) != 3 || current.Sources[0].ID != newMessage.ID || current.Sources[0].Body != newMessage.Body ||
		current.Sources[1].ID != groupMessage.ID || current.Sources[1].Body != groupMessage.Body ||
		current.Sources[2].ID != walkMessage.ID || current.Sources[2].Body != walkMessage.Body {
		t.Fatal(current)
	}
	if w := preferenceRequest(h, http.MethodGet, "/api/members/"+peer.ID+"/memories/"+one.ID, nil); w.Code != http.StatusNotFound {
		t.Fatal(w.Code)
	}

	// 中间一条出处失效，前后两段原话仍可从资料页打开。
	other, err = s.Conversation(other.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.UpdateGroup(other, GroupEdit{Name: other.Name, MemberIDs: []string{peer.ID}, Revision: other.Revision}); err != nil {
		t.Fatal(err)
	}
	var partial detail
	get(path+"/"+one.ID, &partial)
	unavailable := MemoryEvidence{ID: groupMessage.ID, Kind: "unavailable"}
	wantSources := []MemoryEvidence{current.Sources[0], unavailable, current.Sources[2]}
	if partial.Memory.Body != revised.Body || !slices.Equal(partial.Sources, wantSources) {
		t.Fatal(partial)
	}

	// 同一成员从聊天工具打开当前版和第一版。第一版全部出处都已失效，仍要交付当时的正文。
	// 省略展开参数时只隐去可读出处的正文，出处顺序、标识和原作者照常交付。
	for _, tc := range []struct {
		note    Memory
		sources []MemoryEvidence
	}{
		{revised, partial.Sources},
		{one, []MemoryEvidence{unavailable}},
	} {
		for _, expand := range []bool{false, true} {
			args := map[string]any{"id": one.ID}
			historical := tc.note.Revision != revised.Revision
			if historical {
				args["revision"] = tc.note.Revision
			}
			want := slices.Clone(tc.sources)
			if expand {
				args["include_source_bodies"] = true
			} else {
				for i := range want {
					want[i].Body = ""
				}
			}
			raw, err := e.Tools.Execute(t.Context(), room, member, work, toolCall("recall", args))
			var got struct {
				Status string
				Result struct {
					Memory     Memory
					Evidence   []MemoryEvidence
					Historical bool
				}
			}
			if err != nil || json.Unmarshal([]byte(raw), &got) != nil || got.Status != "succeeded" ||
				got.Result.Memory.Body != tc.note.Body || got.Result.Memory.Revision != tc.note.Revision || got.Result.Historical != historical ||
				!slices.Equal(got.Result.Memory.SourceIDs, tc.note.SourceIDs) || !slices.Equal(got.Result.Evidence, want) {
				t.Fatalf("recall 第 %d 版，展开出处 %t：%s，%v", tc.note.Revision, expand, raw, err)
			}
		}
	}
	write(memoryWrite{ID: one.ID, Revision: &revised.Revision})
	get(path, &page)
	if len(page.Entries) != 1 || page.Entries[0].ID != two.ID {
		t.Fatal(page)
	}
	if w := preferenceRequest(h, http.MethodGet, path+"/"+one.ID, nil); w.Code != http.StatusNotFound {
		t.Fatal(w.Code)
	}
}
