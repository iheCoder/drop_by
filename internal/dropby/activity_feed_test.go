package dropby

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"drop_by/internal/observe"
)

func TestMemberActivityPagesKeepOwnersAndOriginalMessages(t *testing.T) {
	// SQLite 以毫秒排序；同毫秒按成员 ID 决定顺序，跨毫秒则较新的回复先显示。
	// 两种顺序都必须在翻页后读齐两人，并把搜索、回复归给实际执行者。
	for _, secondAt := range []string{"2026-01-01T00:00:00.000Z", "2026-01-01T00:00:00.002Z"} {
		t.Run(secondAt, func(t *testing.T) { checkMemberActivityPages(t, secondAt) })
	}
}

func checkMemberActivityPages(t *testing.T, secondAt string) {
	s, group, first := fixture(t)
	second := Member{ID: "member_zzz", Name: "第二位朋友", CreatedAt: now()}
	if err := s.AddMember(second); err != nil {
		t.Fatal(err)
	}
	group, err := s.CreateConversation("一起查资料", "group", []string{first.ID, second.ID}, 0)
	if err != nil {
		t.Fatal(err)
	}
	direct, err := s.CreateConversation(first.Name, "direct", []string{first.ID}, 0)
	if err != nil {
		t.Fatal(err)
	}
	// One source produced two replies; page boundaries must not merge the
	// members or let a later room's reply leak into the group record.
	source := userMessage(group, "这种车是怎么设计的？")
	w := Work{ID: "work_group", ConversationID: group.ID, Kind: "chat", SourceID: source.ID, Status: "done", CreatedAt: now()}
	err = s.Guard(group.ID, group.Revision, func(tx *sql.Tx) error {
		if err := insertMessage(tx, source); err != nil {
			return err
		}
		if err := insertWork(tx, w); err != nil {
			return err
		}
		for _, member := range []Member{first, second} {
			at := "2026-01-01T00:00:00.000Z"
			if member.ID == second.ID {
				at = secondAt
			}
			m := Message{ID: newID("msg"), workID: w.ID, ConversationID: group.ID, AuthorID: member.ID, Body: "这位朋友的回复", CreatedAt: at}
			if err := insertMessage(tx, m); err != nil {
				return err
			}
		}
		return insertMessage(tx, Message{ID: "msg_private", workID: w.ID, ConversationID: direct.ID, AuthorID: first.ID, Body: "这句话只出现在私聊", CreatedAt: now()})
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordTool(ToolRun{ID: "tool_search", WorkID: w.ID, ConversationID: group.ID, MemberID: first.ID, Name: "search", Arguments: json.RawMessage(`{"query":"蓝色自行车设计","count":7}`), Result: `{"content":"完整搜索结果"}`, Status: "succeeded", CreatedAt: "2026-01-01T00:00:00.000Z"}); err != nil {
		t.Fatal(err)
	}
	// 同一次回复中既安排了一件事，又取消了另一件。两条结果都应在列表可见。
	for _, tool := range []ToolRun{
		{ID: "tool_schedule", Name: "schedule_followup", Arguments: json.RawMessage(`{"instruction":"明天再看车架"}`)},
		{ID: "tool_cancel", Name: "cancel_work", Arguments: json.RawMessage(`{"instruction":"不再查轮胎"}`)},
	} {
		tool.WorkID, tool.ConversationID, tool.MemberID = w.ID, group.ID, first.ID
		tool.Status, tool.Result, tool.CreatedAt = "succeeded", `{}`, "2026-01-01T00:00:00.000Z"
		if err := s.RecordTool(tool); err != nil {
			t.Fatal(err)
		}
	}

	// Eleven newer works put the two members of the same work on different
	// pages. Include a private autonomous failure and an open plan separately.
	for i := range activityPageSize - 1 {
		job := addWork(t, s, group, first, "research")
		if err := s.RecordTool(ToolRun{ID: fmt.Sprintf("tool_read_%d", i), WorkID: job.ID, ConversationID: group.ID, MemberID: first.ID, Name: "read_page", Arguments: json.RawMessage(`{"url":"https://example.com/story?id=5"}`), Result: `{}`, Status: "succeeded", CreatedAt: now()}); err != nil {
			t.Fatal(err)
		}
	}
	personal := Work{ID: "work_personal_failed", MemberID: first.ID, Kind: "explore", Status: "failed", Result: "统计输入用量失败", CreatedAt: now()}
	if err := s.Guard("", 0, func(tx *sql.Tx) error { return insertWork(tx, personal) }); err != nil {
		t.Fatal(err)
	}

	h := NewHandler(NewEngine(s, nil, testConfig()))
	get := func(path string, dst any) string {
		t.Helper()
		r := preferenceRequest(h, http.MethodGet, path, nil)
		if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), dst) != nil {
			t.Fatalf("%s: %d %s", path, r.Code, r.Body.String())
		}
		return r.Body.String()
	}
	var page struct {
		Entries []activityEntry
		Next    string
	}
	path := "/api/conversations/" + group.ID + "/activity"
	if body := get(path, &page); strings.Contains(body, personal.ID) || strings.Contains(body, "完整搜索结果") {
		t.Fatalf("群列表不应带上私聊事件或工具正文: %s", body)
	}
	if len(page.Entries) != activityPageSize || page.Next == "" {
		t.Fatalf("第一页: %+v", page)
	}
	entry := page.Entries[len(page.Entries)-1]
	get(path+"?before="+page.Next, &page)
	if len(page.Entries) != 1 || page.Next != "" || page.Entries[0].WorkID != w.ID || entry.WorkID != w.ID {
		t.Fatalf("跨页后的两条成员行动不完整: %+v %+v", entry, page)
	}
	other := page.Entries[0]
	if other.MemberID == first.ID {
		entry, other = other, entry
	}
	if other.MemberID != second.ID || entry.MemberID != first.ID || entry.Title != "搜索并回复" || len(entry.Facts) == 0 || entry.Facts[0].Text != "蓝色自行车设计" {
		t.Fatalf("搜索和已发回复应属于同一个成员: %+v", entry)
	}
	if !slices.ContainsFunc(entry.Facts, func(f activityFact) bool {
		return f.Label == "回复" && f.MessageExcerpt && f.Text == "这位朋友的回复"
	}) {
		t.Fatalf("搜索内容不应盖住这位成员的回复: %+v", entry)
	}
	for label, want := range map[string]string{"安排后续": "明天再看车架", "取消后续": "不再查轮胎"} {
		if !slices.ContainsFunc(entry.Facts, func(f activityFact) bool { return f.Label == label && f.Text == want }) {
			t.Fatalf("复合行动漏掉 %s: %+v", label, entry)
		}
	}
	var d activityDetail
	body := get(path+"/"+w.ID+"?member="+first.ID, &d)
	if d.Source == nil || d.Source.ID != source.ID || len(d.Messages) != 1 || len(d.Tools) != 3 || !strings.Contains(d.Tools[0].Result, "完整搜索结果") || strings.Contains(body, "这句话只出现在私聊") {
		t.Fatalf("详情未按实际发件成员与当前聊天归属过滤: %+v", d)
	}
	if r := preferenceRequest(h, http.MethodGet, path+"/"+personal.ID+"?member="+first.ID, nil); r.Code != 404 {
		t.Fatalf("不能从群打开全局自主活动: %d", r.Code)
	}
	get("/api/conversations/"+direct.ID+"/activity", &page)
	if !slices.ContainsFunc(page.Entries, func(e activityEntry) bool { return e.WorkID == personal.ID && e.Failed }) {
		t.Fatalf("私聊遗漏自主失败: %+v", page)
	}
	body = get("/api/conversations/"+direct.ID+"/activity/"+w.ID+"?member="+first.ID, &d)
	if !strings.Contains(body, "这句话只出现在私聊") || strings.Contains(body, source.Body) || strings.Contains(body, "完整搜索结果") {
		t.Fatalf("私聊只能看到实际收到的消息: %s", body)
	}
	var conversation struct{ Plans []Work }
	get("/api/conversations/"+group.ID+"?activity=paged", &conversation)
	if len(conversation.Plans) != activityPageSize-1 {
		t.Fatalf("还在等待执行的安排应独立显示: %+v", conversation.Plans)
	}
}

func TestPersonalWorkReadFromGroupHasReadableReceipt(t *testing.T) {
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "chat")
	source := userMessage(c, "你自己的待办有哪些？")
	if err := s.Publish(source, c.Revision); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("UPDATE work SET source_id=? WHERE id=?", source.ID, w.ID); err != nil {
		t.Fatal(err)
	}
	e := NewEngine(s, nil, testConfig())
	raw, err := e.Tools.Execute(t.Context(), c, m, w, toolCall("schedule_work", map[string]string{"action": "list", "conversation_id": ""}))
	var receipt toolReceipt
	if err != nil || json.Unmarshal([]byte(raw), &receipt) != nil || receipt.Status != "succeeded" {
		t.Fatal(err, raw)
	}
	// 从列表点到原始详情。发起者是群里的工作，工具回执仍属于成员本人。
	h := NewHandler(e)
	detail := preferenceRequest(h, "GET", "/api/tool-runs/"+receipt.ID, nil)
	var record ToolRun
	if detail.Code != 200 || json.Unmarshal(detail.Body.Bytes(), &record) != nil || record.Display == nil ||
		record.WorkID != w.ID || record.MemberID != m.ID || record.ConversationID != "" || record.Display.SourceID != source.ID || record.Display.Status != "已查看" {
		t.Fatalf("个人回执没有追溯到发起它的工作: %d %s", detail.Code, detail.Body)
	}
	for _, query := range []string{"", "?activity=paged"} {
		page := preferenceRequest(h, "GET", "/api/conversations/"+c.ID+query, nil)
		if page.Code != 200 {
			t.Fatalf("无法打开聊天: %d %s", page.Code, page.Body)
		}
	}
}

func TestActivityIncludesLegacyDeliveriesAndUnlinkedMessages(t *testing.T) {
	s, group, m := fixture(t)
	// 两条旧群消息属于同一个自主行动，一条只有工具回执，另一条只有观测记录。
	// 另有一条更早的老回复只有聊天记录，仍应有独立卡片及引用原文。
	work := Work{ID: "work_autonomous", MemberID: m.ID, Kind: "explore", Status: "done", Instruction: "私人的搜索主题", CreatedAt: "2026-11-10T01:00:00Z"}
	source := userMessage(group, "旧消息原文")
	if err := s.Guard(group.ID, group.Revision, func(tx *sql.Tx) error {
		if err := insertWork(tx, work); err != nil {
			return err
		}
		if err := insertMessage(tx, source); err != nil {
			return err
		}
		for _, message := range []Message{
			{ID: "msg_legacy", Body: "一条旧回复", ReplyTo: source.ID, CreatedAt: "2026-11-10T00:30:00Z"},
			{ID: "msg_receipt", Body: "第一条群消息", CreatedAt: "2026-11-10T02:00:00Z"},
			{ID: "msg_observed", Body: "第二条群消息", CreatedAt: "2026-11-10T02:01:00Z"},
		} {
			message.ConversationID, message.AuthorID = group.ID, m.ID
			if err := insertMessage(tx, message); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordTool(ToolRun{ID: "tool_legacy_delivery", WorkID: work.ID, MemberID: m.ID, Name: "send_message", Status: "succeeded", Arguments: json.RawMessage(`{}`), Result: `{"message_id":"msg_receipt"}`, CreatedAt: now()}); err != nil {
		t.Fatal(err)
	}
	log, err := observe.OpenLog(filepath.Join(t.TempDir(), "observe.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	go log.Serve()
	t.Cleanup(log.Close)
	run := log.BeginRun(observe.Run{WorkID: work.ID, MemberID: m.ID})
	for _, id := range []string{"msg_receipt", "msg_observed"} {
		log.WriteStep(observe.Step{ID: "step_" + id, RunID: run, Kind: "message", Name: "send_message", Status: "sent", BusinessID: id, TargetID: group.ID})
	}
	log.Sync()
	engine := NewEngine(s, nil, testConfig())
	engine.Observe = log
	h := NewHandler(engine)
	base := "/api/conversations/" + group.ID + "/activity"
	r := preferenceRequest(h, http.MethodGet, base, nil)
	var page struct{ Entries []activityEntry }
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &page) != nil || len(page.Entries) != 2 {
		t.Fatalf("同一行动的两条消息只应合成一张卡片: %d %s", r.Code, r.Body)
	}
	first, second := page.Entries[0], page.Entries[1]
	if first.WorkID != work.ID || first.MemberID != m.ID || first.Title != "发送消息" || first.At != "2026-11-10T02:01:00Z" || len(first.Facts) != 1 || first.Facts[0].More != "共 2 条" || second.WorkID != "msg_legacy" || second.Title != "回复消息" || second.Trigger != "" {
		t.Fatalf("旧消息的分类、来源或发送时间有误: %+v", page)
	}
	r = preferenceRequest(h, http.MethodGet, base+"/"+work.ID+"?member="+m.ID, nil)
	var detail activityDetail
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &detail) != nil || detail.Work != nil || len(detail.Tools) != 0 || len(detail.Messages) != 2 || detail.Messages[0].ID != "msg_receipt" || detail.Messages[1].ID != "msg_observed" {
		t.Fatalf("群详情应保留两条群原文及顺序，并保护源行动内容: %d %s", r.Code, r.Body)
	}
	r = preferenceRequest(h, http.MethodGet, base+"/msg_legacy?member="+m.ID, nil)
	detail = activityDetail{}
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &detail) != nil || !detail.ReplyReference || detail.Source == nil || detail.Source.ID != source.ID {
		t.Fatalf("旧回复只能用实际引用展示原文: %d %s", r.Code, r.Body)
	}
}

func TestFriendActivityShowsMessageSentAfterSearching(t *testing.T) {
	s, _, m := fixture(t)
	c, err := s.CreateConversation(m.Name, "direct", []string{m.ID}, 0)
	if err != nil {
		t.Fatal(err)
	}
	// 自主活动没有触发消息。只有查到本聊天实际收到的消息，才显示「发消息」。
	work := Work{ID: "work_autonomous_search", MemberID: m.ID, Kind: "explore", Status: "done", CreatedAt: now()}
	const body = "刚读到一篇有意思的文章。"
	if err := s.Guard("", 0, func(tx *sql.Tx) error {
		if err := insertWork(tx, work); err != nil {
			return err
		}
		return insertMessage(tx, Message{ID: "msg_autonomous", workID: work.ID, ConversationID: c.ID, AuthorID: m.ID, Body: body, CreatedAt: now()})
	}); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []ToolRun{
		{ID: "tool_search", Name: "search", Arguments: json.RawMessage(`{"query":"文章"}`)},
		{ID: "tool_read", Name: "read_page", Arguments: json.RawMessage(`{"url":"https://example.com/story"}`)},
	} {
		tool.WorkID, tool.MemberID, tool.Status, tool.Result, tool.CreatedAt = work.ID, m.ID, "succeeded", `{}`, now()
		if err := s.RecordTool(tool); err != nil {
			t.Fatal(err)
		}
	}
	h := NewHandler(NewEngine(s, nil, testConfig()))
	r := preferenceRequest(h, http.MethodGet, "/api/conversations/"+c.ID+"/activity", nil)
	var page struct{ Entries []activityEntry }
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &page) != nil || len(page.Entries) != 1 {
		t.Fatalf("自主活动列表: %d %s", r.Code, r.Body.String())
	}
	entry := page.Entries[0]
	if entry.Title != "搜索并发消息" || !slices.ContainsFunc(entry.Facts, func(f activityFact) bool {
		return f.Label == "消息" && f.MessageExcerpt && f.Text == body
	}) {
		t.Fatalf("列表应同时展示检索和实际发出的消息: %+v", entry)
	}
}

func TestReplyFailureDetailUsesOriginalWorkAndProviderOutput(t *testing.T) {
	s, _, m := fixture(t)
	c, err := s.CreateConversation(m.Name, "direct", []string{m.ID}, 0)
	if err != nil {
		t.Fatal(err)
	}
	source := userMessage(c, "这条消息请回复一下")
	work := Work{ID: "work_reply_failure", ConversationID: c.ID, Kind: "chat", SourceID: source.ID, Status: "failed", Result: "输入容量无法核对", CreatedAt: now()}
	// The provider failed before a tool could execute. Only this source
	// message gets a notice, and the details can still show the raw output.
	if err := s.Guard(c.ID, c.Revision, func(tx *sql.Tx) error {
		if err := insertMessage(tx, source); err != nil {
			return err
		}
		return insertWork(tx, work)
	}); err != nil {
		t.Fatal(err)
	}
	log, err := observe.OpenLog(filepath.Join(t.TempDir(), "observe.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	go log.Serve()
	t.Cleanup(log.Close)
	run := log.BeginRun(observe.Run{WorkID: work.ID, ConversationID: c.ID})
	log.WriteStep(observe.Step{ID: "step_count", RunID: run, Kind: "request", Name: "input_tokens", Status: "failed", Output: `{"error":{"code":400}}`, Input: "无需展示的完整模型上下文"})
	log.Sync()

	engine := NewEngine(s, nil, testConfig())
	engine.Observe = log
	h := NewHandler(engine)
	base := "/api/conversations/" + c.ID
	result := preferenceRequest(h, "GET", base+"?activity=paged", nil)
	var chat struct {
		ReplyNotice *activityEntry `json:"reply_notice"`
	}
	if result.Code != 200 || json.Unmarshal(result.Body.Bytes(), &chat) != nil || chat.ReplyNotice == nil || chat.ReplyNotice.SourceID != source.ID || chat.ReplyNotice.WorkID != work.ID {
		t.Fatalf("提示必须指向导致失败的原消息: %d %s", result.Code, result.Body)
	}
	raw := preferenceRequest(h, "GET", base+"/activity/"+work.ID, nil)
	var d activityDetail
	if raw.Code != 200 || json.Unmarshal(raw.Body.Bytes(), &d) != nil || d.Source == nil || len(d.Errors) != 1 || d.Errors[0].Output != `{"error":{"code":400}}` || strings.Contains(raw.Body.String(), "无需展示的完整模型上下文") {
		t.Fatalf("无法核对原始错误或泄出了请求正文: %d %s", raw.Code, raw.Body)
	}
	if err := s.Guard(c.ID, c.Revision, func(tx *sql.Tx) error {
		return insertMessage(tx, Message{ID: "msg_recovered", workID: work.ID, ConversationID: c.ID, AuthorID: m.ID, Body: "现在回你", CreatedAt: now()})
	}); err != nil {
		t.Fatal(err)
	}
	result = preferenceRequest(h, "GET", base+"?activity=paged", nil)
	if result.Code != 200 || json.Unmarshal(result.Body.Bytes(), &chat) != nil || chat.ReplyNotice != nil {
		t.Fatalf("已有实际回复后仍提示回复失败: %d %s", result.Code, result.Body)
	}
}

// 列表只返回定位作品所需的回执。两篇同名稿和同稿的连续修订不能串版，
// 失败、跨聊天的保存也不能多出可点击的阅读入口。
func TestActivitySaveReceiptsAndCounts(t *testing.T) {
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "research")
	record := func(name, args, status, result string) {
		t.Helper()
		err := s.RecordTool(ToolRun{ID: newID("tool"), WorkID: w.ID, ConversationID: c.ID,
			MemberID: m.ID, Name: name, Arguments: json.RawMessage(args), Status: status, Result: result, CreatedAt: now()})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{"新月", "新月", "满月"} {
		record("search", asJSON(map[string]string{"query": q}), "succeeded", "{}")
	}
	record("read_page", `{"url":"https://example.org/1"}`, "succeeded", "{}")
	record("read_page", `{"url":"https://example.org/2"}`, "failed", `{"error":"HTTP 404"}`)
	refs := []activitySave{{ID: "a", Version: 1, Title: "同名稿"}, {ID: "a", Version: 2, Title: "同名稿"}, {ID: "b", Version: 1, Title: "同名稿"}}
	for _, ref := range refs {
		record("save_artifact", `{"content":"仅在详细入参中出现的长文"}`, "succeeded",
			asJSON(map[string]any{"artifact_id": ref.ID, "title": ref.Title, "version": ref.Version}))
	}
	record("save_artifact", `{}`, "failed", `{"title":"失败稿","artifact_id":"bad","version":1}`)
	record("save_artifact", `{"conversation_id":"other"}`, "succeeded", `{"title":"跨聊天","artifact_id":"away","version":3}`)

	h := NewHandler(NewEngine(s, nil, testConfig()))
	path := "/api/conversations/" + c.ID + "/activity"
	page := preferenceRequest(h, http.MethodGet, path, nil)
	var p struct{ Entries []activityEntry }
	if page.Code != 200 || json.Unmarshal(page.Body.Bytes(), &p) != nil || len(p.Entries) != 1 || strings.Contains(page.Body.String(), "长文") {
		t.Fatalf("列表应只返回一条摘要: %s", page.Body)
	}
	entry := p.Entries[0]
	if !slices.Equal(entry.Saves, refs) {
		t.Fatalf("版本引用错误: %+v", entry.Saves)
	}
	for label, count := range map[string]int{"保存": 2, "搜索": 2, "阅读": 1} {
		if !slices.ContainsFunc(entry.Facts, func(f activityFact) bool { return f.Label == label && f.Count == count }) {
			t.Fatalf("%s 应有 %d 项实际结果: %+v", label, count, entry.Facts)
		}
	}
	detail := preferenceRequest(h, http.MethodGet, path+"/"+w.ID+"?member="+m.ID, nil)
	var d activityDetail
	if detail.Code != 200 || json.Unmarshal(detail.Body.Bytes(), &d) != nil || !slices.Equal(d.Saves, entry.Saves) ||
		!strings.Contains(detail.Body.String(), "长文") || strings.Contains(detail.Body.String(), "跨聊天") {
		t.Fatalf("详情与列表归属或原文不符: %s", detail.Body)
	}
}

func TestActivityReadingMatchesSharedVersion(t *testing.T) {
	// 同一件个人作品有两个版本，聊天里只分享了第一版。动态里仍能看到
	// 两次保存，但阅读入口必须逐版和实际阅读接口一致。
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "research")
	var first string
	for version := 1; version <= 2; version++ {
		a := Artifact{ID: "draft", MemberID: m.ID, Version: version, Title: "雨天", Format: "markdown", Content: "正文", CreatedAt: now()}
		if err := s.Guard(c.ID, c.Revision, func(tx *sql.Tx) error { return insertArtifact(tx, a) }); err != nil {
			t.Fatal(err)
		}
		run := ToolRun{ID: newID("tool"), WorkID: w.ID, MemberID: m.ID, Name: "save_artifact",
			Arguments: json.RawMessage(`{}`), Status: "succeeded", CreatedAt: now(),
			Result: asJSON(map[string]any{"artifact_id": a.ID, "version": version, "title": a.Title})}
		if err := s.RecordTool(run); err != nil {
			t.Fatal(err)
		}
		if version == 1 {
			first = run.ID
		}
	}
	shared := Message{ID: newID("msg"), ConversationID: c.ID, AuthorID: m.ID, Body: "第一版", Evidence: []string{first}, CreatedAt: now()}
	if err := s.Publish(shared, c.Revision); err != nil {
		t.Fatal(err)
	}
	h := NewHandler(NewEngine(s, nil, testConfig()))
	detail := preferenceRequest(h, http.MethodGet, "/api/conversations/"+c.ID+"/activity/"+w.ID+"?member="+m.ID, nil)
	var d activityDetail
	if detail.Code != 200 || json.Unmarshal(detail.Body.Bytes(), &d) != nil || len(d.Saves) != 2 {
		t.Fatalf("详情应保留两次保存: %s", detail.Body)
	}
	available, err := s.artifactHistory(c.ID, "draft")
	if err != nil || len(available) != 1 || available[0].Version != 1 {
		t.Fatalf("只有第一版分享到聊天: %+v %v", available, err)
	}
	for _, save := range d.Saves {
		if save.Readable != (save.Version == available[0].Version) {
			t.Fatalf("阅读入口与可读的版本不符: %+v", save)
		}
	}
}

func TestActivityFloatsByLatestActionAndShowsWorkspaceModeRecallAndLiveState(t *testing.T) {
	s, _, liang := fixture(t)
	lin := Member{ID: "member_lin", Name: "林知微", CreatedAt: now()}
	if err := s.AddMember(lin); err != nil {
		t.Fatal(err)
	}
	group, err := s.CreateConversation("研究群", "group", []string{liang.ID, lin.ID}, 0)
	if err != nil {
		t.Fatal(err)
	}
	source := userMessage(group, "@梁野 重新做一次深入调研")
	w := Work{ID: "work_deep", ConversationID: group.ID, Kind: "chat", SourceID: source.ID, Status: "running", CreatedAt: "2026-12-24T16:38:02Z"}
	if err := s.Guard(group.ID, group.Revision, func(tx *sql.Tx) error {
		if err := insertMessage(tx, source); err != nil {
			return err
		}
		if err := insertWork(tx, w); err != nil {
			return err
		}
		// 梁野先发开场认领，林知微后发回复并结束；随后梁野切深度研究并在工作区持续执行。
		if err := insertMessage(tx, Message{ID: "msg_liang_open", workID: w.ID, ConversationID: group.ID, AuthorID: liang.ID, Body: "这个锅我背，重新做。", CreatedAt: "2026-12-24T16:38:11Z"}); err != nil {
			return err
		}
		if err := insertMessage(tx, Message{ID: "msg_lin_done", workID: w.ID, ConversationID: group.ID, AuthorID: lin.ID, Body: "我补了一份行业数据交给梁野。", CreatedAt: "2026-12-24T16:38:28Z"}); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO participation VALUES(?,?,?,?,?,?)`, w.ID, lin.ID, "act", "已完成补充", true, "2026-12-24T16:39:00Z")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.saveAction(actionCheckpoint{ID: "msg_cp", WorkID: w.ID, MemberID: liang.ID, Revision: group.Revision}); err != nil {
		t.Fatal(err)
	}
	for _, run := range []ToolRun{
		{ID: "tool_mode", Name: "switch_mode", Arguments: json.RawMessage(`{"mode":"research"}`), Result: `{"mode":"research"}`, Status: "succeeded", CreatedAt: "2026-12-24T16:38:18Z"},
		{ID: "tool_ws_1", Name: "workspace", Arguments: json.RawMessage(`{"command":"cat > readlp.py <<'PY'\nprint(1)\nPY"}`), Result: `{"exit_code":0,"stdout":"绝密长输出不应进入列表"}`, Status: "succeeded", CreatedAt: "2026-12-24T16:42:00Z"},
		{ID: "tool_ext_1", Name: "external_recall", Arguments: json.RawMessage(`{"member_id":"member_lin"}`), Result: `{"count":3}`, Status: "succeeded", CreatedAt: "2026-12-24T16:42:41Z"},
		{ID: "tool_ext_2", Name: "external_recall", Arguments: json.RawMessage(`{"sql":"SELECT secret_col FROM tool_runs"}`), Result: `{"rows":[]}`, Status: "succeeded", CreatedAt: "2026-12-24T16:42:50Z"},
		{ID: "tool_ext_3", Name: "external_recall", Arguments: json.RawMessage(`{"id":"tool_ws_1","path":"/result"}`), Result: `{}`, Status: "succeeded", CreatedAt: "2026-12-24T16:43:00Z"},
		{ID: "tool_rec_1", Name: "recall", Arguments: json.RawMessage(`{"types":["whiteboard","artifact"]}`), Result: `{"count":1}`, Status: "succeeded", CreatedAt: "2026-12-24T16:43:05Z"},
		{ID: "tool_ws_2", Name: "workspace", Arguments: json.RawMessage(`{"command":"python3 readlp.py\n# second line"}`), Result: `{}`, Status: "running", CreatedAt: "2026-12-24T16:43:23Z"},
	} {
		run.WorkID, run.ConversationID, run.MemberID = w.ID, group.ID, liang.ID
		if err := s.RecordTool(run); err != nil {
			t.Fatal(err)
		}
	}

	e := NewEngine(s, nil, testConfig())
	finishLive := e.beginActivity(Activity{WorkID: w.ID, ConversationID: group.ID, MemberID: liang.ID, Kind: "tools", Label: "正在运行命令"})
	h := NewHandler(e)
	path := "/api/conversations/" + group.ID + "/activity"

	r := preferenceRequest(h, http.MethodGet, path, nil)
	if r.Code != 200 {
		t.Fatalf("列表请求失败: %d %s", r.Code, r.Body)
	}
	if strings.Contains(r.Body.String(), "绝密长输出") || strings.Contains(r.Body.String(), "secret_col") {
		t.Fatalf("列表泄露了原始工作区输出或 SQL: %s", r.Body)
	}
	var page struct{ Entries []activityEntry }
	if err := json.Unmarshal(r.Body.Bytes(), &page); err != nil || len(page.Entries) != 2 {
		t.Fatalf("列表条数异常: %v %s", err, r.Body)
	}
	// 梁野虽然首条消息更早，但最近行动在 16:43:23，应自然浮到最上面；林知微已结束不应被标为进行中。
	first, second := page.Entries[0], page.Entries[1]
	if first.MemberID != liang.ID || !first.Running || first.Status != "正在运行命令" {
		t.Fatalf("运行中的梁野未自然上浮或状态不对: %+v", first)
	}
	if second.MemberID != lin.ID || second.Running {
		t.Fatalf("同工作下已结束的同伴被误标为进行中: %+v", second)
	}
	wantFacts := map[string]func(activityFact) bool{
		"切换模式": func(f activityFact) bool { return f.Text == "深入研究模式" },
		"工作区":  func(f activityFact) bool { return f.Count == 1 && f.More == "进行中" && f.Text == "python3 readlp.py" },
		"核对材料": func(f activityFact) bool {
			return f.Count == 3 && strings.Contains(f.Text, "查看林知微的记录") && strings.Contains(f.Text, "筛选工具记录") && strings.Contains(f.Text, "回读工具结果")
		},
		"回顾": func(f activityFact) bool { return f.Count == 1 && strings.Contains(f.Text, "白板") },
	}
	for label, check := range wantFacts {
		if !slices.ContainsFunc(first.Facts, func(f activityFact) bool { return f.Label == label && check(f) }) {
			t.Fatalf("缺少或错误的 %s 摘要: %+v", label, first.Facts)
		}
	}

	// 梁野跑完并导出文件、发出最终三连发结论；卡片应继续排第一，且摘录切到最新批次首条。
	finishLive()
	if _, err := s.db.Exec(`UPDATE tool_runs SET status='succeeded',result='{"exit_code":0,"stdout":"ok"}' WHERE id='tool_ws_2'`); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordTool(ToolRun{ID: "tool_export", WorkID: w.ID, ConversationID: group.ID, MemberID: liang.ID, Name: "workspace", Arguments: json.RawMessage(`{"action":"export","path":"Go-social.xlsx"}`), Result: `{"name":"Go-social.xlsx","path":"Go-social.xlsx","url":"/api/workspace-files/tool_export"}`, Status: "succeeded", CreatedAt: "2026-12-24T16:53:52Z"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Guard(group.ID, group.Revision, func(tx *sql.Tx) error {
		for _, m := range []Message{
			{ID: "msg_final", Body: "重查完了。核心结论在这里。", CreatedAt: "2026-12-24T16:54:42.100Z"},
			{ID: "msg_final_2", Body: "第二段筛选细节。", CreatedAt: "2026-12-24T16:54:42.200Z"},
			{ID: "msg_final_3", Body: "第三段尾部补充。", CreatedAt: "2026-12-24T16:54:42.300Z"},
		} {
			m.workID, m.ConversationID, m.AuthorID = w.ID, group.ID, liang.ID
			if err := insertMessage(tx, m); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`DELETE FROM action_checkpoints WHERE work_id=? AND member_id=?`, w.ID, liang.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE work SET status='done' WHERE id=?`, w.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO participation VALUES(?,?,?,?,?,?)`, w.ID, liang.ID, "act", "已完成调研", true, "2026-12-24T16:55:00Z")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	r = preferenceRequest(h, http.MethodGet, path, nil)
	page.Entries = nil
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &page) != nil || len(page.Entries) != 2 {
		t.Fatalf("完成后列表异常: %d %s", r.Code, r.Body)
	}
	done := page.Entries[0]
	if done.MemberID != liang.ID || done.At != "2026-12-24T16:54:42.300Z" || done.Running || done.Status != "已回复" {
		t.Fatalf("完成后梁野未保持顶部或状态未收敛: %+v", done)
	}
	if !slices.ContainsFunc(done.Facts, func(f activityFact) bool { return f.Label == "导出文件" && f.Text == "Go-social.xlsx" }) {
		t.Fatalf("完成后未展示导出文件: %+v", done.Facts)
	}
	if !slices.ContainsFunc(done.Facts, func(f activityFact) bool {
		return f.Label == "回复" && f.MessageExcerpt && f.Text == "重查完了。核心结论在这里。" && f.More == "共 4 条"
	}) {
		t.Fatalf("多批次回复摘录未取最新批次首条: %+v", done.Facts)
	}
	detailReq := preferenceRequest(h, http.MethodGet, path+"/"+w.ID+"?member="+liang.ID, nil)
	if detailReq.Code != 200 || !strings.Contains(detailReq.Body.String(), "绝密长输出") || !strings.Contains(detailReq.Body.String(), "secret_col") {
		t.Fatalf("详情应保留完整工具回执以供技术细节查看: %d %s", detailReq.Code, detailReq.Body)
	}
}

func TestActivityShowsThinkingBeforeToolsAndMatchesByWorkID(t *testing.T) {
	s, _, liang := fixture(t)
	group, err := s.CreateConversation("思考测试群", "group", []string{liang.ID}, 0)
	if err != nil {
		t.Fatal(err)
	}
	// 场景 1：梁野已进入正式思考并有断点，但尚未发消息、也未调用任何工具。
	wChat := Work{ID: "work_chat_thinking", ConversationID: group.ID, Kind: "chat", Status: "running", CreatedAt: "2026-12-25T01:00:00Z"}
	wResearch := Work{ID: "work_research_other", ConversationID: group.ID, MemberID: liang.ID, Kind: "research", Status: "running", CreatedAt: "2026-12-25T01:00:05Z"}
	if err := s.Guard(group.ID, group.Revision, func(tx *sql.Tx) error {
		if err := insertWork(tx, wChat); err != nil {
			return err
		}
		return insertWork(tx, wResearch)
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.saveAction(actionCheckpoint{ID: "msg_cp_think", WorkID: wChat.ID, MemberID: liang.ID, Revision: group.Revision}); err != nil {
		t.Fatal(err)
	}

	e := NewEngine(s, nil, testConfig())
	// 实时活动只绑定到 wResearch，不应串到 wChat 上；排序和展示时间沿用持久化工作时间，不随思考起止跳动。
	finishResearch := e.beginActivity(Activity{WorkID: wResearch.ID, ConversationID: group.ID, MemberID: liang.ID, Kind: "think", Label: "正在整理思路"})
	defer finishResearch()
	h := NewHandler(e)

	r := preferenceRequest(h, http.MethodGet, "/api/conversations/"+group.ID+"/activity", nil)
	var page struct{ Entries []activityEntry }
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &page) != nil || len(page.Entries) != 2 {
		t.Fatalf("仅有断点或实时思考时也应出现行动卡片: %d %s", r.Code, r.Body)
	}
	byWork := map[string]activityEntry{}
	for _, entry := range page.Entries {
		byWork[entry.WorkID] = entry
	}
	if got := byWork[wChat.ID]; !got.Running || got.Status != "进行中" || got.Title != "进行中" || got.At != wChat.CreatedAt {
		t.Fatalf("只有断点的聊天工作不应串用另一项工作的实时标签: %+v", got)
	}
	if got := byWork[wResearch.ID]; !got.Running || got.Status != "正在整理思路" || got.At != wResearch.CreatedAt {
		t.Fatalf("按 WorkID 绑定的实时思考卡片状态或持久化时间不对: %+v", got)
	}
}

func TestActivityThinkingDoesNotShiftPersistentOrder(t *testing.T) {
	s, _, liang := fixture(t)
	group, err := s.CreateConversation("单调排序群", "group", []string{liang.ID}, 0)
	if err != nil {
		t.Fatal(err)
	}
	// 08:00 搜过网页；08:10 群里发生了更新的行动；随后 08:00 的工作继续思考但最终不再发消息。
	wEarly := Work{ID: "work_early_search", ConversationID: group.ID, MemberID: liang.ID, Kind: "research", Status: "running", CreatedAt: "2026-12-25T07:59:00Z"}
	wNewer := Work{ID: "work_newer_reply", ConversationID: group.ID, Kind: "chat", Status: "done", CreatedAt: "2026-12-25T08:09:50Z"}
	if err := s.Guard(group.ID, group.Revision, func(tx *sql.Tx) error {
		if err := insertWork(tx, wEarly); err != nil {
			return err
		}
		if err := insertWork(tx, wNewer); err != nil {
			return err
		}
		return insertMessage(tx, Message{ID: "msg_newer", workID: wNewer.ID, ConversationID: group.ID, AuthorID: liang.ID, Body: "后面的新消息", CreatedAt: "2026-12-25T08:10:00Z"})
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordTool(ToolRun{ID: "tool_early_search", WorkID: wEarly.ID, ConversationID: group.ID, MemberID: liang.ID, Name: "search", Arguments: json.RawMessage(`{"query":"早先搜索"}`), Result: `{}`, Status: "succeeded", CreatedAt: "2026-12-25T08:00:00Z"}); err != nil {
		t.Fatal(err)
	}

	e := NewEngine(s, nil, testConfig())
	finishThink := e.beginActivity(Activity{WorkID: wEarly.ID, ConversationID: group.ID, MemberID: liang.ID, Kind: "think", Label: "正在思考"})
	h := NewHandler(e)

	// 思考中：实时状态显示“正在思考”，但排序和时间戳仍按持久化搜索时间 08:00，排在 08:10 之后。
	r := preferenceRequest(h, http.MethodGet, "/api/conversations/"+group.ID+"/activity", nil)
	var page struct{ Entries []activityEntry }
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &page) != nil || len(page.Entries) != 2 {
		t.Fatalf("思考中列表异常: %d %s", r.Code, r.Body)
	}
	if page.Entries[0].WorkID != wNewer.ID || page.Entries[1].WorkID != wEarly.ID || !page.Entries[1].Running || page.Entries[1].Status != "正在思考" || page.Entries[1].At != "2026-12-25T08:00:00Z" {
		t.Fatalf("实时思考不应改变持久化排序位置或时间: %+v", page.Entries)
	}

	// 思考结束且无新消息/工具：状态收尾，位置和时间仍稳定停在 08:00，不会回退丢卡。
	finishThink()
	if _, err := s.db.Exec(`UPDATE work SET status='done' WHERE id=?`, wEarly.ID); err != nil {
		t.Fatal(err)
	}
	r = preferenceRequest(h, http.MethodGet, "/api/conversations/"+group.ID+"/activity", nil)
	page.Entries = nil
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &page) != nil || len(page.Entries) != 2 {
		t.Fatalf("思考结束后列表异常: %d %s", r.Code, r.Body)
	}
	if page.Entries[0].WorkID != wNewer.ID || page.Entries[1].WorkID != wEarly.ID || page.Entries[1].Running || page.Entries[1].At != "2026-12-25T08:00:00Z" {
		t.Fatalf("思考结束后排序位置或时间发生变化: %+v", page.Entries)
	}
}

func TestActivityShowsRunningSearchReadImageParamsAndMissingToolContracts(t *testing.T) {
	s, _, liang := fixture(t)
	groupA, err := s.CreateConversation("主群", "group", []string{liang.ID}, 0)
	if err != nil {
		t.Fatal(err)
	}
	groupB, err := s.CreateConversation("另一个群", "group", []string{liang.ID}, 0)
	if err != nil {
		t.Fatal(err)
	}

	// 场景 2：先回复「我去看看」，接着正在搜网页、批量读网页、生图。
	src := userMessage(groupA, "帮我看看 Go 就业现状")
	wLive := Work{ID: "work_live_search", ConversationID: groupA.ID, Kind: "chat", SourceID: src.ID, Status: "running", CreatedAt: "2026-12-25T01:10:00Z"}
	if err := s.Guard(groupA.ID, groupA.Revision, func(tx *sql.Tx) error {
		if err := insertMessage(tx, src); err != nil {
			return err
		}
		if err := insertWork(tx, wLive); err != nil {
			return err
		}
		return insertMessage(tx, Message{ID: "msg_go_look", workID: wLive.ID, ConversationID: groupA.ID, AuthorID: liang.ID, Body: "我去看看", CreatedAt: "2026-12-25T01:10:02Z"})
	}); err != nil {
		t.Fatal(err)
	}
	for _, run := range []ToolRun{
		{ID: "tool_run_search", Name: "web", Arguments: json.RawMessage(`{"type":"search","query":"Go 程序员就业现状 2026"}`), Status: "running", Result: `{}`, CreatedAt: "2026-12-25T01:10:05Z"},
		{ID: "tool_run_batch_read", Name: "web", Arguments: json.RawMessage(`{"urls":["https://v2ex.com/t/1259419"]}`), Status: "running", Result: `{}`, CreatedAt: "2026-12-25T01:10:06Z"},
		{ID: "tool_run_img", Name: "generate_image", Arguments: json.RawMessage(`{"prompt":"Go 岗位城市分布图"}`), Status: "running", Result: `{}`, CreatedAt: "2026-12-25T01:10:07Z"},
	} {
		run.WorkID, run.ConversationID, run.MemberID = wLive.ID, groupA.ID, liang.ID
		if err := s.RecordTool(run); err != nil {
			t.Fatal(err)
		}
	}

	// 场景 3：search_capabilities、跨群 recall/external_recall、新版 remember (changes)、chat_card。
	wCap := Work{ID: "work_cap", ConversationID: groupA.ID, Kind: "chat", Status: "done", CreatedAt: "2026-12-25T01:05:00Z"}
	wCrossRecall := Work{ID: "work_cross_recall", ConversationID: groupA.ID, Kind: "chat", Status: "done", CreatedAt: "2026-12-25T01:06:00Z"}
	wRemember := Work{ID: "work_remember_new", ConversationID: groupA.ID, Kind: "chat", Status: "done", CreatedAt: "2026-12-25T01:07:00Z"}
	wCard := Work{ID: "work_chat_card", ConversationID: groupA.ID, Kind: "chat", Status: "done", CreatedAt: "2026-12-25T01:08:00Z"}
	if err := s.Guard(groupA.ID, groupA.Revision, func(tx *sql.Tx) error {
		for _, w := range []Work{wCap, wCrossRecall, wRemember, wCard} {
			if err := insertWork(tx, w); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, run := range []ToolRun{
		{ID: "tool_cap", WorkID: wCap.ID, Name: "search_capabilities", Arguments: json.RawMessage(`{"query":"Excel 表格","kind":"skill"}`), Result: `{"items":[]}`, Status: "succeeded", CreatedAt: "2026-12-25T01:05:01Z"},
		{ID: "tool_cross_rec", WorkID: wCrossRecall.ID, Name: "recall", Arguments: json.RawMessage(asJSON(map[string]any{"conversation_id": groupB.ID, "types": []string{"message"}})), Result: `{"records":[]}`, Status: "succeeded", CreatedAt: "2026-12-25T01:06:01Z"},
		{ID: "tool_cross_ext", WorkID: wCrossRecall.ID, Name: "external_recall", Arguments: json.RawMessage(asJSON(map[string]any{"conversation_id": groupB.ID, "id": "tool_old"})), Result: `{"records":[]}`, Status: "succeeded", CreatedAt: "2026-12-25T01:06:02Z"},
		{ID: "tool_rem_new", WorkID: wRemember.ID, Name: "remember", Arguments: json.RawMessage(`{"changes":[{"action":"upsert","body":"希望行动面板简洁清晰，不要像管理后台。","kind":"stated"}]}`), Result: `{"changes":[{"id":"understanding_1","action":"upsert","revision":1,"kind":"stated"}]}`, Status: "succeeded", CreatedAt: "2026-12-25T01:07:01Z"},
		{ID: "tool_card_poll", WorkID: wCard.ID, Name: "chat_card", Arguments: json.RawMessage(`{"kind":"poll","text":"周末去哪玩","options":["爬山","看展"]}`), Result: `{"message_id":"msg_poll_1","kind":"poll"}`, Status: "succeeded", CreatedAt: "2026-12-25T01:08:01Z"},
	} {
		run.ConversationID, run.MemberID = groupA.ID, liang.ID
		if err := s.RecordTool(run); err != nil {
			t.Fatal(err)
		}
	}

	e := NewEngine(s, nil, testConfig())
	finishSearch := e.beginActivity(Activity{WorkID: wLive.ID, ConversationID: groupA.ID, MemberID: liang.ID, Kind: "tools", Label: "正在搜索网页"})
	defer finishSearch()
	h := NewHandler(e)

	r := preferenceRequest(h, http.MethodGet, "/api/conversations/"+groupA.ID+"/activity", nil)
	var page struct{ Entries []activityEntry }
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &page) != nil || len(page.Entries) != 5 {
		t.Fatalf("五项真实行动均应出现在行动列表: %d %s", r.Code, r.Body)
	}
	byWork := map[string]activityEntry{}
	for _, entry := range page.Entries {
		byWork[entry.WorkID] = entry
	}

	live := byWork[wLive.ID]
	if !live.Running || live.Status != "正在搜索网页" {
		t.Fatalf("运行中搜索状态不对: %+v", live)
	}
	for label, check := range map[string]func(activityFact) bool{
		"搜索":   func(f activityFact) bool { return f.Count == 0 && f.More == "进行中" && f.Text == "Go 程序员就业现状 2026" },
		"阅读":   func(f activityFact) bool { return f.Count == 0 && f.More == "进行中" && f.Text == "v2ex.com/t/1259419" },
		"生成图片": func(f activityFact) bool { return f.More == "进行中" && f.Text == "Go 岗位城市分布图" },
	} {
		if !slices.ContainsFunc(live.Facts, func(f activityFact) bool { return f.Label == label && check(f) }) {
			t.Fatalf("运行中缺少 %s 实际参数: %+v", label, live.Facts)
		}
	}

	if capEntry := byWork[wCap.ID]; capEntry.Title != "查找工具与技能" || !slices.ContainsFunc(capEntry.Facts, func(f activityFact) bool {
		return f.Label == "查找能力" && f.Count == 1 && f.Text == "Excel 表格"
	}) {
		t.Fatalf("search_capabilities 未正确展示: %+v", capEntry)
	}
	if recEntry := byWork[wCrossRecall.ID]; !slices.ContainsFunc(recEntry.Facts, func(f activityFact) bool {
		return f.Label == "回顾" && f.Count == 1 && f.Text == "聊天消息"
	}) || !slices.ContainsFunc(recEntry.Facts, func(f activityFact) bool {
		return f.Label == "核对材料" && f.Count == 1 && f.Text == "回读工具结果"
	}) {
		t.Fatalf("跨群 recall / external_recall 被误过滤: %+v", recEntry)
	}
	if remEntry := byWork[wRemember.ID]; remEntry.Title != "更新关于我" || !slices.ContainsFunc(remEntry.Facts, func(f activityFact) bool {
		return f.Label == "关于我" && strings.Contains(f.Text, "希望行动面板简洁清晰")
	}) {
		t.Fatalf("新版 remember (changes) 回执未接入: %+v", remEntry)
	}
	if cardEntry := byWork[wCard.ID]; cardEntry.Title != "发起投票" || !slices.ContainsFunc(cardEntry.Facts, func(f activityFact) bool {
		return f.Label == "发起投票" && f.Text == "周末去哪玩"
	}) {
		t.Fatalf("chat_card 未正确展示: %+v", cardEntry)
	}
}
