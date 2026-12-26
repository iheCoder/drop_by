package dropby

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func requestUserState(t *testing.T, h http.Handler, delta *userState) userState {
	t.Helper()
	method, body := "GET", ""
	if delta != nil {
		method, body = "POST", asJSON(delta)
	}
	r := httptest.NewRequest(method, "http://localhost/api/user-state", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var result userState
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil {
		t.Fatalf("读取用户进度: %d %s", w.Code, w.Body.String())
	}
	return result
}

// 两个页面各读一个群。序号由整张消息表分配，故意交错两个群的消息。
func readTestRooms(t *testing.T) (*Store, Conversation, Conversation) {
	t.Helper()
	s, a, member := fixture(t)
	b, err := s.CreateConversation("另一个群", "group", []string{member.ID}, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, room := range []Conversation{a, b, a} {
		m := Message{ID: newID("msg"), ConversationID: room.ID, AuthorID: member.ID, Body: "有新消息", CreatedAt: now()}
		if err := s.Publish(m, room.Revision); err != nil {
			t.Fatal(err)
		}
	}
	return s, a, b
}

func TestUserStateChat(t *testing.T) {
	s, a, b := readTestRooms(t)
	engine := NewEngine(s, nil, testConfig())
	h := NewHandler(engine)
	chat, stopChat := engine.Hub.Subscribe()
	defer stopChat()
	ui, stopUI := engine.Hub.subscribe(engine.Hub.userState)
	defer stopUI()

	// 旧页面把甲群报为 1，乙群的旧 ID 和错误的跨群序号不能被当成真实进度。
	for _, delta := range []map[string]int64{
		{a.ID: 3, "old": 1, b.ID: 3}, {b.ID: 2}, {a.ID: 1}, {a.ID: 3}, {a.ID: 999},
	} {
		requestUserState(t, h, &userState{Chats: delta})
	}
	want := map[string]int64{a.ID: 3, b.ID: 2}
	if got := requestUserState(t, h, nil).Chats; !reflect.DeepEqual(got, want) {
		t.Fatalf("会话进度被覆盖: %v", got)
	}
	if len(ui) != 2 || len(chat) != 0 {
		t.Fatalf("只有实际推进才通知界面，不应触发群聊调度: UI=%d chat=%d", len(ui), len(chat))
	}
	// 从成员实际使用的只读连接核对。业务库不应增加可查的进度表。
	if _, err := s.queryRecallSQL(t.Context(), "SELECT * FROM chat_reads"); err == nil || !strings.Contains(err.Error(), "no such table") {
		t.Fatalf("用户进度库未隔离: %v", err)
	}
	dir := filepath.Dir(s.path)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	got, err := reopened.readUserState()
	if err != nil || !reflect.DeepEqual(got.Chats, want) {
		t.Fatalf("重启后进度不符: %v %v", got, err)
	}
}

func TestUserStateBrowser(t *testing.T) {
	s, _, _ := readTestRooms(t)
	runReaderBrowser(t, NewEngine(s, nil, testConfig()), "testdata/user-state-check.js")
}
