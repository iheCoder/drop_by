package dropby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// 经工具的实际入口拿成功回执，保持和成员看到的 ID、版本及参数完全一致。
func openingTool(t *testing.T, e *Engine, c Conversation, m Member, w Work, call ToolCall) json.RawMessage {
	t.Helper()
	raw, err := e.Tools.Execute(t.Context(), c, m, w, call)
	var reply struct {
		Status string
		Result json.RawMessage
	}
	if err != nil || json.Unmarshal([]byte(raw), &reply) != nil || reply.Status != "succeeded" {
		t.Fatalf("%s 未成功: %s %v", call.Function.Name, raw, err)
	}
	return reply.Result
}

func TestFreeExplorationDeliversChosenMemoriesOnce(t *testing.T) {
	// 旧个人窗口既有自动收到的群发言，也有成员主动留下的一条原话和便笺。
	// 用本机模拟供应商接收最终 HTTP 请求，核对实际送出了哪几种材料。
	s, room, members := groupWithMembers(t, 2)
	m := members[0]
	personal, _ := s.personalConversation(m.ID)
	chat := addWork(t, s, room, m, "chat")
	old := userMessage(room, "旧群聊里自动投递的对话")
	keep := userMessage(room, "本人特意留下的原话")
	if err := s.Publish(old, room.Revision); err != nil {
		t.Fatal(err)
	}
	if err := s.Publish(keep, room.Revision); err != nil {
		t.Fatal(err)
	}
	legacy := []ChatMessage{
		{Role: "system", Content: "旧身份"},
		{Role: "user", Content: asJSON(map[string]any{"time": now(), "self": m.ID, "trigger": chat, "latest_messages": []Message{old}})},
		{Role: "user", Content: organizedContextPrefix + asJSON(organizedContext{Note: "自己读到第三节", Messages: []Message{keep}})},
		// 压缩结果会原样附上明文 user 记录。只移走自动聊天，保住成员自己的材料和原生续接项。
		{Role: "user", NativeSource: "previous-provider", ResponseItems: []json.RawMessage{
			json.RawMessage(asJSON(map[string]any{"type": "message", "role": "user", "content": []map[string]string{{"type": "input_text", "text": "已交付的聊天原文：" + asJSON([]Message{old})}}})),
			json.RawMessage(`{"type":"message","role":"user","content":[{"type":"input_text","text":"自己选过的资料还在"}]}`),
			json.RawMessage(`{"type":"compaction","encrypted_content":"original-opaque-history"}`),
		}},
	}
	if _, err := s.db.Exec(`INSERT INTO working_contexts(conversation_id,member_id,seen,messages) VALUES('',?,0,?)`, m.ID, asJSON(legacy)); err != nil {
		t.Fatal(err)
	}
	window, err := s.loadWorkingContext("", m.ID)
	if err != nil || strings.Contains(asJSON(window.Messages), old.Body) || !strings.Contains(asJSON(window.Messages), "original-opaque-history") {
		t.Fatal("旧版压缩记录没有按实际内容续接", err)
	}
	base := NewEngine(s, nil, testConfig())
	write := func(actor Member, body string, selected bool) Memory {
		out := openingTool(t, base, room, actor, chat, toolCall("remember", map[string]any{"body": body, "source_ids": []string{old.ID}, "next_exploration": selected}))
		var r struct{ Memory Memory }
		if err := json.Unmarshal(out, &r); err != nil {
			t.Fatal(err)
		}
		return r.Memory
	}
	a := write(m, "我想看看剪纸折线", true)
	b := write(m, "经验换个任务还能用吗", false)
	write(m, "这条只留在普通记忆", false)
	write(members[1], "同伴自己的印象", true)
	selection := toolCall("organize_context", map[string]any{"note": "聊天自己的便笺", "next_exploration_memory_ids": []string{b.ID, b.ID}})
	openingTool(t, base, room, m, chat, selection)
	incoming := userMessage(room, "工具往返时刚到的普通群发言")
	var turn int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req discoveryRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		input := asJSON(req.Input)
		if !strings.Contains(input, "使用工具、创作或找人交流") || !strings.Contains(input, "也可以什么都不做") || !strings.Contains(input, "不必为了这次唤醒刻意找话题或制造成果") {
			t.Error("自由探索应保留原来的选择和不必交差的说明")
		}
		for _, unwanted := range []string{old.Body, incoming.Body, "这条只留在普通记忆", "同伴自己的印象", "聊天自己的便笺"} {
			if strings.Contains(input, unwanted) {
				t.Errorf("个人活动收到未选择的记录 %s", unwanted)
			}
		}
		if !strings.Contains(input, room.ID) || !strings.Contains(input, members[1].Name) || !strings.Contains(asJSON(req.Tools), "send_message") {
			t.Error("房间、联系人或发消息的工具丢失")
		}
		turn++
		switch turn {
		case 1, 2:
			want := a.Body
			if turn == 2 {
				want = "我想看看不同折法如何改变运动"
			}
			for _, text := range []string{want, b.Body, keep.Body, "自己读到第三节", "自己选过的资料还在"} {
				if strings.Count(input, text) != 1 {
					t.Errorf("开场 %d 缺少或重复 %q", turn, text)
				}
			}
			if strings.Contains(input, "后来才选的印象") {
				t.Error("恢复混入留给下次新活动的记忆")
			}
			if turn == 1 {
				http.Error(w, "模拟开场尚未收到响应", http.StatusBadRequest)
				return
			}
			if err := s.Publish(incoming, room.Revision); err != nil {
				t.Error(err)
			}
			fmt.Fprintf(w, `{"status":"completed","output":[{"type":"function_call","name":"organize_context","call_id":"tidy","arguments":%q}],"usage":{"input_tokens":100,"output_tokens":10}}`, asJSON(map[string]string{"note": "这次想留下的阅读进度"}))
			return
		case 3, 4:
			if !strings.Contains(input, "这次想留下的阅读进度") || strings.Contains(input, b.Body) || strings.Contains(input, "不同折法如何改变运动") {
				t.Error("已主动整理掉的开场记忆回流，或个人进度丢失")
			}
			if strings.Contains(input, "后来才选的印象") != (turn == 4) {
				t.Error("新选择没有在下一场开头出现")
			}
		default:
			t.Errorf("额外的模型调用 %d", turn)
		}
		io.WriteString(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"{\"outcome\":\"完成\"}"}]}],"usage":{"input_tokens":100,"output_tokens":10}}`)
	}))
	defer server.Close()
	cfg := testConfig()
	cfg.setModelEndpoint(server.URL)
	engine := func() *Engine { return NewEngine(s, &HTTPModel{Config: cfg, Store: s, Client: server.Client()}, cfg) }
	first := addWork(t, s, personal, m, "explore")
	if _, err := engine().memberAction(t.Context(), personal, m, first); err == nil {
		t.Fatal("没有模拟首次请求失败")
	}
	write(m, "后来才选的印象", true)
	openingTool(t, base, room, m, chat, toolCall("remember", map[string]any{"id": a.ID, "revision": a.Revision, "body": "我想看看不同折法如何改变运动", "source_ids": []string{old.ID}}))
	if _, err := engine().memberAction(t.Context(), personal, m, first); err != nil {
		t.Fatal(err)
	}
	// 重放先前成功的整理工具只取旧回执，不能把已交付的选择再排一次。
	openingTool(t, base, room, m, chat, selection)
	second := addWork(t, s, personal, m, "explore")
	if _, err := engine().memberAction(t.Context(), personal, m, second); err != nil {
		t.Fatal(err)
	}
	if turn != 4 {
		t.Fatal("请求次数", turn)
	}
}

func TestWorkCarriesEvidenceAcrossOrganizationAndChange(t *testing.T) {
	s, room, m := fixture(t)
	personal, _ := s.personalConversation(m.ID)
	parent := addWork(t, s, personal, m, "explore")
	original := userMessage(room, "为什么收入涨了，收回的钱却少了？")
	if err := s.Publish(original, room.Revision); err != nil {
		t.Fatal(err)
	}
	base := NewEngine(s, nil, testConfig())
	save := func(id, body string) string {
		out := openingTool(t, base, personal, m, parent, toolCall("save_artifact", map[string]string{"id": id, "title": "上季核对底表", "content": body}))
		var r struct {
			ID string `json:"artifact_id"`
		}
		if err := json.Unmarshal(out, &r); err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	artifact := save("", "当时的表：应收账款增加。")
	instruction := "明天看新财报，核对回款原因"
	reason := "上次确认应收账款增加，原因还没有查清。"
	out := openingTool(t, base, personal, m, parent, toolCall("schedule_work", map[string]any{"kind": "exploration",
		"instruction": instruction, "reason": reason, "context_sources": []workSourceRef{{ID: original.ID}, {ID: artifact}},
	}))
	var scheduled struct {
		ID string `json:"work_id"`
	}
	if err := json.Unmarshal(out, &scheduled); err != nil {
		t.Fatal(err)
	}
	task, err := s.ReadWork("", scheduled.ID)
	if err != nil || len(task.ContextSources) != 2 || task.ContextSources[1].Version != 1 {
		t.Fatal(task, err)
	}
	save(artifact, "第二版另算了一个口径")
	failure := errors.New("模拟整理后让位")
	var turn int
	e := NewEngine(s, modelFunc(func(_ context.Context, ms []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		turn++
		req, _ := memberRequestMessages(ms)
		input := asJSON(req)
		if strings.Contains(ms[0].Content, "这是你的个人活动机会") || strings.Contains(input, "继续自己的这项行动") || strings.Contains(input, actionCausePrefix) {
			t.Error("已有安排不应再收到自由探索的开场或继续行动的催促")
		}
		for _, want := range []string{original.Body, reason, artifact, "当时的表：应收账款增加。"} {
			if !strings.Contains(input, want) {
				t.Errorf("第 %d 轮缺少 %s", turn, want)
			}
		}
		if strings.Contains(input, "第二版另算了一个口径") {
			t.Error("后来修订的表替换了安排时引用的版本")
		}
		switch turn {
		case 1:
			return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{toolCall("organize_context", map[string]string{"note": "已找到新财报"})}}, nil
		case 2:
			if !strings.Contains(input, instruction) || !strings.Contains(input, "已找到新财报") {
				t.Error("整理后委托或进度丢失")
			}
			return ChatMessage{}, failure
		case 3:
			if strings.Contains(input, instruction) || !strings.Contains(input, "只看收款账龄") || !strings.Contains(input, "已找到新财报") {
				t.Error("没有按最新交代从原进度接手")
			}
			return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{toolCall("recall", map[string]any{"id": artifact, "version": 1, "length": -1})}}, nil
		case 4:
			if !strings.Contains(ms[len(ms)-1].Content, "当时的表：应收账款增加。") {
				t.Error("无法打开原件")
			}
		}
		return jsonReply(Outcome{Outcome: "完成"}), nil
	}), testConfig())
	if _, err := e.memberAction(t.Context(), personal, m, task); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	// 新交代从真实私聊进入，由同一成员修改无房间的委托；恢复时仍保有原始依据和进度。
	change := userMessage(room, "只看收款账龄")
	if err := s.AddUserMessage(change, time.Hour); err != nil {
		t.Fatal(err)
	}
	room, _ = s.Conversation(room.ID)
	chat := latestChatWork(t, s, room.ID)
	openingTool(t, base, room, m, chat, toolCall("apply_instruction", map[string]any{"source_id": change.ID, "updates": []map[string]string{{"id": task.ID, "instruction": change.Body}}}))
	if _, err := e.memberAction(t.Context(), personal, m, task); err != nil {
		t.Fatal(err)
	}
	if turn != 4 {
		t.Fatal("实际请求次数", turn)
	}
}

// 同一份群资料可以预约给自己，也能交给群里接手的人。安排与到期都沿用
// 原件的可读范围，失败时不创建一份缺了依据的工作。
func TestSelectedMaterialsForFollowupAndResearch(t *testing.T) {
	s, room, members := groupWithMembers(t, 2)
	from, to := members[0], members[1]
	parent := addWork(t, s, room, from, "chat")
	question := userMessage(room, "这次想弄清的原始问题")
	if err := s.Publish(question, room.Revision); err != nil {
		t.Fatal(err)
	}
	base := NewEngine(s, nil, testConfig())
	refs := []workSourceRef{{ID: question.ID}}
	for _, kind := range []string{"followup", "exploration"} {
		args := map[string]any{"instruction": "接着核对原始材料", "reason": "上次只完成了初步判断", "context_sources": refs}
		args["kind"] = kind
		args["delay_seconds"] = 60
		result := openingTool(t, base, room, from, parent, toolCall("schedule_work", args))
		var r struct {
			ID string `json:"work_id"`
		}
		if err := json.Unmarshal(result, &r); err != nil {
			t.Fatal(err)
		}
		w, err := s.ReadWork(room.ID, r.ID)
		if err != nil || len(w.ContextSources) != 1 || w.ContextSources[0].ID != question.ID {
			t.Fatal(w, err)
		}
		callee := from
		base.Model = modelFunc(func(_ context.Context, ms []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
			request, _ := memberRequestMessages(ms)
			raw := asJSON(request)
			if strings.Count(raw, w.ID) != 1 || !strings.Contains(raw, w.Instruction) || strings.Contains(raw, "继续自己的这项行动") {
				t.Error("回访或研究应保留一份实际安排，不预设还要继续")
			}
			if strings.Count(raw, question.Body) != 1 || !strings.Contains(raw, "context_sources") || !strings.Contains(raw, question.ID) {
				t.Error("附件未送到，或同一句原话在聊天和委托里重复")
			}
			return jsonReply(Outcome{}), nil
		})
		if _, err := base.memberAction(t.Context(), room, callee, w); err != nil {
			t.Fatal(err)
		}
	}
	// 一位成员在自己空间内保存的作品尚未分享，不能经委托让另一个成员读到。
	own, _ := s.personalConversation(from.ID)
	personal := addWork(t, s, own, from, "explore")
	// 安排人也能在群里查自己让位的个人事项；查询回执本身仍是私有的。
	raw, err := base.Tools.Execute(t.Context(), room, from, parent, toolCall("recall", map[string]string{"id": personal.ID, "conversation_id": ""}))
	var ownerRead struct {
		ID     string `json:"tool_run_id"`
		Status string
		Result struct{ Work Work }
	}
	if err != nil || json.Unmarshal([]byte(raw), &ownerRead) != nil || ownerRead.Status != "succeeded" || ownerRead.Result.Work.ID != personal.ID {
		t.Fatal("不能在群里查自己的个人事项", err)
	}
	raw, err = base.Tools.Execute(t.Context(), room, to, parent, toolCall("external_recall", map[string]string{"id": ownerRead.ID}))
	if err != nil || !strings.Contains(raw, `"status":"failed"`) || strings.Contains(raw, personal.ID) {
		t.Fatal("同伴能从群工具记录读到他人的个人事项", err)
	}
	saved := openingTool(t, base, own, from, personal, toolCall("save_artifact", map[string]string{"title": "私人的草稿", "content": "尚未分享的发现"}))
	var art struct {
		ID string `json:"artifact_id"`
	}
	if err := json.Unmarshal(saved, &art); err != nil {
		t.Fatal(err)
	}
	raw, err = base.Tools.Execute(t.Context(), room, to, parent, toolCall("schedule_work", map[string]any{"kind": "exploration", "instruction": "未经分享的附件测试", "reason": "核对", "context_sources": []workSourceRef{{ID: art.ID}}}))
	var count int
	if er := s.db.QueryRow(`SELECT count(*) FROM work WHERE instruction='未经分享的附件测试'`).Scan(&count); er != nil {
		t.Fatal(er)
	}
	if err != nil || !strings.Contains(raw, `"status":"failed"`) || count != 0 || strings.Contains(raw, "尚未分享的发现") {
		t.Fatal("不可读的原件被转交或留下半份委托", raw, err, count)
	}
}

// 安排时没有重复附上用户自己的问题。两次改约后，委托仍知道为何开始，
// 直接引用的前一句也在，已经被新要求替代的中间指令不再作为任务交付。
func TestTaskKeepsItsOriginalQuestionAcrossChanges(t *testing.T) {
	s, room, m := fixture(t)
	quoted := userMessage(room, "之前判断可能是验收时间推迟")
	if err := s.Publish(quoted, room.Revision); err != nil {
		t.Fatal(err)
	}
	first := userMessage(room, "这个解释能和回款记录对上吗")
	first.ReplyTo = quoted.ID
	if err := s.AddUserMessage(first, time.Hour); err != nil {
		t.Fatal(err)
	}
	room, _ = s.Conversation(room.ID)
	e := NewEngine(s, nil, testConfig())
	parent := latestChatWork(t, s, room.ID)
	result := openingTool(t, e, room, m, parent, toolCall("schedule_work", map[string]string{"kind": "exploration", "instruction": "核对回款", "reason": "确认验收假设"}))
	var scheduled struct {
		ID string `json:"work_id"`
	}
	if err := json.Unmarshal(result, &scheduled); err != nil {
		t.Fatal(err)
	}
	queued, err := s.ReadWork(room.ID, scheduled.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"先看客户名单", "改看应收款账龄"} {
		change := userMessage(room, body)
		if err := s.AddUserMessage(change, time.Hour); err != nil {
			t.Fatal(err)
		}
		room, _ = s.Conversation(room.ID)
		openingTool(t, e, room, m, latestChatWork(t, s, room.ID), toolCall("apply_instruction", map[string]any{
			"source_id": change.ID, "updates": []map[string]string{{"id": scheduled.ID, "instruction": body}},
		}))
	}
	task, err := s.ReadWork(room.ID, scheduled.ID)
	if err != nil || task.OriginalSourceID != first.ID || task.Instruction != "改看应收款账龄" {
		t.Fatal(task, err)
	}
	cause, err := e.actionInput(t.Context(), room, task, nil, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{first.Body, quoted.Body, "改看应收款账龄"} {
		if strings.Count(cause.Content, want) != 1 {
			t.Fatal("交代丢失或重复", want)
		}
	}
	if strings.Contains(cause.Content, "先看客户名单") {
		t.Fatal("中间指令重新成为委托的依据")
	}
	// 调度员此前已经取过旧工作，即使这是第一次启动，也要从库中拿到新交代。
	var started bool
	e.Model = modelFunc(func(_ context.Context, ms []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		started = true
		for _, msg := range ms {
			if raw, ok := strings.CutPrefix(msg.Content, actionCausePrefix); ok {
				var input struct{ Trigger Work }
				if err := json.Unmarshal([]byte(raw), &input); err != nil || input.Trigger.SourceID != task.SourceID || input.Trigger.OriginalSourceID != first.ID {
					t.Error("按排队时的旧委托开场", err)
				}
				return jsonReply(Outcome{}), nil
			}
		}
		t.Error("未交付本次任务")
		return jsonReply(Outcome{}), nil
	})
	if err := e.process(t.Context(), queued); err != nil {
		t.Fatal(err)
	}
	if !started {
		t.Fatal("调度没有执行改约后的工作")
	}
}

// 开场请求已经备好时，同一记忆可能被撤回、删除或被重新选给下一场。
// 用前一次请求的交付凭据结账，不能删掉后一次选择。
func TestExplorationPicksCanBeWithdrawnOrReselected(t *testing.T) {
	s, room, m := fixture(t)
	e := NewEngine(s, nil, testConfig())
	chat := addWork(t, s, room, m, "chat")
	source := userMessage(room, "这两个小问题以后有空再看")
	if err := s.Publish(source, room.Revision); err != nil {
		t.Fatal(err)
	}
	remember := func(id string, revision int, body string, pick bool) Memory {
		result := openingTool(t, e, room, m, chat, toolCall("remember", map[string]any{
			"id": id, "revision": revision, "body": body, "source_ids": []string{source.ID}, "next_exploration": pick,
		}))
		var r struct{ Memory Memory }
		if err := json.Unmarshal(result, &r); err != nil {
			t.Fatal(err)
		}
		return r.Memory
	}
	a := remember("", 0, "撤回后仍可自己查这条笔记", true)
	b := remember("", 0, "删掉就不再送来的笔记", true)
	c := remember("", 0, "再次选择时送给下一场活动", true)
	input := []ChatMessage{{Role: "user", Content: actionCausePrefix + "{}"}}
	picks, err := s.addExplorationMemories(m.ID, input, nil)
	if err != nil || len(picks) != 3 {
		t.Fatal(picks, err)
	}
	remember(a.ID, a.Revision, a.Body, false)
	remember(b.ID, b.Revision, "", false)
	openingTool(t, e, room, m, chat, toolCall("organize_context", map[string]any{"note": "暂且到这", "next_exploration_memory_ids": []string{c.ID}}))
	remaining, err := s.addExplorationMemories(m.ID, input, picks)
	if err != nil || len(remaining) != 0 || strings.Contains(input[0].Content, "memories_for_this_exploration") {
		t.Fatal("旧开场恢复出了已撤回或后来才选择的记忆", err)
	}
	cp := actionCheckpoint{ID: newID("msg"), WorkID: chat.ID, MemberID: m.ID}
	if err := s.saveWindowAction(cp, "", &windowPressure{}, picks...); err != nil {
		t.Fatal(err)
	}
	next, err := s.addExplorationMemories(m.ID, input, nil)
	if err != nil || len(next) != 1 || !strings.Contains(input[0].Content, c.Body) {
		t.Fatal("较早的确认吞掉了后来的选择", err)
	}
}
