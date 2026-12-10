package dropby

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// 从真实成员工具写入，先看个人中心再启动后台。同一句已经用于地点，仍可支持另一个爱好。
func TestUserMemoryExplicitRequestThenDreaming(t *testing.T) {
	s, room, member := fixture(t)
	ctx := t.Context()
	m := memoryStoreMessage(t, s, room, "请记住，接下来三个月我在上海。顺便说一句，最近每周都在练陶艺。", now())
	w := addWork(t, s, room, member, "chat")
	w.SourceID = m.ID
	end := time.Now().AddDate(0, 3, 0).Format(time.RFC3339)
	call := toolCall("remember", map[string]any{"scope": "user", "body": "接下来三个月在上海", "time_scope": "接下来三个月", "valid_until": end})
	e := NewEngine(s, nil, testConfig())
	raw, err := e.Tools.Execute(ctx, room, member, w, call)
	if err != nil {
		t.Fatal(err)
	}
	var saved struct {
		Status string
		Result struct {
			ID       string
			Revision int
		}
	}
	if err = json.Unmarshal([]byte(raw), &saved); err != nil || saved.Status != "succeeded" || saved.Result.ID == "" {
		t.Fatal(raw, err)
	}
	path := "/api/profile/understanding/" + saved.Result.ID + "/sources"
	page := preferenceRequest(NewHandler(e), http.MethodGet, path, nil)
	if page.Code != 200 || !strings.Contains(page.Body.String(), m.Body) || !strings.Contains(page.Body.String(), end) {
		t.Fatal(page.Body)
	}
	before, err := s.UserMemorySnapshot(ctx, room.ID)
	if err != nil || before.Cursor != 0 || len(before.Entries) != 1 || before.Entries[0].RequestedIn != m.ID {
		t.Fatal(before, err)
	}
	var notes int
	if err = s.db.QueryRow("SELECT count(*) FROM memories").Scan(&notes); err != nil || notes != 0 {
		t.Fatal("关于我的告知意外同时写成成员经历", notes, err)
	}
	// 新引擎重放相同调用，只交付既有回执，不重新保存或改变日期。
	e = NewEngine(s, modelFunc(func(_ context.Context, messages []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		var in userMemoryReviewInput
		if err := json.Unmarshal([]byte(messages[1].Content), &in); err != nil {
			t.Fatal(err)
		}
		if len(in.New) != 1 || in.New[0].Text != m.Body || len(in.Entries) != 0 || len(in.Index) != 1 ||
			in.Index[0].RequestedIn != in.New[0].ID || in.Index[0].ID != saved.Result.ID || in.Index[0].ValidUntil != end {
			t.Fatal(in)
		}
		return jsonReply(map[string]any{"changes": []UserMemoryChange{{Action: "upsert", Kind: "stated", Body: "最近每周练陶艺", SourceIDs: []string{m.ID}}}}), nil
	}), testConfig())
	if replay, err := e.Tools.Execute(ctx, room, member, w, call); err != nil || replay != raw {
		t.Fatal(replay, err)
	}
	if ok, err := e.reviewUserMemory(ctx, room.ID); !ok || err != nil {
		t.Fatal(ok, err)
	}
	after, err := s.UserMemorySnapshot(ctx, room.ID)
	if err != nil || after.Cursor != m.Seq || len(after.Entries) != 2 || understandingIndex(after.Entries)[saved.Result.ID].Revision != saved.Result.Revision {
		t.Fatal(after, err)
	}
	other, err := s.CreateConversation("另一间聊天", "group", []string{member.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	read, err := e.Tools.Execute(ctx, other, member, addWork(t, s, other, member, "chat"), toolCall("recall", map[string]any{"id": saved.Result.ID, "include_source_bodies": true}))
	if err != nil || !strings.Contains(read, m.Body) || !strings.Contains(read, end) {
		t.Fatal(read, err)
	}

	// 聊天订正沿用同一条，保留旧原话和新告知。后来重放第一次写入也不能覆盖订正。
	update := memoryStoreMessage(t, s, room, "更正，实际只待两周，请帮我记一下。", now())
	room, err = s.Conversation(room.ID)
	if err != nil {
		t.Fatal(err)
	}
	nextWork := addWork(t, s, room, member, "chat")
	nextWork.SourceID = update.ID
	edit := toolCall("remember", map[string]any{"scope": "user", "id": saved.Result.ID, "revision": saved.Result.Revision, "source_ids": []string{update.ID}, "body": "这次只在上海两周", "time_scope": "两周", "valid_until": time.Now().AddDate(0, 0, 14).Format(time.RFC3339)})
	change, err := e.Tools.Execute(ctx, room, member, nextWork, edit)
	if err != nil || !strings.Contains(change, `"status":"succeeded"`) {
		t.Fatal(change, err)
	}
	resumed, err := e.resumeReceipts([]ChatMessage{{Role: "assistant", ToolCalls: []ToolCall{call}}}, w, member)
	if err != nil || len(resumed) != 2 || !strings.Contains(resumed[1].Content, saved.Result.ID) {
		t.Fatal(resumed, err)
	}
	current, err := loadUserUnderstanding(ctx, s.db, saved.Result.ID)
	if err != nil || current.RequestedIn != update.ID || current.Body != "这次只在上海两周" || !slices.Equal(current.SourceIDs, []string{m.ID, update.ID}) {
		t.Fatal(current, err)
	}
}

// 没有改动的整理结果只推进本房间游标。另一个窗口添加个人记忆无需重新推理。
func TestUserMemoryEmptyBatchIgnoresUnrelatedEdit(t *testing.T) {
	s, room, _ := fixture(t)
	m := memoryStoreMessage(t, s, room, "帮我把这行加粗。", now())
	snap, err := s.UserMemorySnapshot(t.Context(), room.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.AddUserUnderstanding(t.Context(), "周末游泳", false); err != nil {
		t.Fatal(err)
	}
	if err = s.ApplyUserMemory(t.Context(), room.ID, snap, m.Seq, nil); err != nil {
		t.Fatal(err)
	}
	if err = s.ApplyUserMemory(t.Context(), room.ID, snap, m.Seq, nil); !errors.Is(err, ErrUserMemoryConflict) {
		t.Fatal("同一段消息不可重复提交", err)
	}
}

// 已经有档案的旧数据库升级后沿用正文、游标和版本，只从零开始记录以后的撤回。
func TestUserMemoryUpgradeKeepsOldEntriesAndProgress(t *testing.T) {
	s, room, _ := fixture(t)
	ctx := t.Context()
	m := memoryStoreMessage(t, s, room, "周末在练画水彩。", now())
	memoryStoreApply(t, s, m, UserMemoryChange{Action: "upsert", Kind: "stated", Body: "周末练水彩", SourceIDs: []string{m.ID}})
	before, err := s.UserMemorySnapshot(ctx, room.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec("ALTER TABLE user_memory_epoch DROP COLUMN withdrawals"); err != nil {
		t.Fatal(err)
	}
	if err = s.initUserUnderstanding(); err != nil {
		t.Fatal(err)
	}
	after, err := s.UserMemorySnapshot(ctx, room.ID)
	var count int
	if err != nil || after.Cursor != before.Cursor || after.Epoch != before.Epoch || len(after.Entries) != 1 || after.Entries[0].ID != before.Entries[0].ID || after.Entries[0].Body != "周末练水彩" {
		t.Fatal(after, err)
	}
	if err = s.db.QueryRow("SELECT withdrawals FROM user_memory_epoch").Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
}

// 只遗忘被点选的判断。另一结论仍在原有可见范围，并能从详情打开保留下来的原话。
func TestUserMemoryForgetOnlySelectedUnderstanding(t *testing.T) {
	s, room, member := fixture(t)
	m := memoryStoreMessage(t, s, room, "这次短篇的两段结尾重复了。", now())
	memoryStoreApply(t, s, m, UserMemoryChange{Action: "upsert", LocalID: "local", Kind: "stated", Body: "指出这次的两处重复", SourceIDs: []string{m.ID}},
		UserMemoryChange{Action: "upsert", Body: "这次想压缩重复结尾", Kind: "inferred", BasedOn: []string{"local"}})
	items := memoryStoreRead(t, s, "", now())
	base := items["指出这次的两处重复"]
	if err := s.ForgetUserUnderstanding(t.Context(), base.ID, base.Revision); err != nil {
		t.Fatal(err)
	}
	kept := memoryStoreRead(t, s, member.ID, now())["这次想压缩重复结尾"]
	if kept.ID != items[kept.Body].ID || kept.ID == "" || len(kept.BasedOn) != 0 || !slices.Contains(kept.SourceIDs, m.ID) {
		t.Fatal(kept)
	}
	// 另一种指令明确指定整段原话，只有此时才停止向记忆工具交付这段出处。
	f := memoryStoreMessage(t, s, room, "那句话以后不要再作为依据。", now())
	memoryStoreApply(t, s, f, UserMemoryChange{Action: "forget", SourceIDs: []string{m.ID}, ForgetRequestID: f.ID, ForgetRequestQuote: f.Body})
	expected := preferenceRequest(NewHandler(NewEngine(s, nil, testConfig())), http.MethodGet, "/api/profile/understanding/"+kept.ID+"/sources", nil)
	if expected.Code != 200 || strings.Contains(expected.Body.String(), m.Body) {
		t.Fatal(expected.Body)
	}
}
