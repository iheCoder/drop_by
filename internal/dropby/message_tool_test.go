package dropby

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"drop_by/internal/dropby/model/openai"
)

// 同一调用恢复时，已落库气泡保留原记录。回执、聊天历史和整理后的行动都按气泡区分，
// 即使两条正文完全相同，也不能把其中一条合并或再发一遍。
func TestSendMessageBatchReplay(t *testing.T) {
	s, room, m := fixture(t)
	engine := NewEngine(s, nil, testConfig())
	work := addWork(t, s, room, m, "chat")
	source := userMessage(room, "你怎么看？")
	if err := s.Publish(source, room.Revision); err != nil {
		t.Fatal(err)
	}
	work.SourceID = source.ID
	bodies := []string{"先说我的判断。", "这个细节让我改了主意。", "这个细节让我改了主意。"}
	call := toolCall("send_message", map[string]any{"messages": bodies, "reply_to": source.ID})
	first := sentMessageID(work, m, call)
	run := "tool_" + first[4:]
	if err := s.RecordTool(ToolRun{ID: run, CallID: call.ID, WorkID: work.ID, MemberID: m.ID, ConversationID: room.ID,
		Name: "send_message", Arguments: json.RawMessage(call.Function.Arguments), Status: "running", CreatedAt: now()}); err != nil {
		t.Fatal(err)
	}
	if err := s.Publish(Message{ID: first, ConversationID: room.ID, AuthorID: m.ID, ReplyTo: source.ID, Body: bodies[0], CreatedAt: now()}, room.Revision); err != nil {
		t.Fatal(err)
	}
	before, err := s.Messages(room.ID, 0, -1)
	if err != nil || len(before) != 2 {
		t.Fatal(before, err)
	}
	for range 2 {
		raw, err := engine.Tools.Execute(t.Context(), room, m, work, call)
		var receipt struct {
			Status string
			Result sendReceipt
		}
		if err != nil || json.Unmarshal([]byte(raw), &receipt) != nil || receipt.Status != "succeeded" {
			t.Fatal(raw, err)
		}
		rows, err := s.Messages(room.ID, 0, -1)
		if err != nil || len(rows) != 4 || rows[1].Seq != before[1].Seq {
			t.Fatal("重放增加了气泡，或替换了第一条", rows, err)
		}
		ids := make([]string, 0, len(bodies))
		for i, msg := range rows[1:] {
			if msg.Body != bodies[i] || msg.ReplyTo != source.ID {
				t.Fatal("正文顺序或回复关联错误", msg)
			}
			ids = append(ids, msg.ID)
		}
		if !slices.Equal(ids, receipt.Result.MessageIDs) {
			t.Fatal("回执没有对应每个气泡", receipt)
		}
		organized, err := s.organizedChatAction(work, m.ID, nil)
		if err != nil || !strings.Contains(organized.Content, asJSON(ids)) {
			t.Fatal("整理遗漏了发出的消息", organized, err)
		}
	}

	// 整批已提交但进程没来得及写工具回执。若有新现场，恢复只读入实际消息，
	// 给下一次模型请求配回完整回执，再由成员决定是否补充。
	if _, err := s.db.Exec(`UPDATE tool_runs SET status='running',result='' WHERE id=?`, run); err != nil {
		t.Fatal(err)
	}
	history, err := engine.resumeReceipts([]ChatMessage{{Role: "assistant", ToolCalls: []ToolCall{call}}}, work, m)
	if err != nil || len(sentContextMessages(history)) != len(bodies) {
		t.Fatal("恢复窗口没有确认完整一批", history, err)
	}
}

// 历史调用能回读，仍使用旧字段发起的新调用则不能发布气泡。
func TestNewSendRequiresMessages(t *testing.T) {
	s, c, m := fixture(t)
	e := NewEngine(s, nil, testConfig())
	w := addWork(t, s, c, m, "chat")
	raw, err := e.Tools.Execute(t.Context(), c, m, w, toolCall("send_message", map[string]string{"message": "旧格式新调用"}))
	var receipt struct{ Status string }
	if err != nil || json.Unmarshal([]byte(raw), &receipt) != nil || receipt.Status != "failed" {
		t.Fatal("旧字段仍能发起新发送", raw, err)
	}
	if rows, err := s.Messages(c.ID, 0, -1); err != nil || len(rows) != 0 {
		t.Fatal("旧字段产生了消息", rows, err)
	}
}

// 同一个聊天里，成员上一轮拿到的是旧版发送工具。升级后应在下一轮收到
// 新的排版说明，不需要用户重开聊天或先让成员去找保存作品工具。
func TestMessageMediaInOngoingConversation(t *testing.T) {
	s, room, member := fixture(t)
	engine := NewEngine(s, nil, testConfig())
	work := addWork(t, s, room, member, "chat")
	client := &openai.Client{ToolDiscovery: true}
	old := engine.Tools.Definitions(member, room, work)
	for _, def := range old {
		if def.Function.Name == "send_message" {
			props := def.Function.Parameters.(map[string]any)["properties"].(map[string]any)
			props["messages"].(map[string]any)["description"] = "按发送顺序排列的消息"
			delete(props, "inline")
		}
	}
	history, err := client.PrepareToolHistory(nil, old)
	if err != nil {
		t.Fatal(err)
	}
	defs := engine.Tools.Definitions(member, room, work)
	history, err = client.PrepareToolHistory(append(history, ChatMessage{Role: "user", Content: "能在这里播放吗？"}), defs)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := client.Build(history, -1, defs, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	var req discoveryRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		t.Fatal(err)
	}
	var update discoveryWireTool
	if len(req.Input) == 0 || json.Unmarshal(req.Input[len(req.Input)-1], &update) != nil ||
		update.Type != "additional_tools" || len(update.Tools) != 1 || update.Tools[0].Name != "send_message" {
		t.Fatal("续聊请求缺少更新后的发送工具", string(raw))
	}
	for _, hint := range []string{"![说明]", "YouTube", "音频", "视频", "单独放一行", "悬停", "images", "media", "url", "HTML", "evidence", "tool_run_id"} {
		if !strings.Contains(string(update.Tools[0].Parameters), hint) {
			t.Error("发送工具未说明", hint)
		}
	}

	// 旧聊天里的成员也能选择内嵌，同时仍可按原样省略参数。
	var params struct {
		Properties map[string]struct{ Type string }
		Required   []string
	}
	if err := json.Unmarshal(update.Tools[0].Parameters, &params); err != nil || params.Properties["inline"].Type != "boolean" || slices.Contains(params.Required, "inline") {
		t.Fatal("发送消息工具缺少可选的 inline 布尔字段", string(update.Tools[0].Parameters), err)
	}

	// 单个气泡里混排多种媒体。回读必须保留说明、换行和带时间参数的原始链接。
	body := "看这段。\nhttps://youtu.be/abcdefghijk?t=41\n![侧影](https://example.org/view.jpg)\n[原声](https://example.org/sound.mp3)"
	if _, err := engine.Tools.Execute(t.Context(), room, member, work, toolCall("send_message", map[string]any{"messages": []string{body}})); err != nil {
		t.Fatal(err)
	}
	rows, err := s.Messages(room.ID, 0, -1)
	if err != nil || len(rows) != 1 || rows[0].Body != body {
		t.Fatal("混排消息回读与原文不一致", rows, err)
	}
}

// 展示方式随这一条消息落库。旧消息、同一版作品再次分享、重放工具和成员回读都走正式路径。
func TestSendMessageInlineArtifact(t *testing.T) {
	s, room, member := fixture(t)
	box := NewEngine(s, nil, testConfig()).Tools
	work := addWork(t, s, room, member, "research")
	run := func(call ToolCall) toolReceipt {
		t.Helper()
		raw, err := box.Execute(t.Context(), room, member, work, call)
		var r toolReceipt
		if err != nil || json.Unmarshal([]byte(raw), &r) != nil || r.Status != "succeeded" {
			t.Fatal(raw, err)
		}
		return r
	}
	html := run(toolCall("save_artifact", map[string]any{"format": "html", "title": "留个记号", "content": "<input type=checkbox>"}))
	note := run(toolCall("save_artifact", map[string]any{"format": "markdown", "title": "说明", "content": "点击勾选"}))
	evidence := []string{html.ID, note.ID}
	run(toolCall("send_message", map[string]any{"messages": []string{"先收好。"}, "evidence": evidence}))

	// 以缺少展示字段的旧库模拟升级，已有 HTML 不会因升级而自动运行。
	if _, err := s.db.Exec("ALTER TABLE messages DROP COLUMN inline_html"); err != nil {
		t.Fatal(err)
	}
	if err := s.initIM(); err != nil {
		t.Fatal(err)
	}

	// 多气泡保留每条消息的成果引用，最后一条才内嵌 HTML，Markdown 一直显示普通卡片。
	share := toolCall("send_message", map[string]any{"messages": []string{"又找到了。", "这里可以直接勾。"}, "evidence": evidence, "inline": true})
	first := run(share)
	if again := run(share); again.ID != first.ID {
		t.Fatal("重放生成了不同回执", first, again)
	}
	run(toolCall("send_message", map[string]any{"messages": []string{"这是普通卡片。"}, "evidence": evidence, "inline": false}))
	read := run(toolCall("read_conversation", map[string]any{"conversation_id": room.ID}))
	var result struct{ Messages []Message }
	if err := json.Unmarshal(read.Result, &result); err != nil || len(result.Messages) != 4 {
		t.Fatal(string(read.Result), err)
	}
	for i, msg := range result.Messages {
		if len(msg.Artifacts) != 2 || !slices.Equal(msg.Evidence, evidence) {
			t.Fatal("分享的作品或出处发生变化", msg)
		}
		for _, a := range msg.Artifacts {
			if want := i == 2 && a.Format == "html"; a.Inline != want || a.Version != 1 || strings.Contains(asJSON(a), `"inline":`) != want {
				t.Fatal("消息、格式或版本的展示设置错误", i, a)
			}
		}
	}
}
