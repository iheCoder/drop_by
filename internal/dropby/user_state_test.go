package dropby

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func requestUserState(t *testing.T, h http.Handler, delta *userState) userState {
	t.Helper()
	method := "GET"
	if delta != nil {
		method = "POST"
	}
	w := preferenceRequest(h, method, "/api/user-state", delta)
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

	// 首次打开由服务端确定提醒起点，随后换端、重启都不重置。
	initial := requestUserState(t, h, nil)
	if initial.Since <= 0 || initial.Chats == nil || initial.Artifacts == nil || initial.Notices == nil {
		t.Fatalf("新进度库初始化异常: %+v", initial)
	}
	// 两个群的读序号独立，跨群、重复或迟到的回执都不能污染进度。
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
	got := requestUserState(t, NewHandler(NewEngine(reopened, nil, testConfig())), nil)
	if got.Since != initial.Since || !reflect.DeepEqual(got.Chats, want) {
		t.Fatalf("重启后进度不符: %+v", got)
	}
}

// 模拟进度文件已损坏后重启。只有进度接口应失败，聊天可以照常收发，
// 原文件留给用户恢复。修复后同一个进程要能接收客户端补交的已读记录。
func TestUserStateUnavailable(t *testing.T) {
	s, room, _ := readTestRooms(t)
	dir := filepath.Dir(s.path)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "user-state.sqlite")
	if err := os.WriteFile(path, []byte("损坏的进度库"), 0600); err != nil {
		t.Fatal(err)
	}
	chat, err := OpenStore(dir)
	if err != nil {
		t.Fatalf("进度库损坏阻止了聊天启动: %v", err)
	}
	defer chat.Close()
	h := NewHandler(NewEngine(chat, nil, testConfig()))
	delta := userState{Chats: map[string]int64{room.ID: 3}}
	for _, method := range []string{"GET", "POST"} {
		if w := preferenceRequest(h, method, "/api/user-state", delta); w.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s 不应让客户端误以为已同步: %d %s", method, w.Code, w.Body.String())
		}
	}
	endpoint := "/api/conversations/" + room.ID
	if w := preferenceRequest(h, "POST", endpoint+"/messages", map[string]string{"body": "仍能发送"}); w.Code != http.StatusCreated {
		t.Fatalf("发送失败: %d %s", w.Code, w.Body.String())
	}
	if w := preferenceRequest(h, "GET", endpoint, nil); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), "仍能发送") || !strings.Contains(w.Body.String(), "有新消息") {
		t.Fatalf("未能回读新旧消息: %d %s", w.Code, w.Body.String())
	}

	if data, err := os.ReadFile(path); err != nil || string(data) != "损坏的进度库" {
		t.Fatal("不应清空或覆盖损坏的文件", err)
	}
	if err := os.Rename(path, path+".bad"); err != nil {
		t.Fatal(err)
	}
	requestUserState(t, h, &delta)
	if got := requestUserState(t, h, nil); got.Chats[room.ID] != 3 {
		t.Fatalf("进度库恢复后未能补交: %+v", got)
	}
}

func TestUserStateSlowBrowser(t *testing.T) {
	s, _, _ := readTestRooms(t)
	runReaderBrowser(t, NewEngine(s, nil, testConfig()), "testdata/user-state-slow.js")
}

func TestUserStateBrowser(t *testing.T) {
	s, _, _ := readTestRooms(t)
	runReaderBrowser(t, NewEngine(s, nil, testConfig()), "testdata/user-state-check.js")
}

func TestUserStateArtifactsAndNotices(t *testing.T) {
	s, c, m := fixture(t)
	source := userMessage(c, "这一条回复没有发出来")
	work := Work{ID: "work_failed", ConversationID: c.ID, MemberID: m.ID, Kind: "chat", SourceID: source.ID,
		Status: "failed", Result: "回复失败，保留详情", CreatedAt: now()}
	// 两个版次都在提醒起点后，另一篇作品在此之前，没有显式已读记录。
	err := s.Guard(c.ID, c.Revision, func(tx *sql.Tx) error {
		if err := insertMessage(tx, source); err != nil {
			return err
		}
		if err := insertWork(tx, work); err != nil {
			return err
		}
		// 任务创建时没有结果，模拟执行失败后另行落库的原始原因。
		if _, err := tx.Exec("UPDATE work SET result=? WHERE id=?", work.Result, work.ID); err != nil {
			return err
		}
		for _, a := range []Artifact{
			{ID: "old", Version: 1, CreatedAt: "2020-01-01T00:00:00Z"},
			{ID: "paper", Version: 1, CreatedAt: "2025-01-01T00:00:00Z"},
			{ID: "paper", Version: 2, CreatedAt: "2025-02-01T00:00:00Z"},
		} {
			a.ConversationID, a.MemberID, a.Title, a.Format, a.Content = c.ID, m.ID, "手稿", "markdown", "一段正文"
			if err := insertArtifact(tx, a); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(s, nil, testConfig())
	h := NewHandler(engine)
	// 已有服务从 2024 年开始提醒，第一版已经读过。
	db, err := s.userStateDB()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE reading_start SET since=1704067200000 WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	requestUserState(t, h, &userState{Artifacts: map[string]int64{"paper": 1}})
	runReaderBrowser(t, engine, "testdata/user-state-artifacts.js")
	got := requestUserState(t, h, nil)
	if got.Since != 1704067200000 || got.Artifacts["paper"] != 3 || len(got.Artifacts) != 1 ||
		!reflect.DeepEqual(got.Notices, []string{work.ID}) {
		t.Fatalf("阅读结果未正确持久化: %+v", got)
	}
	// 新装客户端、迟到的旧版、无效标识和重复提示都不应改写已有记录。
	again := requestUserState(t, h, &userState{Since: 1600000000000, Artifacts: map[string]int64{"paper": 1, "old": 9, "unknown": 1}, Notices: []string{work.ID, "missing"}})
	if !reflect.DeepEqual(got, again) {
		t.Fatalf("迟到的旧进度覆盖了已读: %+v", again)
	}
	var status, detail string
	if err := s.db.QueryRow("SELECT status,result FROM work WHERE id=?", work.ID).Scan(&status, &detail); err != nil || status != work.Status || detail != work.Result {
		t.Fatalf("查看提示不应改变原任务: %s %s %v", status, detail, err)
	}
}

// 浏览器真实刷新后进度服务不可用，验证最近确认的进度、旧键、待补交记录和后续批次。
func TestUserStateReloadBrowser(t *testing.T) {
	s, _, _ := readTestRooms(t)
	runReaderBrowser(t, NewEngine(s, nil, testConfig()), "testdata/user-state-reload.js")
}

// 只读备份可以与已读写入重叠。让第二个连接实际持有读事务，单纯打开连接不产生读锁。
func TestUserStateDuringBackup(t *testing.T) {
	s, a, _ := readTestRooms(t)
	h := NewHandler(NewEngine(s, nil, testConfig()))
	requestUserState(t, h, nil)
	reader, err := sql.Open("sqlite", "file:"+filepath.Join(filepath.Dir(s.path), "user-state.sqlite")+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	tx, err := reader.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var before int
	if err := tx.QueryRow("SELECT count(*) FROM chat_reads").Scan(&before); err != nil || before != 0 {
		t.Fatalf("读取备份快照: %d %v", before, err)
	}
	got := requestUserState(t, h, &userState{Chats: map[string]int64{a.ID: 3}})
	if got.Chats[a.ID] != 3 {
		t.Fatalf("备份期间未能推进已读: %+v", got)
	}
	var after int
	if err := tx.QueryRow("SELECT count(*) FROM chat_reads").Scan(&after); err != nil || after != before {
		t.Fatalf("并发写入改变了备份事务的快照: %d %v", after, err)
	}
}
