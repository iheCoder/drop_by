package dropby

import (
	"encoding/json"
	"net/http"
	"net/url"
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
	firstMessage := memoryStoreMessage(t, s, room, "昨天散步时看到了松鼠。", now())
	newMessage := memoryStoreMessage(t, s, room, "今天又走了同一条路。", now())
	groupMessage := memoryStoreMessage(t, s, other, "小组约在河边碰头。", now())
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
	one := write(memoryWrite{Body: "我们散步时遇见松鼠", SourceIDs: []string{firstMessage.ID}})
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

	// 在成员工具中修改原条目并替换依据，资料详情应读到本版的两段原话。
	revised := write(memoryWrite{ID: one.ID, Revision: &one.Revision, Body: "这两次散步都到了河边", SourceIDs: []string{newMessage.ID, groupMessage.ID}})
	type detail struct {
		Memory  Memory
		Sources []MemoryEvidence
	}
	var current detail
	get(path+"/"+one.ID, &current)
	if current.Memory.ID != one.ID || current.Memory.Revision != one.Revision+1 || current.Memory.Body != revised.Body ||
		len(current.Sources) != 2 || current.Sources[0].ID != newMessage.ID || current.Sources[0].Body != newMessage.Body ||
		current.Sources[1].ID != groupMessage.ID || current.Sources[1].Body != groupMessage.Body {
		t.Fatal(current)
	}
	if w := preferenceRequest(h, http.MethodGet, "/api/members/"+peer.ID+"/memories/"+one.ID, nil); w.Code != http.StatusNotFound {
		t.Fatal(w.Code)
	}

	// 成员退出临时小组后，点开同一条笔记仍能查看正文和另一段可读的原话。
	other, err = s.Conversation(other.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.UpdateGroup(other, GroupEdit{Name: other.Name, MemberIDs: []string{peer.ID}, Revision: other.Revision}); err != nil {
		t.Fatal(err)
	}
	var partial detail
	get(path+"/"+one.ID, &partial)
	if partial.Memory.Body != revised.Body || len(partial.Sources) != 2 || partial.Sources[0].Body != newMessage.Body ||
		partial.Sources[1].ID != groupMessage.ID || partial.Sources[1].Kind != "unavailable" || partial.Sources[1].Body != "" {
		t.Fatal(partial)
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
