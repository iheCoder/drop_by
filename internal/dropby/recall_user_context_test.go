package dropby

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// 私聊里提供的原因和原话不随共享结论公开。同一条记录通过目录、ID、SQL 或
// SQL 关联原消息都必须遵守相同边界；历史开关只能改变时间范围。
func TestRecallUserContextSourcesSQLAndTime(t *testing.T) {
	s, private, actor := fixture(t)
	ctx := t.Context()
	peer := Member{ID: "member_reader", Name: "阿禾", CreatedAt: now()}
	if err := s.AddMember(peer); err != nil {
		t.Fatal(err)
	}
	group, err := s.CreateConversation("共同工作", "group", []string{actor.ID, peer.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	m := memoryStoreMessage(t, s, private, "这次我是从北站走的，因为私下约了舅舅", now())
	memoryStoreApply(t, s, m, UserMemoryChange{Action: "upsert", Kind: "stated", Body: "这趟从北站出发", Reason: "因为约了舅舅", SourceIDs: []string{m.ID}})
	u := memoryStoreRead(t, s, actor.ID, now())["这趟从北站出发"]
	past, err := s.AddUserUnderstanding(ctx, "曾在另一个城市", true, UserUnderstandingTiming{ValidUntil: time.Now().Add(-time.Hour).Format(time.RFC3339)})
	if err != nil {
		t.Fatal(err)
	}
	hidden, err := s.AddUserUnderstanding(ctx, "个人中心专属", false, UserUnderstandingTiming{})
	if err != nil {
		t.Fatal(err)
	}

	// 成员在群中也能查询自己亲历的旧私聊，按 ID 可核对消息全文。
	out, err := s.recall(ctx, actor.ID, recallRequest{ID: u.ID, SourceBodies: true})
	if err != nil || !strings.Contains(asJSON(out), m.Body) {
		t.Fatal(err, out)
	}
	join := `SELECT u.body,m.body FROM user_context u JOIN json_each(u.source_ids) e
		JOIN records m ON m.id=e.value AND m.kind='message' WHERE u.body LIKE '%北站%'`
	table, err := s.queryRecallSQL(ctx, actor.ID, join, false)
	if err != nil || table.ContextSnapshot == "" || len(table.Rows) != 1 || table.Rows[0][1] != m.Body {
		t.Fatal(err, table)
	}

	// 未参加私聊的成员，分享以前无结果，分享以后可读结论但无法读到理由或来源。
	if result, err := s.recall(ctx, peer.ID, recallRequest{ID: u.ID}); err == nil {
		t.Fatal(result)
	}
	if err = s.EditUserUnderstanding(ctx, u.ID, u.Revision, u.Body, true, UserUnderstandingTiming{}); err != nil {
		t.Fatal(err)
	}
	out, err = s.recall(ctx, peer.ID, recallRequest{ID: u.ID, SourceBodies: true})
	if err != nil || !strings.Contains(asJSON(out), u.Body) || strings.Contains(asJSON(out), m.ID) || strings.Contains(asJSON(out), "舅舅") {
		t.Fatal(err, out)
	}
	table, err = s.queryRecallSQL(ctx, peer.ID, join, false)
	if err != nil || len(table.Rows) != 0 {
		t.Fatal(err, table)
	}
	table, err = s.queryRecallSQL(ctx, peer.ID, `SELECT body,reason,source_ids,based_on FROM user_context`, false)
	if err != nil || len(table.Rows) != 1 || table.Rows[0][1] != nil || table.Rows[0][2] != nil || table.Rows[0][3] != nil {
		t.Fatal(err, table)
	}
	for _, tc := range []struct {
		member, room string
		count        int
	}{{actor.ID, private.ID, 1}, {actor.ID, group.ID, 0}, {peer.ID, group.ID, 0}} {
		r, err := s.recallRows(ctx, tc.member, recallRequest{Room: tc.room, Types: []string{recallContextKind}})
		if err != nil || len(r) != tc.count {
			t.Fatal(tc, err, r)
		}
	}
	for _, id := range []string{hidden.ID, past.ID} {
		if _, err = s.recall(ctx, peer.ID, recallRequest{ID: id}); err == nil {
			t.Fatal("默认查询交付了私有或已过期条目", id)
		}
	}
	out, err = s.recall(ctx, peer.ID, recallRequest{ID: past.ID, IncludeHistory: true})
	if err != nil || !strings.Contains(asJSON(out), `"historical":true`) {
		t.Fatal(err, out)
	}
	table, err = s.queryRecallSQL(ctx, peer.ID, `SELECT id FROM user_context WHERE historical AND valid_until IS NOT NULL`, true)
	if err != nil || len(table.Rows) != 1 || table.Rows[0][0] != past.ID {
		t.Fatal(err, table)
	}
	if _, err = s.recall(ctx, peer.ID, recallRequest{ID: hidden.ID, IncludeHistory: true}); err == nil {
		t.Fatal("按历史读取越过了用户的分享范围")
	}
}

// 实际走成员的行动循环。一次读取可以同时拿到用户了解与普通聊天；SQL 可以
// 只返回一个聚合字符串。打开旧窗口时普通修正保留快照，遗忘则撤出旧值，工具原始快照仍保留。
func TestRecallUserContextRefreshesActualInputs(t *testing.T) {
	s, room, actor := fixture(t)
	ctx := t.Context()
	old, err := s.AddUserUnderstanding(ctx, "旧的档案正文"+strings.Repeat("旧字", 2300), true, UserUnderstandingTiming{})
	if err != nil {
		t.Fatal(err)
	}
	live, err := s.AddUserUnderstanding(ctx, "仍然成立的独立观察", true, UserUnderstandingTiming{})
	if err != nil {
		t.Fatal(err)
	}
	m := memoryStoreMessage(t, s, room, "一条独立的聊天原话", now())
	var round int
	e := NewEngine(s, modelFunc(func(_ context.Context, msgs []ChatMessage, defs []ToolDefinition, _ bool) (ChatMessage, error) {
		round++
		var input strings.Builder
		for _, msg := range msgs {
			input.WriteString(msg.Content)
		}
		switch round {
		case 1:
			if strings.Contains(input.String(), old.Body) || strings.Contains(input.String(), live.Body) {
				t.Fatal("主动查阅前看到了用户了解")
			}
			return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{
				toolCall("recall", map[string]any{"types": []string{"message", recallContextKind}, "full": true}),
				toolCall("recall", map[string]any{"id": old.ID}),
				toolCall("recall", map[string]any{"sql": "SELECT group_concat(body) FROM user_context"}),
			}}, nil
		case 2:
			if !strings.Contains(input.String(), old.Body) || !strings.Contains(input.String(), live.Body) || !strings.Contains(input.String(), m.Body) {
				t.Fatal("正常读取缺少当前档案或原话")
			}
		case 3:
			if !strings.Contains(input.String(), "旧的档案正文") || strings.Contains(input.String(), "新的档案正文") || !strings.Contains(input.String(), live.Body) || !strings.Contains(input.String(), m.Body) || strings.Contains(input.String(), userUnderstandingChanged) {
				t.Fatal("普通订正应保留旧结果，新的正文须主动查阅")
			}
			return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{toolCall("recall", map[string]any{"sql": "SELECT body FROM user_context WHERE body LIKE '%新的%'", "full": true})}}, nil
		case 4:
			if !strings.Contains(input.String(), "新的档案正文") {
				t.Fatal("主动再查未收到修正")
			}
		case 5:
			if strings.Contains(input.String(), "新的档案正文") {
				t.Fatal("遗忘后 SQL 旧回执仍进入实际输入")
			}
		}
		return jsonReply(Outcome{Outcome: "就到这里"}), nil
	}), testConfig())
	for n := 0; n < 3; n++ {
		if n == 1 {
			if err = s.EditUserUnderstanding(ctx, old.ID, old.Revision, "新的档案正文", true, UserUnderstandingTiming{}); err != nil {
				t.Fatal(err)
			}
		}
		if n == 2 {
			if err = s.ForgetUserUnderstanding(ctx, old.ID, old.Revision+1); err != nil {
				t.Fatal(err)
			}
		}
		if _, err = e.memberAction(ctx, room, actor, addWork(t, s, room, actor, "chat")); err != nil {
			t.Fatal(err)
		}
	}
	if round != 5 {
		t.Fatal(round)
	}
	var preserved int
	if err = s.db.QueryRow("SELECT count(*) FROM tool_runs WHERE name='recall' AND instr(result,?)>0", old.Body).Scan(&preserved); err != nil || preserved < 3 {
		t.Fatal("历史原始结果丢失", err, preserved)
	}
}

// 一次查上海的 SQL 已经进入成员窗口。编辑咖啡偏好不能作废那次读取；
// 本人撤回地点的分享后，同一份旧回执才需要成员重查。
func TestRecallUserContextSQLSurvivesUnrelatedEdits(t *testing.T) {
	s, room, member := fixture(t)
	ctx := t.Context()
	place, err := s.AddUserUnderstanding(ctx, "最近住在上海", true, UserUnderstandingTiming{})
	if err != nil {
		t.Fatal(err)
	}
	w := addWork(t, s, room, member, "chat")
	call := toolCall("recall", map[string]any{"sql": "SELECT body FROM user_context WHERE instr(body,'上海') > 0"})
	raw, err := NewEngine(s, nil, testConfig()).Tools.Execute(ctx, room, member, w, call)
	if err != nil || !strings.Contains(raw, place.Body) {
		t.Fatal(raw, err)
	}
	messages := []ChatMessage{{Role: "assistant", ToolCalls: []ToolCall{call}}, {Role: "tool", ToolCallID: call.ID, Content: raw}}
	coffee, err := s.AddUserUnderstanding(ctx, "喝浅烘咖啡", true, UserUnderstandingTiming{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EditUserUnderstanding(ctx, coffee.ID, coffee.Revision, "最近会在家手冲", true, UserUnderstandingTiming{}); err != nil {
		t.Fatal(err)
	}
	if err := s.refreshRecallReadings(ctx, member.ID, messages); err != nil || messages[1].Content != raw {
		t.Fatal("无关编辑改变了原始结果", err, messages[1].Content)
	}
	if err := s.EditUserUnderstanding(ctx, place.ID, place.Revision, place.Body, false, UserUnderstandingTiming{}); err != nil {
		t.Fatal(err)
	}
	if err := s.refreshRecallReadings(ctx, member.ID, messages); err != nil || strings.Contains(messages[1].Content, place.Body) || !strings.Contains(messages[1].Content, userUnderstandingChanged) {
		t.Fatal("撤回分享后仍交付原结果", err, messages[1].Content)
	}
}

// 用实际安装的本地编码器通过成员工具查自然语言问题。默认单元测试不依赖
// 权重；本机验收可显式启用。三个干扰项与目的地、活动和时间有交叉。
func TestRecallUserContextLocalSemantic(t *testing.T) {
	if os.Getenv("DROPBY_TEST_USER_CONTEXT_ENCODER") != "1" {
		t.Skip("显式启用本地 BGE-M3 检查")
	}
	s, room, actor := fixture(t)
	ctx := t.Context()
	location := "我最近住在上海，周末也是从上海的住处出门。"
	meeting := "上次读书会参加者彼此不熟，我们先请每个人分享一个共同观察，再问一个能各选一边的问题。仅限当次。"
	for _, body := range []string{location, meeting, "最近在看周末能去的自然博物馆，但还没决定要不要去。", "在苏州办过一次图书捐赠，海报做好了。", "每周五晚上都练习指弹吉他。"} {
		if _, err := s.AddUserUnderstanding(ctx, body, true, UserUnderstandingTiming{}); err != nil {
			t.Fatal(err)
		}
	}
	// 私有或到期条目有更直接的词面吻合，也不应进入编码器的候选集合。
	if _, err := s.AddUserUnderstanding(ctx, "没有分享的旅行出发地", false, UserUnderstandingTiming{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddUserUnderstanding(ctx, "上次归档的破冰活动做法", true, UserUnderstandingTiming{ValidUntil: "2001-01-01T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	box := NewEngine(s, nil, testConfig()).Tools
	work := addWork(t, s, room, actor, "chat")
	for _, tc := range []struct{ q, body string }{{"安排短途行程时，应该以哪座城市作为启程的起点？", location}, {"一桌初次见面的客人，主持人有什么让大家打开话匣子的破冰经验？", meeting}} {
		raw, err := box.Execute(ctx, room, actor, work, toolCall("recall", map[string]any{"query": tc.q, "types": []string{recallContextKind}, "full": true}))
		var receipt struct {
			Status string
			Result struct{ Records []recallRecord }
		}
		if err != nil || json.Unmarshal([]byte(raw), &receipt) != nil || receipt.Status != "succeeded" {
			t.Fatal(err, raw)
		}
		hits := receipt.Result.Records
		rank := slices.IndexFunc(hits, func(hit recallRecord) bool { return hit.Body == tc.body }) + 1
		if len(hits) != 5 || rank != 1 || hits[0].Context == nil || strings.Contains(raw, "没有分享") || strings.Contains(raw, "上次归档") {
			t.Fatalf("查询 %q 第 %d 名，%s", tc.q, rank, raw)
		}
		t.Logf("查询 %q，五项可见当前记录中首项为 %q", tc.q, hits[0].Body)
	}
}

// 整理上下文后，一条结果可能变成“选中的工具记录”或“同批尚待交付的回执”。
// 用实际工具生成这两种输入，保证撤回来源后长结果的摘录也不会偷偷留在旧窗口里。
func TestRecallUserContextOrganizedAndPreviewed(t *testing.T) {
	s, room, actor := fixture(t)
	ctx := t.Context()
	u, err := s.AddUserUnderstanding(ctx, "旧行程开头"+strings.Repeat("很长的行程", 1500), true, UserUnderstandingTiming{})
	if err != nil {
		t.Fatal(err)
	}
	box := NewEngine(s, nil, testConfig()).Tools
	work := addWork(t, s, room, actor, "chat")
	list := toolCall("recall", map[string]any{"types": []string{recallContextKind}, "full": true})
	sqlCall := toolCall("recall", map[string]any{"sql": "SELECT body FROM user_context"})
	var outputs []ChatMessage
	var selected string
	for _, call := range []ToolCall{list, sqlCall} {
		raw, err := box.Execute(ctx, room, actor, work, call)
		if err != nil {
			t.Fatal(err)
		}
		outputs = append(outputs, ChatMessage{Role: "tool", ToolCallID: call.ID, Content: raw})
		var rec struct {
			ID string `json:"tool_run_id"`
		}
		if err = json.Unmarshal([]byte(raw), &rec); err != nil {
			t.Fatal(err)
		}
		if call.ID == list.ID {
			selected = rec.ID
		}
	}
	presentRecallBatch([]ToolCall{list, sqlCall}, outputs)
	org, err := s.organizeContext(room, actor, asJSON(map[string]any{"note": "保留行程的原始依据", "keep_tool_run_ids": []string{selected}}))
	if err != nil {
		t.Fatal(err)
	}
	sameBatch := []organizedReceipt{{Name: "recall", CallID: sqlCall.ID, Result: outputs[1].Content}}
	messages := []ChatMessage{{Role: "user", Content: organizedContextPrefix + asJSON(org)}, {Role: "user", Content: organizedReceiptsPrefix + asJSON(sameBatch)}}
	// 候选页的第一条本身超过预览长度时，也必须保留条目归属，不能给出匿名长文本。
	page := recallPreview(json.RawMessage(asJSON(map[string]any{"records": []recallRecord{{
		ID: u.ID, Kind: recallContextKind, Context: &u, Revision: &u.Revision, Match: u.Body,
	}}})), 100)
	output := asJSON(map[string]any{"tool_run_id": "preview", "status": "succeeded", "result": page})
	messages = append(messages, ChatMessage{Role: "assistant", ToolCalls: []ToolCall{list}}, ChatMessage{Role: "tool", ToolCallID: list.ID, Content: output})
	if err = s.ForgetUserUnderstanding(ctx, u.ID, u.Revision); err != nil {
		t.Fatal(err)
	}
	if err = s.refreshRecallReadings(ctx, actor.ID, messages); err != nil {
		t.Fatal(err)
	}
	for _, i := range []int{0, 1, 3} {
		if strings.Contains(messages[i].Content, "旧行程开头") || !strings.Contains(messages[i].Content, userUnderstandingChanged) {
			t.Fatal("遗漏已整理或截取的档案", i)
		}
	}
	if strings.Contains(messages[3].Content, "has_more") || strings.Contains(messages[3].Content, "total_rows") {
		t.Fatal("记录撤出后仍交付原预览的翻页信息", messages[3].Content)
	}
}

func TestMemberUsesCurrentUserContextAcrossActions(t *testing.T) {
	s, room, actor := fixture(t)
	ctx := t.Context()
	// 这条最早的记录排在原来第一页之后，用来核对旧页变化后重新翻阅的结果。
	if _, err := s.AddUserUnderstanding(ctx, "外出会带备用电池", true, UserUnderstandingTiming{}); err != nil {
		t.Fatal(err)
	}
	old, err := s.AddUserUnderstanding(ctx, "这次正在排镜头剧本", true, UserUnderstandingTiming{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddUserUnderstanding(ctx, "喜欢收藏老相机", true, UserUnderstandingTiming{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddUserUnderstanding(ctx, "只告诉个人中心的一句话", false, UserUnderstandingTiming{}); err != nil {
		t.Fatal(err)
	}

	// 先看成员第一次做决定时的实际输入，然后让成员主动查看。第二次行动
	// 接续的是同一个工作窗口；用户在两次行动之间从个人中心修正了第一条。
	round := 0
	model := modelFunc(func(_ context.Context, messages []ChatMessage, defs []ToolDefinition, _ bool) (ChatMessage, error) {
		round++
		var contents strings.Builder
		for _, msg := range messages {
			contents.WriteString(msg.Content)
		}
		input := contents.String()
		if strings.Contains(input, "只告诉个人中心的一句话") {
			t.Fatal("个人中心的私有告知进入了成员窗口")
		}
		switch round {
		case 1:
			if strings.Contains(input, old.Body) || strings.Contains(input, "喜欢收藏老相机") {
				t.Fatal("与用户无关的现场自动注入了正文")
			}
			return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{toolCall("recall", map[string]any{"types": []string{recallContextKind}, "limit": 2})}}, nil
		case 2:
			if !strings.Contains(input, old.Body) || !strings.Contains(input, "喜欢收藏老相机") || !strings.Contains(input, `"has_more":true`) || !strings.Contains(input, `"next_offset":2`) || strings.Contains(input, "外出会带备用电池") {
				t.Fatal("主动选择后没有收到完整的当前理解")
			}
		case 3:
			if !strings.Contains(input, old.Body) || strings.Contains(input, "改成录音剪辑") || !strings.Contains(input, "喜欢收藏老相机") {
				t.Fatal("普通订正应保留当时的结果，重新读取才交付新版")
			}
			if !strings.Contains(input, `"next_offset":2`) {
				t.Fatal("旧页应保留当时的翻页位置", input)
			}
			return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{toolCall("recall", map[string]any{"types": []string{recallContextKind}})}}, nil
		case 4:
			if !strings.Contains(input, "改成录音剪辑") || !strings.Contains(input, "外出会带备用电池") {
				t.Fatal("成员再次主动查看没有得到纠正")
			}
		}
		return jsonReply(Outcome{Outcome: "本轮结束"}), nil
	})
	e := NewEngine(s, model, testConfig())
	for i := 0; i < 2; i++ {
		if i == 1 {
			if err := s.EditUserUnderstanding(ctx, old.ID, old.Revision, "改成录音剪辑", true, UserUnderstandingTiming{}); err != nil {
				t.Fatal(err)
			}
		}
		w := addWork(t, s, room, actor, "chat")
		if _, err := e.memberAction(ctx, room, actor, w); err != nil {
			t.Fatal(err)
		}
	}
	if round != 4 {
		t.Fatalf("实际模型调用 %d 次", round)
	}
	var receipts int
	if err := s.db.QueryRow(`SELECT count(*) FROM tool_runs WHERE name=? AND instr(result,?)>0 AND instr(result,'"next_offset":2')>0`, "recall", old.Body).Scan(&receipts); err != nil || receipts != 1 {
		t.Fatal("原始工具回执未保留", receipts, err)
	}
}

func TestIncomingUserMentionLeavesRecallToMember(t *testing.T) {
	s, first, actor := fixture(t)
	source := memoryStoreMessage(t, s, first, "钟楼修复小组周六要校音，先听铜片。", now())
	memoryStoreApply(t, s, source, UserMemoryChange{Action: "upsert", Kind: "stated", Body: source.Body, SourceIDs: []string{source.ID}})
	stranger := Member{ID: "member_stranger", Name: "新来的朋友", CreatedAt: now()}
	if err := s.AddMember(stranger); err != nil {
		t.Fatal(err)
	}
	room, err := s.CreateConversation("另一场新聊天", "group", []string{actor.ID, stranger.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	incoming := userMessage(room, "钟楼修复小组今天又集合了。要开工啦。")
	if err := s.AddUserMessage(incoming, time.Hour); err != nil {
		t.Fatal(err)
	}
	work := latestChatWork(t, s, room.ID)
	room, err = s.Conversation(room.ID)
	if err != nil {
		t.Fatal(err)
	}
	// 检查实际抵达模型的现场。旧约定的名称在新话中出现时，知情成员看到
	// 这次的新话；任何成员都不会自动收到旧名词提醒或记忆正文。
	for _, person := range []Member{actor, stranger} {
		seen := false
		e := NewEngine(s, modelFunc(func(_ context.Context, msgs []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
			for _, msg := range msgs {
				if strings.Contains(msg.Content, "先听铜片") {
					t.Fatal("线索夹带用户记忆正文")
				}
				if strings.Contains(msg.Content, `"related_user_context"`) {
					seen = true
				}
			}
			return jsonReply(Outcome{Outcome: "留意到了新消息"}), nil
		}), testConfig())
		if _, err := e.memberAction(t.Context(), room, person, work); err != nil {
			t.Fatal(err)
		}
		if seen {
			t.Fatalf("成员 %s 收到线索=%t", person.Name, seen)
		}
	}
}
