package dropby

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"drop_by/internal/dropby/tools/chat"
)

// 经角色真实工具入口拿完整回执，创建、编辑和个人选择都由执行身份决定。
func boardCall(t *testing.T, e *Engine, c Conversation, m Member, w Work, args map[string]any) boardView {
	t.Helper()
	var b boardView
	if err := json.Unmarshal(openingTool(t, e, c, m, w, toolCall("whiteboard", args)), &b); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestWhiteboardSharedEditingAndHistory(t *testing.T) {
	s, c, ms := groupWithMembers(t, 2)
	e := NewEngine(s, nil, testConfig())
	a, b := ms[0], ms[1]
	w := addWork(t, s, c, a, "chat")
	h := NewHandler(e)
	events, stop := e.Hub.Subscribe()
	defer stop()
	// 同次创建恢复时只能有一块白板。提交长正文、修改和关系时都不写群消息或改变聊天修订号。
	body := strings.Repeat("共同约定\n", 10000) + "旧分工"
	create := toolCall("whiteboard", map[string]any{"action": "create", "title": "共同创作", "content": body})
	first := openingTool(t, e, c, a, w, create)
	if string(first) != string(openingTool(t, e, c, a, w, create)) {
		t.Fatal("恢复时重复创建")
	}
	var v1 boardView
	if err := json.Unmarshal(first, &v1); err != nil || v1.Version != 1 || v1.Content != body || v1.Phase != "planning" {
		t.Fatal("创建丢失正文或版本", err)
	}
	if !v1.Participating || !slices.Equal(v1.Participants, []string{a.ID}) {
		t.Fatal("创建者没有默认参与")
	}
	other := boardCall(t, e, c, a, w, map[string]any{"action": "create", "title": "阅读页面", "participating": false, "following": true})
	if other.ID == v1.ID || other.Participating || !other.Following {
		t.Fatal("不同白板或关系混淆")
	}
	v2 := boardCall(t, e, c, b, w, map[string]any{"action": "edit", "id": v1.ID, "version": 1, "phase": "in_progress", "status": "等校对", "edits": []map[string]string{{"old_text": "旧分工", "new_text": "新分工"}}})
	if v2.Version != 2 || v2.Editor != b.ID || !strings.HasSuffix(v2.Content, "新分工") {
		t.Fatal("局部编辑未落盘")
	}
	if !v2.Participating || len(v2.Participants) != 2 || !slices.Contains(v2.Participants, a.ID) || !slices.Contains(v2.Participants, b.ID) {
		t.Fatal("保存后应同时保留创建者和编辑者", v2.Participants)
	}
	// 本人与同伴同时写。旧版本冲突不能覆盖别人的修改。部分替换失败也不能只改状态。
	postBoard := func(args map[string]any, code int) string {
		t.Helper()
		res := preferenceRequest(h, http.MethodPost, "/api/whiteboards", args)
		if res.Code != code {
			t.Fatalf("HTTP %d %s", res.Code, clip(res.Body.String(), 200))
		}
		return res.Body.String()
	}
	postBoard(map[string]any{"action": "edit", "id": v1.ID, "version": 1, "content": "过期"}, 409)
	postBoard(map[string]any{"action": "edit", "id": v1.ID, "version": 2, "status": "失效", "edits": []map[string]string{{"old_text": "不存在", "new_text": "不应写入"}}}, 400)
	var followed boardView
	if err := json.Unmarshal([]byte(postBoard(map[string]any{"action": "follow", "id": v1.ID}, 200)), &followed); err != nil || followed.Participating || !followed.Following {
		t.Fatal("编辑失败或仅关注不应加入", err)
	}
	list := postBoard(map[string]any{"action": "list", "phase": "in_progress", "following": true, "query": "新分工"}, 200)
	if !strings.Contains(list, "等校对") || strings.Contains(list, "共同约定") || strings.Contains(list, other.ID) {
		t.Fatal("目录错误", clip(list, 300))
	}
	// 人的关注不可从群白板读出，整篇替换与历史都保留真实修改人。
	edited := postBoard(map[string]any{"action": "edit", "id": v1.ID, "version": 2, "content": body + "新尾部", "phase": "completed"}, 200)
	var saved boardView
	if err := json.Unmarshal([]byte(edited), &saved); err != nil || !strings.HasSuffix(saved.Content, "新尾部") || !saved.Participating || !saved.Following {
		t.Fatal("真人保存应保留长正文和关注，并默认参与", err)
	}
	old := boardCall(t, e, c, b, w, map[string]any{"action": "read", "id": v1.ID, "version": 2, "history": true})
	if old.Content != v2.Content || len(old.History) != 3 || old.History[0].Editor != "user" || old.Following {
		t.Fatal("历史或私有关注错误")
	}
	if active, err := s.sceneBoards(c, a.ID); err != nil || len(active) != 1 || active[0].ID != other.ID {
		t.Fatal("已完结白板仍主动加载", err)
	}
	postBoard(map[string]any{"action": "edit", "id": v1.ID, "version": 3, "phase": "in_progress"}, 200)
	if active, err := s.sceneBoards(c, a.ID); err != nil || len(active) != 2 || active[0].Version != 4 {
		t.Fatal("重新开启后参与关系丢失", err)
	}
	var n int
	if err := s.db.QueryRow("SELECT (SELECT count(*) FROM work)+(SELECT count(*) FROM messages)+(SELECT count(*) FROM artifacts)").Scan(&n); err != nil || n != 1 || len(events) > 0 {
		t.Fatalf("白板触发新工作、消息、产物或群通知 %d %d %v", n, len(events), err)
	}
}

func TestWhiteboardRejoinOnEdit(t *testing.T) {
	s, c, ms := groupWithMembers(t, 2)
	e := NewEngine(s, nil, testConfig())
	m := ms[0]
	w := addWork(t, s, c, m, "chat")
	board := boardCall(t, e, c, m, w, map[string]any{"action": "create", "title": "合写", "following": true})

	// 退出不影响关注。即使只改进度，再次保存也会默认加入。
	left := boardCall(t, e, c, m, w, map[string]any{"action": "participate", "id": board.ID, "participating": false})
	if left.Participating || !left.Following {
		t.Fatal("退出参与应保留关注")
	}
	joined := boardCall(t, e, c, m, w, map[string]any{"action": "edit", "id": board.ID, "version": 1, "status": "待校对"})
	if !joined.Participating || !joined.Following {
		t.Fatal("退出后再次编辑应默认参与")
	}
	// 随编辑明确退出时，从同伴视角回读，确认改动已保存且公开名单同步更新。
	boardCall(t, e, c, m, w, map[string]any{"action": "edit", "id": board.ID, "version": 2, "title": "合写定稿", "participating": false})
	view := boardCall(t, e, c, ms[1], w, map[string]any{"action": "read", "id": board.ID})
	if view.Title != "合写定稿" || len(view.Participants) != 0 {
		t.Fatal("明确不参与时应只保存修改", view)
	}
}

func TestWhiteboardAsWorkMaterial(t *testing.T) {
	for _, kind := range []string{"followup", "exploration"} {
		t.Run(kind, func(t *testing.T) {
			s, c, members := groupWithMembers(t, 2)
			a, b := members[0], members[1]
			e := NewEngine(s, nil, testConfig())
			parent := addWork(t, s, c, a, "chat")
			board := boardCall(t, e, c, a, parent, map[string]any{"action": "create", "title": "校对", "status": "等初稿", "content": "第一版约定", "participating": false})

			// 同一项工作既要知道最新进度，也要核对最初约定。两种引用不能提前合并。
			refs := []workSourceRef{{ID: board.ID}, {ID: board.ID, Version: 1}}
			reply := openingTool(t, e, c, a, parent, toolCall("schedule_work", map[string]any{
				"action": "create", "kind": kind, "instruction": "核对交接", "delay_seconds": 60, "context_sources": refs,
			}))
			var scheduled struct {
				ID string `json:"work_id"`
			}
			if err := json.Unmarshal(reply, &scheduled); err != nil {
				t.Fatal(err)
			}
			task, err := s.ReadWork(c.ID, scheduled.ID)
			if err != nil || !slices.Equal(task.ContextSources, refs) {
				t.Fatal(task, err)
			}

			// 同伴在开工前完结白板。此时普通现场不再展示它，工作材料仍可按版本打开。
			latest := boardCall(t, e, c, b, parent, map[string]any{"action": "edit", "id": board.ID, "version": 1,
				"phase": "completed", "status": "已交付", "content": strings.Repeat("校对记录", 2000) + "最终约定"})
			called := false
			engine := NewEngine(s, modelFunc(func(_ context.Context, ms []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
				called = true
				req, _ := memberRequestMessages(ms)
				var cause struct {
					Sources []workMaterial `json:"context_sources"`
				}
				if err := json.Unmarshal([]byte(strings.TrimPrefix(req[len(req)-1].Content, actionCausePrefix)), &cause); err != nil || len(cause.Sources) != 2 {
					t.Fatal(cause, err)
				}
				for i, want := range []boardView{latest, board} {
					got := cause.Sources[i]
					if got.Kind != "whiteboard" || got.ReadWith != "whiteboard" || got.ID != want.ID || got.Room != c.ID ||
						got.Version != want.Version || got.Title != want.Title || got.Phase != want.Phase || got.Status != want.Status || got.Author != want.Editor {
						t.Fatalf("引用与原板不符 %+v", got)
					}
					read := boardCall(t, e, c, a, task, map[string]any{"action": "read", "id": got.ID, "version": got.Version})
					if read.Content != want.Content || read.Participating || read.Following {
						t.Fatal("回读正文或本人关系不符")
					}
				}
				return jsonReply(Outcome{Outcome: "核对完毕"}), nil
			}), testConfig())
			if _, err := engine.memberAction(t.Context(), c, a, task); err != nil || !called {
				t.Fatal("未收到工作材料", err)
			}

			// 持有 ID 不能绕过群成员资格，引用不存在的历史版也不能退回最新版。
			if _, err := s.selectWorkSources(t.Context(), "member_outside", refs); err == nil {
				t.Fatal("群外成员选中了白板")
			}
			if _, err := s.selectWorkSources(t.Context(), a.ID, []workSourceRef{{ID: board.ID, Version: 3}}); err == nil {
				t.Fatal("不存在的版本被接受")
			}
		})
	}
}

func TestWhiteboardDecisionAndLiveContext(t *testing.T) {
	s, c, ms := groupWithMembers(t, 3)
	a, b, observer := ms[0], ms[1], ms[2]
	w := addWork(t, s, c, a, "chat")
	e := NewEngine(s, nil, testConfig())
	board := boardCall(t, e, c, a, w, map[string]any{"action": "create", "title": "接力", "content": "等同伴保存", "status": "正在核对", "participating": true, "following": true})
	boardCall(t, e, c, b, w, map[string]any{"action": "follow", "id": board.ID})
	boardCall(t, e, c, b, w, map[string]any{"action": "create", "title": "另一个项目"})
	// 同一条群消息，三个人获得不同信息。实际快速判断继续只返回 join，不带工具。
	msg := userMessage(c, "还有一个新想法")
	if err := s.Publish(msg, c.Revision); err != nil {
		t.Fatal(err)
	}
	for _, person := range []Member{a, b, observer} {
		e.Model = groupTestModel(func(_ context.Context, ms []ChatMessage, defs []ToolDefinition, _ bool) (ChatMessage, error) {
			raw := ms[1].Content
			wantBody := 0
			if person.ID == a.ID {
				wantBody = 1
			}
			if len(defs) != 0 || !strings.Contains(ms[0].Content, "想说点什么，或做点什么") || !strings.Contains(raw, msg.Body) || !strings.Contains(raw, "另一个项目") || strings.Count(raw, "等同伴保存") != wantBody || !strings.Contains(raw, "正在核对") {
				t.Fatal(person.ID, raw)
			}
			return jsonReply(map[string]bool{"join": person.ID == a.ID}), nil
		})
		if join, err := e.groupInterest(t.Context(), c, person, w, 0, 1); err != nil || join != (person.ID == a.ID) {
			t.Fatal(join, err)
		}
	}
	// 第一次正式思考尚未结束，同伴已改板。下一次工具往返交付最新版，原现场只出现一次。
	calls := 0
	e.Model = modelFunc(func(_ context.Context, ms []ChatMessage, defs []ToolDefinition, _ bool) (ChatMessage, error) {
		calls++
		raw := asJSON(ms)
		if !strings.Contains(asJSON(defs), "whiteboard") || strings.Contains(raw, "conversation.responsibilities") || strings.Contains(asJSON(defs), "suspend_current") {
			t.Fatal("新工具或提示词错误")
		}
		switch calls {
		case 1:
			if !strings.Contains(raw, "等同伴保存") {
				t.Fatal("正式行动没看到白板")
			}
			boardCall(t, e, c, b, w, map[string]any{"action": "edit", "id": board.ID, "version": 1, "content": "现在可以接力"})
			return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{toolCall("read_conversation", map[string]any{"conversation_id": c.ID, "include_members": true})}}, nil
		case 2:
			if strings.Count(raw, "现在可以接力") != 1 || strings.Contains(raw, "等同伴保存") || !strings.Contains(ms[len(ms)-1].Content, b.Profile) {
				t.Fatal("同伴改动未替换原现场或未交付公开资料")
			}
			return jsonReply(Outcome{Outcome: "可以继续"}), nil
		default:
			t.Fatal("多余唤醒")
		}
		return ChatMessage{}, nil
	})
	if _, err := e.memberAction(t.Context(), c, a, w); err != nil || calls != 2 {
		t.Fatal(calls, err)
	}
	// 个人活动获得跨群近况，按需才读正文。
	own, _ := s.personalConversation(a.ID)
	private := addWork(t, s, own, a, "explore")
	e.Model = modelFunc(func(_ context.Context, ms []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		raw := asJSON(ms)
		if !strings.Contains(raw, "正在核对") || strings.Contains(raw, "现在可以接力") || strings.Contains(raw, "另一个项目") {
			t.Fatal("个人活动默认信息不符合关系")
		}
		return jsonReply(Outcome{}), nil
	})
	if _, err := e.memberAction(t.Context(), own, a, private); err != nil {
		t.Fatal(err)
	}
}

func TestWhiteboardMembershipAndRecall(t *testing.T) {
	s, c, ms := groupWithMembers(t, 2)
	a, b := ms[0], ms[1]
	e := NewEngine(s, nil, testConfig())
	w := addWork(t, s, c, a, "chat")
	room, err := s.CreateConversation("另外的群", "group", []string{a.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := e.Tools.Execute(t.Context(), c, a, w, toolCall("whiteboard", map[string]any{"action": "create", "conversation_id": room.ID, "title": "外群项目", "following": true}))
	var receipt struct {
		ID     string `json:"tool_run_id"`
		Result boardView
	}
	if err != nil || json.Unmarshal([]byte(raw), &receipt) != nil || receipt.Result.ID == "" {
		t.Fatal(raw, err)
	}
	// 在群内查询或创建别处的白板，不让回执或列表把个人关注、外群内容泄露给同伴。
	for _, call := range []ToolCall{toolCall("external_recall", map[string]any{"id": receipt.ID}), toolCall("whiteboard", map[string]any{"id": receipt.Result.ID, "action": "read"}), toolCall("whiteboard", map[string]any{"id": receipt.Result.ID, "action": "edit", "version": 1, "title": "尝试改名"})} {
		result, err := e.Tools.Execute(t.Context(), c, b, w, call)
		if err != nil || !strings.Contains(result, `"status":"failed"`) || strings.Contains(result, "外群项目") {
			t.Fatal(result, err)
		}
	}
	for _, m := range ms {
		list := openingTool(t, e, c, m, w, toolCall("whiteboard", map[string]any{"action": "list", "conversation_id": "", "following": true}))
		if strings.Contains(string(list), "外群项目") != (m.ID == a.ID) {
			t.Fatal(string(list))
		}
	}
}

func TestScheduleWorkManagementAndRecall(t *testing.T) {
	s, c, ms := groupWithMembers(t, 2)
	a, b := ms[0], ms[1]
	e := NewEngine(s, nil, testConfig())
	parent := addWork(t, s, c, a, "chat")
	// 通过正式工具入口预约。暂停后仍可看和撤销，不能另开研究或代替别人撤销。
	create := map[string]any{"action": "create", "kind": "followup", "instruction": "明天看回复", "delay_seconds": 86400}
	openingTool(t, e, c, a, parent, toolCall("schedule_work", create))
	job := childWork(t, s, parent.ID)
	c.ResearchPaused = true
	list := openingTool(t, e, c, b, parent, toolCall("schedule_work", map[string]any{"action": "list", "member_id": a.ID, "limit": 1}))
	var plans struct {
		Work []Work `json:"work"`
	}
	if json.Unmarshal(list, &plans) != nil || len(plans.Work) != 1 || plans.Work[0].ID != job.ID {
		t.Fatal(string(list))
	}
	cancel := map[string]any{"action": "cancel", "id": job.ID}
	for _, tc := range []struct {
		m    Member
		args map[string]any
	}{{b, cancel}, {a, create}} {
		raw, err := e.Tools.Execute(t.Context(), c, tc.m, parent, toolCall("schedule_work", tc.args))
		if err != nil || !strings.Contains(raw, `"status":"failed"`) {
			t.Fatal(err, raw)
		}
	}
	openingTool(t, e, c, a, parent, toolCall("schedule_work", cancel))
	for _, id := range []string{job.ID, parent.ID} {
		var actual struct{ Work Work }
		raw := openingTool(t, e, c, b, parent, toolCall("recall", map[string]any{"id": id}))
		if json.Unmarshal(raw, &actual) != nil || actual.Work.ID != id || id == job.ID && actual.Work.Status != "stopped" {
			t.Fatal(string(raw))
		}
	}
}

// 让真实群聊调度处理一次真人插话、一次同伴交接。模型替身只给出选择，
// 检查没有登记等待或后台工作的情况下，成员可以接手修改白板而不发气泡。
func TestWhiteboardHandoffWithoutPolling(t *testing.T) {
	s, c, ms := groupWithMembers(t, 2)
	a, b := ms[0], ms[1]
	seed := addWork(t, s, c, b, "research")
	e := NewEngine(s, nil, testConfig())
	board := boardCall(t, e, c, b, seed, map[string]any{"action": "create", "title": "校对", "participating": true, "content": "等同伴核对后接手"})
	if _, err := s.db.Exec("UPDATE work SET status='done' WHERE id=?", seed.ID); err != nil {
		t.Fatal(err)
	}
	var judgments, actions int
	e.Model = groupTestModel(func(ctx context.Context, ms []ChatMessage, defs []ToolDefinition, _ bool) (ChatMessage, error) {
		actor := ctx.Value(usageCallKey{}).(usageCall).member
		if sceneFromContext(ctx) == sceneQuickDecision {
			if actor != b.ID {
				return jsonReply(map[string]bool{"join": false}), nil
			}
			judgments++
			if len(defs) > 0 || !strings.Contains(ms[1].Content, "等同伴核对后接手") {
				t.Error("没有带上协作约定")
			}
			return jsonReply(map[string]bool{"join": strings.Contains(ms[1].Content, "已经核对好")}), nil
		}
		if actor != b.ID {
			t.Error("不应为其他人自动派工")
		}
		actions++
		if actions == 1 {
			return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{toolCall("whiteboard", map[string]any{"action": "edit", "id": board.ID, "version": 1, "content": "开始排版", "status": "已接手"})}}, nil
		}
		return jsonReply(Outcome{Outcome: "已接手"}), nil
	})
	// 两条真实消息分别到达，第二条是普通同伴发言，没有显式点名或专用回应字段。
	for i, body := range []string{"换个字体怎么样？", "已经核对好，可以继续了。"} {
		msg := userMessage(c, body)
		if i == 1 {
			msg.AuthorID = a.ID
		}
		if err := s.Publish(msg, c.Revision); err != nil {
			t.Fatal(err)
		}
		w := addWork(t, s, c, b, "chat")
		if err := e.process(t.Context(), w); err != nil {
			t.Fatal(err)
		}
		if judgments != i+1 || actions != i*2 {
			t.Fatalf("第 %d 条后判断 %d 次，正式请求 %d 次", i+1, judgments, actions)
		}
		// 无新消息时再次调度，白板更新不会让本人或同伴重复判断。
		if err := e.process(t.Context(), w); err != nil {
			t.Fatal(err)
		}
	}
	var count int
	if err := s.db.QueryRow("SELECT (SELECT count(*) FROM messages)+(SELECT count(*) FROM work)").Scan(&count); err != nil || count != 5 || judgments != 2 || actions != 2 {
		t.Fatal(count, judgments, actions, err)
	}
	got := boardCall(t, e, c, b, seed, map[string]any{"action": "read", "id": board.ID})
	if got.Status != "已接手" || got.Version != 2 {
		t.Fatal("协作更新未保存")
	}
}

// 在重启前后沿用同一调用号。老库中的委托人仍可追溯，但研究成功和失败都不会再生成自动复看。
func TestWhiteboardReopenAndLegacyWork(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { s.Close() }()
	a := Member{ID: "member_a", Name: "阿岚", CreatedAt: now()}
	b := Member{ID: "member_b", Name: "小芽", CreatedAt: now()}
	for _, m := range []Member{a, b} {
		if err = s.AddMember(m); err != nil {
			t.Fatal(err)
		}
	}
	c, err := s.CreateConversation("重启测试", "group", []string{a.ID, b.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	w := addWork(t, s, c, b, "chat")
	e := NewEngine(s, nil, testConfig())
	create := toolCall("whiteboard", map[string]any{"action": "create", "title": "接力", "participating": true})
	original := openingTool(t, e, c, b, w, create)
	if _, err = s.db.Exec(`ALTER TABLE conversations ADD COLUMN coordinator_id TEXT NOT NULL DEFAULT '';
 UPDATE conversations SET coordinator_id='member_a';
 CREATE TABLE responsibilities(id TEXT,body TEXT);
 INSERT INTO responsibilities VALUES('old','此前的分工')`); err != nil {
		t.Fatal(err)
	}
	e.Tools.Close()
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	s = reopened
	c, err = s.Conversation(c.ID)
	if err != nil || strings.Contains(asJSON(c), "coordinator_id") || strings.Contains(asJSON(c), "responsibilities") {
		t.Fatal("仍在使用旧职责", c, err)
	}
	e = NewEngine(s, modelFunc(func(context.Context, []ChatMessage, []ToolDefinition, bool) (ChatMessage, error) {
		return jsonReply(Outcome{Outcome: "排版完成"}), nil
	}), testConfig())
	if replay := openingTool(t, e, c, b, w, create); string(replay) != string(original) {
		t.Fatal("重启后同一次创建没有复用回执")
	}
	if boards, err := s.sceneBoards(c, b.ID); err != nil || len(boards) != 1 || boards[0].Title != "接力" {
		t.Fatal(boards, err)
	}
	for _, status := range []string{"done", "failed"} {
		job := addWork(t, s, c, b, "research")
		if _, err := s.db.Exec("UPDATE work SET assigned_by=?,status='running' WHERE id=?", a.ID, job.ID); err != nil {
			t.Fatal(err)
		}
		job, err = s.ReadWork(c.ID, job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if status == "done" {
			if err = e.process(t.Context(), job); err != nil {
				t.Fatal(err)
			}
		} else if err = s.Finish(job, status, "模拟失败", time.Now()); err != nil {
			t.Fatal(err)
		}
		saved, err := s.ReadWork(c.ID, job.ID)
		if err != nil || saved.AssignedBy != a.ID || saved.Status != status {
			t.Fatal(saved, err)
		}
	}
	var records, callbacks int
	if err := s.db.QueryRow("SELECT (SELECT count(*) FROM responsibilities WHERE body='此前的分工'),(SELECT count(*) FROM work WHERE kind='revisit')").Scan(&records, &callbacks); err != nil || records != 1 || callbacks != 0 {
		t.Fatal(records, callbacks, err)
	}
}

// 真人与成员分享的是同一张白板。历史消息和恢复后的发送回执仍指向发言时那一版。
func TestBoardQuoteDelivery(t *testing.T) {
	s, c, ms := groupWithMembers(t, 2)
	e := NewEngine(s, nil, testConfig())
	h := NewHandler(e)
	m := ms[0]
	w := addWork(t, s, c, m, "chat")
	a := boardCall(t, e, c, m, w, map[string]any{"action": "create", "title": "配音", "status": "等初稿", "content": "只在打开时读取", "following": true})
	b := boardCall(t, e, c, m, w, map[string]any{"action": "create", "title": "宣传画"})
	share := map[string]any{"whiteboards": []string{a.ID, b.ID}}
	post := func(room string, code int) string {
		t.Helper()
		r := preferenceRequest(h, http.MethodPost, "/api/conversations/"+room+"/messages", share)
		if r.Code != code {
			t.Fatalf("发送引用 HTTP %d %s", r.Code, r.Body)
		}
		return r.Body.String()
	}
	human := post(c.ID, 201)
	// 真人发言会替换未开始的群聊工作。用这条消息实际唤起的工作回复。
	w = latestChatWork(t, s, c.ID)
	if ok, err := s.Claim(w.ID); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if !strings.Contains(human, "等初稿") || strings.Contains(human, "只在打开时读取") || strings.Contains(human, "following") {
		t.Fatal(human)
	}
	// 混入一张外群白板时，连同前面的气泡都不能留下。
	other, err := s.CreateConversation("另一群", "group", c.MemberIDs, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	post(other.ID, 400)
	foreign := boardCall(t, e, other, m, addWork(t, s, other, m, "chat"), map[string]any{"action": "create", "title": "别处"})
	if _, err = e.Tools.sendMessage(t.Context(), c, m, w, newID("msg"), chat.SendArgs{Messages: []string{"第一条", "第二条"}, Whiteboards: []string{a.ID, foreign.ID}}); err == nil {
		t.Fatal("跨群引用成功")
	}
	call := toolCall("send_message", map[string]any{"messages": []string{"第一条", "看看这里"}, "whiteboards": []string{a.ID, b.ID}})
	raw := openingTool(t, e, c, m, w, call)
	var receipt sendReceipt
	if err = json.Unmarshal(raw, &receipt); err != nil || len(receipt.Whiteboards) != 2 || len(receipt.MessageIDs) != 2 {
		t.Fatal(string(raw), err)
	}
	boardCall(t, e, c, m, w, map[string]any{"action": "edit", "id": a.ID, "version": 1, "status": "已录好"})
	recovered, err := s.interruptedSendReceipt(receipt.MessageID)
	if err != nil || !slices.Equal(recovered.Whiteboards, receipt.Whiteboards) || recovered.Whiteboards[0].Status != "等初稿" {
		t.Fatal(recovered, err)
	}
	if string(raw) != string(openingTool(t, e, c, m, w, call)) {
		t.Fatal("恢复后回执变了")
	}
	openingTool(t, e, c, m, w, toolCall("send_message", share))
	list, err := s.Messages(c.ID, 0, 20)
	if err != nil || len(list) != 4 || !slices.Equal(list[0].Whiteboards, receipt.Whiteboards) || len(list[1].Whiteboards) != 0 || !slices.Equal(list[2].Whiteboards, receipt.Whiteboards) || len(list[3].Whiteboards) != 2 || list[3].Whiteboards[0].Version != 2 || list[3].Body != "" {
		t.Fatal(list, err)
	}
	old, err := s.contextSourceMessage("m.id=?", list[0].ID)
	if err != nil || !slices.Equal(old.Whiteboards, receipt.Whiteboards) {
		t.Fatal(old, err)
	}
}
