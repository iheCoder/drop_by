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

func rememberCall(changes ...UserMemoryChange) ToolCall {
	return toolCall("remember", map[string]any{"changes": changes})
}

// 从真实成员工具写入，先看个人中心再启动后台。同一句已经用于地点，仍可支持另一个爱好。
func TestUserMemoryExplicitRequestThenDreaming(t *testing.T) {
	s, room, member := fixture(t)
	ctx := t.Context()
	relay := Message{ID: newID("msg"), ConversationID: room.ID, AuthorID: member.ID, CreatedAt: now(), Body: "我听说你接下来会在上海。"}
	if err := s.Publish(relay, room.Revision); err != nil {
		t.Fatal(err)
	}
	m := memoryStoreMessage(t, s, room, "请记住，接下来三个月我在上海。顺便说一句，最近每周都在练陶艺。", now())
	w := latestChatWork(t, s, room.ID)
	end := time.Now().AddDate(0, 3, 0).Format(time.RFC3339)
	call := rememberCall(UserMemoryChange{Action: "upsert", Body: "接下来三个月在上海", Kind: "requested", SourceIDs: []string{relay.ID, m.ID}, ValidUntil: &end})
	e := NewEngine(s, nil, testConfig())
	// 依据按实际语境排列，首项可以是引出本人要求的成员消息。
	raw, err := e.Tools.Execute(ctx, room, member, w, call)
	if err != nil {
		t.Fatal(err)
	}
	var receipt struct {
		Status string
		Result struct{ Changes []memoryReceiptItem }
	}
	if err = json.Unmarshal([]byte(raw), &receipt); err != nil || receipt.Status != "succeeded" || len(receipt.Result.Changes) != 1 || receipt.Result.Changes[0].Kind != "requested" {
		t.Fatal(raw, err)
	}
	saved := receipt.Result.Changes[0]
	path := "/api/profile/understanding/" + saved.ID + "/sources"
	page := preferenceRequest(NewHandler(e), http.MethodGet, path, nil)
	if page.Code != 200 || !strings.Contains(page.Body.String(), m.Body) || !strings.Contains(page.Body.String(), end) {
		t.Fatal(page.Body)
	}
	before, err := s.UserMemorySnapshot(ctx)
	if err != nil || before.Cursors[room.ID] != 0 || len(before.Entries) != 1 || before.Entries[0].Kind != "requested" ||
		before.Entries[0].ObservedAt != m.CreatedAt || !slices.Equal(before.Entries[0].SourceIDs, []string{relay.ID, m.ID}) {
		t.Fatal(before, err)
	}
	var notes int
	if err = s.db.QueryRow("SELECT count(*) FROM memories").Scan(&notes); err != nil || notes != 0 {
		t.Fatal("关于我的告知意外同时写成成员经历", notes, err)
	}
	// 新引擎重放相同调用，只交付既有回执，不重新保存或改变日期。
	e = NewEngine(s, finishAfterRemember(func(_ context.Context, messages []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		var in userMemoryReviewInput
		if err := json.Unmarshal([]byte(messages[1].Content), &in); err != nil {
			t.Fatal(err)
		}
		if len(in.Chats[0].New) != 1 || in.Chats[0].New[0].Text != m.Body || len(in.Events) != 1 || in.Events[0].ID != saved.ID || len(in.Index) != 1 ||
			in.Index[0].Kind != "requested" || in.Index[0].ID != saved.ID || in.Index[0].ValidUntil != end {
			t.Fatal(in)
		}
		return dreamSubmit(map[string]any{"changes": []UserMemoryChange{{Action: "upsert", Kind: "stated", Body: "最近每周练陶艺", SourceIDs: []string{m.ID}}}}), nil
	}), testConfig())
	if replay, err := e.Tools.Execute(ctx, room, member, w, call); err != nil || replay != raw {
		t.Fatal(replay, err)
	}
	if ok, err := e.reviewUserMemory(ctx); !ok || err != nil {
		t.Fatal(ok, err)
	}
	after, err := s.UserMemorySnapshot(ctx)
	if err != nil || after.Cursors[room.ID] != m.Seq || len(after.Entries) != 2 || understandingIndex(after.Entries)[saved.ID].Revision != saved.Revision {
		t.Fatal(after, err)
	}
	other, err := s.CreateConversation("另一间聊天", "group", []string{member.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	read, err := e.Tools.Execute(ctx, other, member, addWork(t, s, other, member, "chat"), toolCall("recall", map[string]any{"id": saved.ID, "include_source_bodies": true}))
	if err != nil || !strings.Contains(read, m.Body) || !strings.Contains(read, end) {
		t.Fatal(read, err)
	}

	// 聊天订正沿用同一条，保留旧原话和新告知。后来重放第一次写入也不能覆盖订正。
	update := memoryStoreMessage(t, s, room, "更正，实际只待两周，请帮我记一下。", now())
	room, err = s.Conversation(room.ID)
	if err != nil {
		t.Fatal(err)
	}
	nextWork := latestChatWork(t, s, room.ID)
	if raw, err := e.Tools.Execute(ctx, room, member, nextWork, toolCall("recall", map[string]any{"id": saved.ID})); err != nil || !strings.Contains(raw, "requested") {
		t.Fatal(raw, err)
	}
	until := time.Now().AddDate(0, 0, 14).Format(time.RFC3339)
	edit := rememberCall(UserMemoryChange{Action: "upsert", ID: saved.ID, Body: "这次只在上海两周", Kind: "requested", SourceIDs: []string{update.ID}, ValidUntil: &until})
	change, err := e.Tools.Execute(ctx, room, member, nextWork, edit)
	if err != nil || !strings.Contains(change, `"status":"succeeded"`) {
		t.Fatal(change, err)
	}
	resumed, err := e.resumeReceipts([]ChatMessage{{Role: "assistant", ToolCalls: []ToolCall{call}}}, w, member)
	if err != nil || len(resumed) != 2 || !strings.Contains(resumed[1].Content, saved.ID) {
		t.Fatal(resumed, err)
	}
	current, err := loadUserUnderstanding(ctx, s.db, saved.ID)
	if err != nil || current.Kind != "requested" || current.Body != "这次只在上海两周" || !slices.Equal(current.SourceIDs, []string{relay.ID, m.ID, update.ID}) {
		t.Fatal(current, err)
	}
}

// 没有改动的整理结果只推进本房间游标。另一个窗口添加个人记忆无需重新推理。
func TestUserMemoryEmptyBatchIgnoresUnrelatedEdit(t *testing.T) {
	s, room, _ := fixture(t)
	m := memoryStoreMessage(t, s, room, "帮我把这行加粗。", now())
	snap, err := s.UserMemorySnapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.AddUserUnderstanding(t.Context(), "周末游泳", UserUnderstandingTiming{}); err != nil {
		t.Fatal(err)
	}
	if err = s.ApplyUserMemory(t.Context(), snap, map[string]int64{room.ID: m.Seq}, nil); err != nil {
		t.Fatal(err)
	}
	if err = s.ApplyUserMemory(t.Context(), snap, map[string]int64{room.ID: m.Seq}, nil); !errors.Is(err, ErrUserMemoryConflict) {
		t.Fatal("同一段消息不可重复提交", err)
	}
}

// 只遗忘被点选的判断。另一结论仍保留，并能从详情打开保留下来的原话。
func TestUserMemoryForgetOnlySelectedUnderstanding(t *testing.T) {
	s, room, _ := fixture(t)
	m := memoryStoreMessage(t, s, room, "这次短篇的两段结尾重复了。", now())
	localID := memoryStoreBase(t, s, UserMemoryChange{Action: "upsert", Kind: "stated", Body: "指出这次的两处重复", SourceIDs: []string{m.ID}})
	memoryStoreApply(t, s, m,
		UserMemoryChange{Action: "upsert", Body: "这次想压缩重复结尾", Kind: "inferred", BasedOn: []string{localID}})
	items := memoryStoreRead(t, s, now())
	base := items["指出这次的两处重复"]
	if err := s.ForgetUserUnderstanding(t.Context(), base.ID, base.Revision); err != nil {
		t.Fatal(err)
	}
	kept := memoryStoreRead(t, s, now())["这次想压缩重复结尾"]
	if kept.ID != items[kept.Body].ID || kept.ID == "" || len(kept.BasedOn) != 0 || !slices.Contains(kept.SourceIDs, m.ID) {
		t.Fatal(kept)
	}
	// 另一种指令明确指定整段原话，只有此时才停止向记忆工具交付这段出处。
	f := memoryStoreMessage(t, s, room, "那句话以后不要再作为依据。", now())
	memoryStoreApply(t, s, f, UserMemoryChange{Action: "forget", SourceIDs: []string{f.ID, m.ID}})
	expected := preferenceRequest(NewHandler(NewEngine(s, nil, testConfig())), http.MethodGet, "/api/profile/understanding/"+kept.ID+"/sources", nil)
	if expected.Code != 200 || strings.Contains(expected.Body.String(), m.Body) {
		t.Fatal(expected.Body)
	}
}

// 成员可以主动记录推断。后续结论既能引用原话，也能引用刚写入的认识。
// 本人之后明确的项目约定，应能在后台运行前就由原 ID 读到。
func TestUserMemoryImmediateRevisionAndMixedSources(t *testing.T) {
	s, room, m := fixture(t)
	ctx := t.Context()
	first := memoryStoreMessage(t, s, room, "这次账本的脚本是 Python 写的。", now())
	box := NewEngine(s, nil, testConfig()).Tools
	execute := func(w Work, call ToolCall, want string) string {
		t.Helper()
		current, err := s.Conversation(room.ID)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := box.Execute(ctx, current, m, w, call)
		if err != nil || !strings.Contains(raw, want) {
			t.Fatal(raw, err)
		}
		return raw
	}
	w := latestChatWork(t, s, room.ID)
	execute(w, rememberCall(
		UserMemoryChange{Action: "upsert", Kind: "inferred", Body: "账本可能偏向 Python", SourceIDs: []string{first.ID}},
	), `"status":"succeeded"`)
	languageID := memoryStoreRead(t, s, now())["账本可能偏向 Python"].ID
	execute(w, rememberCall(
		UserMemoryChange{Action: "upsert", Kind: "inferred", Body: "账本示例可先考虑 Python", SourceIDs: []string{languageID, first.ID}},
	), `"status":"succeeded"`)
	items := memoryStoreRead(t, s, now())
	parent, child := items["账本可能偏向 Python"], items["账本示例可先考虑 Python"]
	if parent.Kind != "inferred" || !slices.Equal(child.BasedOn, []string{parent.ID}) || !slices.Equal(child.SourceIDs, []string{first.ID}) {
		t.Fatal(items)
	}
	req := memoryStoreMessage(t, s, room, "以后账本都用 Go，其他项目不变。", now())
	w = latestChatWork(t, s, room.ID)
	// 这是新的工作，没有 recall 回执。已有 ID 足以直接更新和撤回。
	execute(w, rememberCall(
		UserMemoryChange{Action: "upsert", ID: parent.ID, Kind: "requested", Body: "账本项目今后用 Go", SourceIDs: []string{req.ID}, RemoveSourceIDs: []string{first.ID}},
		UserMemoryChange{Action: "retire", ID: child.ID, SourceIDs: []string{req.ID}, Reason: "旧推断不适用"},
	), `"status":"succeeded"`)
	raw := execute(w, toolCall("recall", map[string]any{"types": []string{"user_context"}, "member_id": "user"}), `"kind":"requested"`)
	if strings.Contains(raw, "Python") || !strings.Contains(raw, req.ID) || !strings.Contains(raw, parent.ID) {
		t.Fatal(raw)
	}
	snap, err := s.UserMemorySnapshot(ctx)
	if err != nil || len(snap.Entries) != 1 || len(snap.Corrections) != 1 || !slices.Equal(snap.Entries[0].SourceIDs, []string{req.ID}) {
		t.Fatal(snap, err)
	}
	// 读完之后本人又订正。同批另一个新条目也不能先写入。
	if err := s.EditUserUnderstanding(ctx, parent.ID, snap.Entries[0].Revision, "账本只在服务端用 Go", UserUnderstandingTiming{}); err != nil {
		t.Fatal(err)
	}
	execute(w, rememberCall(
		UserMemoryChange{Action: "upsert", Kind: "stated", Body: "不应部分写入", SourceIDs: []string{req.ID}},
		UserMemoryChange{Action: "upsert", ID: parent.ID, Body: "迟到的旧结论"},
	), ErrUserMemoryConflict.Error())
	after, err := s.UserMemorySnapshot(ctx)
	if err != nil || len(after.Entries) != 1 || after.Entries[0].Body != "账本只在服务端用 Go" || len(after.Pending) != len(snap.Pending)+1 {
		t.Fatal(after, err)
	}
}

// 整理者保留主动要求的出处，补充证据时不把这项要求降为推断。
// 反向合并时不替模型将推断提升为本人要求。
func TestUserMemoryDreamingMergeRequest(t *testing.T) {
	s, room, _ := fixture(t)
	first := memoryStoreMessage(t, s, room, "我看游记常找线路图。", now())
	memoryStoreApply(t, s, first, UserMemoryChange{Action: "upsert", Kind: "inferred", Body: "喜欢游记附路线图", SourceIDs: []string{first.ID}})
	req := memoryStoreMessage(t, s, room, "记住，游记都附路线图。", now())
	e := NewEngine(s, finishAfterRemember(func(_ context.Context, _ []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		return dreamSubmit(map[string]any{"changes": []UserMemoryChange{{Action: "upsert", Body: "游记附路线图", Kind: "requested", SourceIDs: []string{req.ID}}}}), nil
	}), testConfig())
	if ok, err := e.reviewUserMemory(t.Context()); err != nil || !ok {
		t.Fatal(ok, err)
	}
	items := memoryStoreRead(t, s, now())
	dst, src := items["喜欢游记附路线图"], items["游记附路线图"]
	extra := memoryStoreMessage(t, s, room, "游记那条仍然适用。", now())
	memoryStoreApply(t, s, extra, UserMemoryChange{Action: "upsert", ID: dst.ID, Body: src.Body, MergeIDs: []string{src.ID}, SourceIDs: []string{extra.ID}})
	got := memoryStoreRead(t, s, now())[src.Body]
	if got.ID != dst.ID || got.Kind != "inferred" || len(got.SourceIDs) != 3 {
		t.Fatal(got)
	}
}

// 通过成员工具验证同一条消息既能提出遗忘、又能提出新要求。
// 只有 forget 的第二项是要整段撤出的旧消息，第一项还要供新要求追溯。
func TestRememberRequestSourceOrder(t *testing.T) {
	s, room, m := fixture(t)
	ctx := t.Context()
	old := memoryStoreMessage(t, s, room, "我用旧邮箱。", now())
	const quote = "忘掉以前说邮箱的整条原话。"
	const keep = "请记住，以后只用新邮箱。"
	req := memoryStoreMessage(t, s, room, quote+keep, now())
	work := latestChatWork(t, s, room.ID)
	box := NewEngine(s, nil, testConfig()).Tools
	call := rememberCall(
		UserMemoryChange{Action: "forget", SourceIDs: []string{req.ID, old.ID}},
		UserMemoryChange{Action: "upsert", Kind: "requested", Body: "以后只用新邮箱", SourceIDs: []string{req.ID}},
	)
	raw, err := box.Execute(ctx, room, m, work, call)
	if err != nil || !strings.Contains(raw, `"status":"succeeded"`) {
		t.Fatal(raw, err)
	}
	snap, err := s.UserMemorySnapshot(ctx)
	if err != nil || !slices.Equal(blockedMessages(t, s), []string{old.ID}) || len(snap.Entries) != 1 || !slices.Equal(snap.Entries[0].SourceIDs, []string{req.ID}) {
		t.Fatal(snap, err)
	}
	result, err := s.recall(ctx, m.ID, recallRequest{ID: snap.Entries[0].ID, SourceBodies: true})
	if err != nil || !strings.Contains(asJSON(result), req.Body) {
		t.Fatal(result, err)
	}
}

// 两个聊天没有共同成员。合并后双方都能回看两处的依据、引用另一处的原话补证，
// 本人在个人中心改动期限后，任何成员再次打开原 ID 都能读到明确要求。
func TestUserMemoryDisjointChatsAfterMerge(t *testing.T) {
	s, first, a := fixture(t)
	ctx := t.Context()
	b := Member{ID: "member_zhou", Name: "小周", CreatedAt: now()}
	if err := s.AddMember(b); err != nil {
		t.Fatal(err)
	}
	second, err := s.CreateConversation("另一处", "direct", []string{b.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	x := memoryStoreMessage(t, s, first, "我搬到上海了。", now())
	y := memoryStoreMessage(t, s, second, "最近住在上海。", now())
	keep := memoryStoreBase(t, s, UserMemoryChange{Action: "upsert", Kind: "stated", Body: "住在上海", SourceIDs: []string{x.ID}})
	other := memoryStoreBase(t, s, UserMemoryChange{Action: "upsert", Kind: "stated", Body: "现在住上海", SourceIDs: []string{y.ID}})
	memoryStoreApply(t, s, y, UserMemoryChange{Action: "upsert", ID: keep, MergeIDs: []string{other}})
	moreA := memoryStoreMessage(t, s, first, "上海的住址没变。", now())
	moreB := memoryStoreMessage(t, s, second, "还住上海。", now())
	box := NewEngine(s, nil, testConfig()).Tools
	for _, side := range []struct {
		person       Member
		room, source string
		extra        string
	}{
		{a, first.ID, second.ID, moreB.ID}, {b, second.ID, first.ID, moreA.ID},
	} {
		room, err := s.Conversation(side.room)
		if err != nil {
			t.Fatal(err)
		}
		w := latestChatWork(t, s, room.ID)
		raw, err := box.Execute(ctx, room, side.person, w, toolCall("recall", map[string]any{"id": keep, "types": []string{"user_context"}, "conversation_id": side.source, "include_source_bodies": true}))
		if err != nil || !strings.Contains(raw, x.Body) || !strings.Contains(raw, y.Body) {
			t.Fatal(raw, err)
		}
		raw, err = box.Execute(ctx, room, side.person, w, rememberCall(UserMemoryChange{Action: "upsert", ID: keep, SourceIDs: []string{side.extra}}))
		if err != nil || !strings.Contains(raw, `"status":"succeeded"`) {
			t.Fatal(raw, err)
		}
	}
	items, err := s.UserUnderstandings(ctx, "", time.Now())
	if err != nil || len(items) != 1 || !slices.Equal(items[0].SourceIDs, []string{x.ID, y.ID, moreB.ID, moreA.ID}) {
		t.Fatal(items, err)
	}
	if err = s.EditUserUnderstanding(ctx, keep, items[0].Revision, items[0].Body, UserUnderstandingTiming{TimeScope: "今年"}); err != nil {
		t.Fatal(err)
	}
	for _, person := range []Member{a, b} {
		out, err := s.recall(ctx, person.ID, recallRequest{ID: keep, SourceBodies: true})
		if err != nil || !strings.Contains(asJSON(out), "requested") || !strings.Contains(asJSON(out), "今年") || !strings.Contains(asJSON(out), moreB.Body) {
			t.Fatal(out, err)
		}
	}
}
