package dropby

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"
)

func TestMemberMemoryProfile(t *testing.T) {
	s, room, m := fixture(t)
	msg := userMessage(room, "这是当时的聊天原话")
	if err := s.Publish(msg, room.Revision); err != nil {
		t.Fatal(err)
	}
	stamp := now()
	// 两条旧格式的笔记在同一刻写入。按 ID 打破平手，翻页和搜索都应能找到第二条。
	for _, id := range []string{"note-a", "note-b"} {
		if _, err := s.db.Exec("INSERT INTO memories(id,member_id,conversation_id,body,source_id,updated_at) VALUES(?,?,?,?,?,?)", id, m.ID, room.ID, "散步 "+id, msg.ID, stamp); err != nil {
			t.Fatal(err)
		}
	}
	h := NewHandler(NewEngine(s, nil, testConfig()))
	path := "/api/members/" + m.ID + "/memories"
	get := func(path string) string {
		t.Helper()
		w := preferenceRequest(h, "GET", path, nil)
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	var page struct {
		Entries []Memory
		More    bool
	}
	if err := json.Unmarshal([]byte(get(path+"?limit=1")), &page); err != nil || len(page.Entries) != 1 || page.Entries[0].ID != "note-b" || !page.More {
		t.Fatal(page, err)
	}
	next := get(path + "?before=" + url.QueryEscape(stamp) + "&before_id=note-b")
	if !strings.Contains(next, "note-a") || strings.Contains(next, "note-b") {
		t.Fatal(next)
	}
	if hits := get(path + "?q=note-b"); strings.Contains(hits, "note-a") || !strings.Contains(hits, "note-b") {
		t.Fatal(hits)
	}
	// 已经改过的正文按当前值展示，旧 source_id 也能定位原话。换角色不能用原 ID 读取。
	if _, err := s.db.Exec("UPDATE memories SET body='最新的理解' WHERE id='note-a'"); err != nil {
		t.Fatal(err)
	}
	detail := get(path + "/note-a")
	if !strings.Contains(detail, "最新的理解") || !strings.Contains(detail, msg.Body) {
		t.Fatal(detail)
	}
	if w := preferenceRequest(h, "GET", "/api/members/other/memories/note-a", nil); w.Code != 404 {
		t.Fatal(w.Code)
	}
	if _, err := s.db.Exec("DELETE FROM memories WHERE id='note-a'"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(get(path), "note-a") {
		t.Fatal("已删除的记忆仍出现在资料页")
	}
}
