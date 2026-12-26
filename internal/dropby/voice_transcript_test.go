package dropby

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func voiceFixture(t *testing.T) (*Store, Conversation, Member, voiceRecord) {
	t.Helper()
	s, _, m := fixture(t)
	c, err := s.CreateConversation(m.Name, "direct", []string{m.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	v := voiceRecord{1, c.ID, m.ID, time.Now().Add(-time.Minute)}
	if err = s.beginVoice(v); err != nil {
		t.Fatal(err)
	}
	return s, c, m, v
}

func voicePart(t *testing.T, s *Store, v voiceRecord, who, body string, at int64) {
	t.Helper()
	event := liveEvent{Type: "session." + who + "_transcript.delta", EventID: fmt.Sprintf("%s_%d", who, at), Delta: body, Start: at, End: at + 100}
	if err := s.recordFragment(v, event); err != nil {
		t.Fatal(err)
	}
}

// 三次读取分别检查挂断即发消息、整理完成后的实际模型输入和原件回读。
// 另一声道插入的“嗯”既不能打断真人本句，也不能被清理成空白。
func TestVoiceDialogueContinuity(t *testing.T) {
	s, c, m, v := voiceFixture(t)
	voicePart(t, s, v, "input", "我想，我想", 10)
	voicePart(t, s, v, "output", "嗯", 115)
	voicePart(t, s, v, "input", "辞职……不，我先聊聊。", 210)
	voicePart(t, s, v, "input", "辞职……不，我先聊聊。", 210)
	voicePart(t, s, v, "output", "真的，真的？", 1850)
	if err := s.endVoice(v, 3*time.Second); err != nil {
		t.Fatal(err)
	}
	turns, err := s.messagesAfter(c.ID, 0, 0, -1)
	if err != nil || len(turns) != 3 || turns[0].Body != "我想，我想辞职……不，我先聊聊。" || turns[1].Body != "嗯" || turns[1].AuthorID != m.ID {
		t.Fatal(turns, err)
	}
	before := turns[0].Body
	var received []ChatMessage
	e := NewEngine(s, modelFunc(func(ctx context.Context, in []ChatMessage, defs []ToolDefinition, j bool) (ChatMessage, error) {
		call, _ := ctx.Value(usageCallKey{}).(usageCall)
		if call.purpose == "voice_cleanup" {
			if len(in) != 2 || len(defs) != 0 || !j || !strings.Contains(in[1].Content, before) || strings.Contains(in[0].Content, m.Profile) {
				t.Fatal(in)
			}
			return jsonReply(map[string]any{"edits": []voiceEdit{
				{turns[0].ID, "我想，我想", "我想"}, {turns[1].ID, "嗯", ""}, {turns[2].ID, "真的，真的？", "确定？"},
			}}), nil
		}
		received, _ = memberRequestMessages(in)
		return jsonReply(map[string]string{"outcome": "已经接上刚才的话"}), nil
	}), testConfig())
	if err = e.cleanVoice(t.Context(), v); err != nil {
		t.Fatal(err)
	}
	history, err := s.voiceHistory(c.ID, m)
	if err != nil || len(history) != 3 || history[0].Role != "user" || history[1].Role != "assistant" || history[1].Content[0].Type != "output_text" || history[0].Content[0].Text != "我想辞职……不，我先聊聊。" {
		t.Fatal(history, err)
	}
	raw, err := s.readMessage(c.ID, turns[0].ID, 0, -1)
	if err != nil || !strings.Contains(asJSON(raw), before) {
		t.Fatal(raw, err)
	}
	// 通话没有触发聊天。接下来的文字只触发一次正常行动，电话里的话不作为新请求。
	jobs, _ := s.Works(c.ID)
	if len(jobs) != 0 {
		t.Fatal(jobs)
	}
	follow := userMessage(c, "你觉得呢？")
	if err = e.Submit(follow); err != nil {
		t.Fatal(err)
	}
	jobs, _ = s.Works(c.ID)
	if len(jobs) != 1 {
		t.Fatal(jobs)
	}
	if _, err = e.memberAction(t.Context(), c, m, jobs[0]); err != nil {
		t.Fatal(err)
	}
	wire := asJSON(received)
	if strings.Contains(wire, "call_only") || !strings.Contains(wire, "消息通过 send_message 发出") {
		t.Fatal("电话规则污染了挂断后的普通私聊", wire)
	}
	if strings.Contains(wire, before) || strings.Count(wire, "我想辞职……不，我先聊聊。") != 1 || !strings.Contains(wire, "真的，真的？") || !strings.Contains(wire, "嗯") {
		t.Fatal(wire)
	}
	var scene struct {
		New []string `json:"new_message_ids"`
	}
	if err = json.Unmarshal([]byte(received[len(received)-1].Content), &scene); err != nil || len(scene.New) != 1 || scene.New[0] != follow.ID {
		t.Fatal(scene, err, wire)
	}
}

// 已经整理掉的原话、工具参数和资料不回灌。新话、原便笺和近期关注各交付一次。
func TestVoiceHistorySelection(t *testing.T) {
	s, c, m, _ := voiceFixture(t)
	old := userMessage(c, "已经放下的旧事")
	keep := userMessage(c, "之前选中的一句")
	for _, msg := range []Message{old, keep, userMessage(c, "刚才那句")} {
		if err := s.Publish(msg, c.Revision); err != nil {
			t.Fatal(err)
		}
	}
	hist := []ChatMessage{{Role: "user", Content: organizedContextPrefix + asJSON(organizedContext{Note: "等猫回来", Messages: []Message{keep}})}, {Role: "tool", Content: "私人资料正文"}}
	if _, err := s.db.Exec("INSERT INTO working_contexts(conversation_id,member_id,seen,messages) VALUES(?,?,2,?)", c.ID, m.ID, asJSON(hist)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("UPDATE personal_activity SET body='最近在玩胶片' WHERE member_id=?", m.ID); err != nil {
		t.Fatal(err)
	}
	h, err := s.voiceHistory(c.ID, m)
	text := asJSON(h)
	if err != nil || strings.Contains(text, old.Body) || strings.Contains(text, "私人资料正文") {
		t.Fatal(text, err)
	}
	for _, word := range []string{keep.Body, "刚才那句", "等猫回来", "最近在玩胶片"} {
		if strings.Count(text, word) != 1 {
			t.Fatal(text)
		}
	}
	for i := range 145 {
		if err = s.Publish(userMessage(c, fmt.Sprintf("消息%d", i)), c.Revision); err != nil {
			t.Fatal(err)
		}
	}
	h, err = s.voiceHistory(c.ID, m)
	if err != nil || len(h) != 128 || h[len(h)-1].Content[0].Text != "消息144" {
		t.Fatal(len(h), err)
	}
}

// 断线重启补录已经落盘的片段。整理失败、无预算都保留原始双人交流。
func TestVoiceRecoverAndFallback(t *testing.T) {
	s, c, _, v := voiceFixture(t)
	voicePart(t, s, v, "input", "先别聊", 50)
	voicePart(t, s, v, "output", "好。", 1300)
	if err := s.recoverVoice(); err != nil {
		t.Fatal(err)
	}
	if err := s.recoverVoice(); err != nil {
		t.Fatal(err)
	}
	e := NewEngine(s, modelFunc(func(context.Context, []ChatMessage, []ToolDefinition, bool) (ChatMessage, error) {
		return ChatMessage{}, ErrBudget
	}), testConfig())
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { e.runVoiceCleanup(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	for until := time.Now().Add(2 * time.Second); ; time.Sleep(time.Millisecond) {
		var state string
		if err := s.db.QueryRow("SELECT state FROM voice_calls WHERE id=1").Scan(&state); err != nil {
			t.Fatal(err)
		}
		if state == "raw" {
			break
		}
		if time.Now().After(until) {
			t.Fatal(state)
		}
	}
	turns, err := s.messagesAfter(c.ID, 0, 0, -1)
	if err != nil || len(turns) != 2 || turns[0].Body != "先别聊" {
		t.Fatal(turns, err)
	}
	room, err := s.Conversation(c.ID)
	if err != nil || room.DiscussionPaused {
		t.Fatal(room, err)
	}
}

// 代理拒绝过大的批次后按完整发言拆分。超限与一般网络错误不能混用重试逻辑。
func TestVoiceCleanupCapacity(t *testing.T) {
	s, _, _, v := voiceFixture(t)
	voicePart(t, s, v, "input", "我我试试", 20)
	voicePart(t, s, v, "output", "你你说", 300)
	if err := s.endVoice(v, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	count := 0
	e := NewEngine(s, modelFunc(func(_ context.Context, msgs []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		count++
		var part []voiceLine
		if err := json.Unmarshal([]byte(msgs[1].Content), &part); err != nil {
			t.Fatal(err)
		}
		if len(part) > 1 {
			return ChatMessage{}, ErrContextCapacity
		}
		line := part[0]
		return jsonReply(map[string]any{"edits": []voiceEdit{{line.ID, line.Text, string([]rune(line.Text)[1:])}}}), nil
	}), testConfig())
	if err := e.cleanVoice(t.Context(), v); err != nil || count != 3 {
		t.Fatal(count, err)
	}
	got, err := s.messagesAfter(v.room, 0, 0, -1)
	if err != nil || got[0].Body != "我试试" || got[1].Body != "你说" {
		t.Fatal(got, err)
	}
}

// 同一个委托事件重发只入队一次，电话从头到尾不持有成员锁。
// 只把明确的答复送回 Live，不能转发主动发的文字、内部记录或其他工作的消息。
func TestVoiceDelegation(t *testing.T) {
	s, c, m, v := voiceFixture(t)
	voicePart(t, s, v, "input", "请帮我看看岗位", 10)
	event := liveEvent{Offset: 500}
	event.Delegation.ID = "delivery_1"
	e := NewEngine(s, nil, testConfig())
	unlock, err := e.lockMember(t.Context(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	id, err := s.voiceWork(v, event)
	if err != nil {
		t.Fatal(err)
	}
	if other, err := s.voiceWork(v, event); err != nil || other != id {
		t.Fatal(other, err)
	}
	jobs, err := s.Works(c.ID)
	if err != nil || len(jobs) != 1 || jobs[0].MemberID != m.ID || jobs[0].Kind != "research" {
		t.Fatal(jobs, err)
	}
	voicePart(t, s, v, "input", "我还想聊聊猫", 1000)
	if err = s.Publish(Message{ID: newID("msg"), AuthorID: m.ID, ConversationID: c.ID, Body: "不相关消息", CreatedAt: now()}, c.Revision); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"查好了。", strings.Repeat("有三个方向。", 130)} {
		if err = s.Publish(Message{ID: newID("msg"), AuthorID: m.ID, ConversationID: c.ID, Body: text, CreatedAt: now(), workID: id}, c.Revision); err != nil {
			t.Fatal(err)
		}
	}
	received := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		var result strings.Builder
		for {
			var data map[string]string
			if err = wsjson.Read(r.Context(), conn, &data); err != nil {
				break
			}
			if data["type"] != "session.commentary.append" || data["delegation_id"] != "delivery_1" {
				t.Error(data)
			}
			result.WriteString(data["content"])
		}
		received <- result.String()
	}))
	defer server.Close()
	conn, _, err := websocket.Dial(t.Context(), server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	body := "交给电话的结论。" + strings.Repeat("这段很长。", 155)
	if err = s.saveVoiceReply(tx, v, id, Outcome{voiceRequest: id, Reply: body, Outcome: "内部记录"}); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = s.voiceUpdates(t.Context(), conn, v); err != nil {
			t.Fatal(err)
		}
	}
	_ = conn.Close(websocket.StatusNormalClosure, "")
	if got := <-received; got != body {
		t.Fatalf("错误回流 %q", got)
	}
	if err = s.endVoice(v, 3*time.Second); err != nil {
		t.Fatal(err)
	}
	res := preferenceRequest(NewHandler(e), "GET", "/api/conversations/"+c.ID+"/voice/1?index", nil)
	var page voicePage
	if json.Unmarshal(res.Body.Bytes(), &page) != nil || len(page.Replies) != 1 || page.Replies[0] != body || strings.Contains(asJSON(page.Turns), body) {
		t.Fatal("转给电话的答复应能独立回看，不能编入原话", res.Body.String())
	}
	if job, err := s.ReadWork(c.ID, id); err != nil || job.Status != "pending" {
		t.Fatal(job, err)
	}
	if _, err = s.voiceWork(voiceRecord{id: 99}, event); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
}

// 已挂断但结算还未到。这时立即发文字也应接得上刚才的电话，
// 最终回执迟到只能更新通话时长，不能把同一段话再放到文字之后。
func TestVoiceImmediateFollowup(t *testing.T) {
	s, c, _, v := voiceFixture(t)
	voicePart(t, s, v, "input", "要不叫桂花？", 0)
	voicePart(t, s, v, "output", "嗯。", 1400)
	follow := userMessage(c, "那就这么定了")
	if err := s.AddUserMessage(follow, time.Hour); err != nil {
		t.Fatal(err)
	}
	for round := range 2 {
		got, err := s.messagesAfter(c.ID, 0, 0, -1)
		if err != nil || len(got) != 3 || got[0].Body != "要不叫桂花？" || got[1].Body != "嗯。" || got[2].ID != follow.ID {
			t.Fatal(got, err)
		}
		if round == 0 {
			if err = s.endVoice(v, 3*time.Second); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// 长通话内夹着其他消息。列表只取一张卡和文字，定位时读取命中附近的原句。
func TestVoiceHistoryPage(t *testing.T) {
	s, c, _, v := voiceFixture(t)
	for i := range 70 {
		if i == 35 {
			if err := s.AddUserMessage(userMessage(c, "补充一句文字"), time.Hour); err != nil {
				t.Fatal(err)
			}
		}
		voicePart(t, s, v, "input", fmt.Sprint(i), int64(i)*1200)
	}
	if err := s.endVoice(v, 90*time.Second); err != nil {
		t.Fatal(err)
	}
	h := NewHandler(NewEngine(s, nil, testConfig()))
	all, err := s.Messages(c.ID, 0, -1)
	if err != nil || len(all) != 71 {
		t.Fatal(len(all), err)
	}
	base := "/api/conversations/" + c.ID
	for _, query := range []string{"", "?around=" + all[40].ID} {
		res := preferenceRequest(h, "GET", base+"/messages"+query, nil)
		var page chatMessagePage
		if err = json.Unmarshal(res.Body.Bytes(), &page); err != nil || res.Code != 200 || len(page.Messages) != 2 || page.HasEarlier || page.HasLater {
			t.Fatal(query, res.Code, err, res.Body.String())
		}
		m := page.Messages[0]
		if m.ID != all[0].ID || m.VoiceTime == nil || m.VoiceTime.Count != 70 || len(m.VoiceTime.Preview) != 2 || m.VoiceTime.Duration != 90000 || page.Messages[1].ID != all[35].ID || query != "" && m.VoiceTime.Target != all[40].ID {
			t.Fatal(page)
		}
	}
	res := preferenceRequest(h, "GET", base+"/voice/1?index&message="+all[40].ID, nil)
	var detail voicePage
	if json.Unmarshal(res.Body.Bytes(), &detail) != nil || len(detail.Timeline) != 70 || detail.Offset != 15 || len(detail.Turns) != 48 || detail.Turns[24].ID != all[40].ID {
		t.Fatal(res.Body.String())
	}
	res = preferenceRequest(h, "GET", base+"/voice/1?q=69", nil)
	if strings.TrimSpace(res.Body.String()) != "[69]" {
		t.Fatal(res.Body.String())
	}
}

// 先挂断再执行队列，用真实成员执行路径调用 send_message。模型只收到一次
// 委托来由，交付带正确工作编号，后续查看与电话转达使用同一条私聊消息。
func TestVoiceWorkAfterHangup(t *testing.T) {
	s, c, m, v := voiceFixture(t)
	voicePart(t, s, v, "input", "帮我，帮我看看岗位", 10)
	event := liveEvent{Offset: 500}
	event.Delegation.ID = "delivery_job"
	id, err := s.voiceWork(v, event)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.endVoice(v, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec("UPDATE voice_turns SET clean='帮我看看岗位' WHERE call_id=?", v.id); err != nil {
		t.Fatal(err)
	}
	ok, err := s.Claim(id)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	job, err := s.ReadWork(c.ID, id)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	e := NewEngine(s, modelFunc(func(ctx context.Context, in []ChatMessage, defs []ToolDefinition, j bool) (ChatMessage, error) {
		calls++
		if calls == 1 {
			wire, _ := memberRequestMessages(in)
			text := asJSON(wire)
			if strings.Count(text, "帮我看看岗位") != 1 || strings.Contains(text, "帮我，帮我") || !strings.Contains(text, job.SourceID) || job.Instruction != "" || !strings.Contains(wire[0].Content, voiceDeliveryPrompt) || strings.Contains(text, "通过私聊交付结果") {
				t.Fatal(text)
			}
			return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{toolCall("send_message", map[string]any{"messages": []string{"找到三个岗位。"}})}}, nil
		}
		return jsonReply(map[string]string{"outcome": "已发送"}), nil
	}), testConfig())
	if err = e.process(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	var contents string
	if err = s.db.QueryRow("SELECT body FROM messages WHERE work_id=? AND conversation_id=? AND author_id=?", id, c.ID, m.ID).Scan(&contents); err != nil || contents != "找到三个岗位。" {
		t.Fatal(contents, err)
	}
}

// 用实际调度入口走到成员完成事务。结束回执和后台工作的先后顺序不固定。
// 进度不能挡住结论。只在电话说、主动发过的同一句话和内部记录都不能补发。
func TestVoiceDeliveryChoices(t *testing.T) {
	const answer = "十分钟的话，先算算返工的镜头。"
	for _, tc := range []struct {
		name                      string
		before, only, skip, plain bool
		send                      string
		count                     int
	}{
		{name: "先挂断", before: true, count: 1},
		{name: "已算完还没交给电话", count: 1},
		{name: "只在电话说", before: true, only: true},
		{name: "挂断时待交付的口头话", only: true},
		{name: "已发相同答复", before: true, send: answer, count: 1},
		{name: "先挂断后收到不同答复", before: true, send: "我正在比较。", count: 2},
		{name: "答复待转达时挂断", send: "我正在比较。", count: 2},
		{name: "只有内部结果", skip: true},
		{name: "直接说的一句话", plain: true, count: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, c, m, v := voiceFixture(t)
			voicePart(t, s, v, "input", "十分钟的短剧呢？", 10)
			event := liveEvent{Offset: 300}
			event.Delegation.ID = "one"
			work, err := s.voiceWork(v, event)
			if err != nil {
				t.Fatal(err)
			}
			finish := func() {
				t.Helper()
				if err := s.endVoice(v, 3*time.Second); err != nil {
					t.Fatal(err)
				}
			}
			if tc.before {
				finish()
			}
			posted := false
			e := NewEngine(s, modelFunc(func(_ context.Context, in []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
				wire, _ := memberRequestMessages(in)
				if strings.Count(wire[0].Content, voiceDeliveryPrompt) != 1 || strings.Contains(wire[0].Content, "消息通过 send_message 发出") || strings.Contains(asJSON(wire), "处理这次电话中与触发原话相关的请求") {
					t.Fatal(wire)
				}
				if tc.send != "" && !posted {
					posted = true
					return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{toolCall("send_message", map[string]any{"messages": []string{tc.send}})}}, nil
				}
				if tc.plain {
					return ChatMessage{Role: "assistant", Content: answer}, nil
				}
				out := Outcome{Outcome: "已经查到", CallOnly: tc.only}
				if !tc.skip {
					out.Reply = answer
				}
				return jsonReply(out), nil
			}), testConfig())
			if ok, err := s.Claim(work); err != nil || !ok {
				t.Fatal(ok, err)
			}
			jobs, err := s.Works(c.ID)
			if err != nil || len(jobs) != 1 {
				t.Fatal(jobs, err)
			}
			if err = e.process(t.Context(), jobs[0]); err != nil {
				t.Fatal(err)
			}
			check := func(want int, last string) {
				t.Helper()
				var count int
				var text string
				if err := s.db.QueryRow("SELECT count(*),coalesce(group_concat(body,'' ORDER BY seq),'') FROM messages WHERE conversation_id=? AND author_id=?", c.ID, m.ID).Scan(&count, &text); err != nil || count != want || text != last {
					t.Fatal("私聊", count, text, err)
				}
			}
			if !tc.before {
				if tc.send != "" {
					check(1, tc.send)
				} else {
					check(0, "")
				}
			}
			finish()
			finish()
			want := ""
			if tc.count == 1 {
				want = answer
			}
			if tc.count == 2 {
				want = tc.send + answer
			}
			check(tc.count, want)
			res := preferenceRequest(NewHandler(e), "GET", "/api/conversations/"+c.ID+"/voice/1?index", nil)
			if res.Code != 200 || strings.Contains(res.Body.String(), answer) || strings.Contains(res.Body.String(), "已经查到") {
				t.Fatal(res.Body.String())
			}
		})
	}
}

func voiceSockets(t *testing.T, ctx context.Context) (*websocket.Conn, *websocket.Conn) {
	t.Helper()
	// 本地两端使用同一套事件格式，可以直接核对发给电话的内容。
	serverSide := make(chan *websocket.Conn, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		serverSide <- conn
	}))
	t.Cleanup(server.Close)
	client, _, err := websocket.Dial(ctx, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.CloseNow() })
	remote := <-serverSide
	t.Cleanup(func() { remote.CloseNow() })
	return client, remote
}

// 走真实的委托事件、作品公开回执和浏览器阅读请求。只有语音供应商在本机模拟。
// 第一个委托分享作品，第二个指向选段，第三个已关闭阅读器，不能沿用上次指向。
func TestVoiceReading(t *testing.T) {
	s, c, m, v := voiceFixture(t)
	cfg := testConfig()
	e := NewEngine(s, nil, cfg)
	handler := NewHandler(e)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	updates, leave := e.Hub.Subscribe()
	defer leave()
	call, err := s.reserveCall(withUsageCall(ctx, usageCall{member: m.ID, room: c.ID}), cfg, voiceCost(liveInitialSeconds), "live", liveModel, "voice")
	if err != nil {
		t.Fatal(err)
	}
	defer s.finishUsageCall(call, "", false)
	client, remote := voiceSockets(t, ctx)
	artifacts := make(chan Artifact, 4)
	done := make(chan error, 1)
	go func() {
		done <- e.watchVoice(ctx, client, cfg, call, time.Now(), time.Second, v, func(a Artifact) { artifacts <- a })
	}()
	request := func(id string) Work {
		t.Helper()
		event := liveEvent{Type: "session.delegation.created"}
		event.Delegation.ID = id
		if err := wsjson.Write(ctx, remote, event); err != nil {
			t.Fatal(err)
		}
		for {
			select {
			case <-updates:
				var work string
				if s.db.QueryRow("SELECT work_id FROM voice_requests WHERE delegation=?", id).Scan(&work) == nil {
					w, err := s.ReadWork(c.ID, work)
					if err != nil {
						t.Fatal(err)
					}
					return w
				}
			case err := <-done:
				t.Fatal("委托中断", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
	}
	voicePart(t, s, v, "input", "帮我写篇东西", 10)
	w := request("write")
	result, err := e.Tools.Execute(ctx, c, m, w, toolCall("save_artifact", map[string]string{"title": "光", "content": "写在前面。\n\n这里亮一些。", "format": "markdown"}))
	var saved struct {
		Run string `json:"tool_run_id"`
	}
	if err != nil || json.Unmarshal([]byte(result), &saved) != nil || saved.Run == "" {
		t.Fatal(result, err)
	}
	list, err := s.Artifacts(c.ID)
	if err != nil || len(list) != 1 {
		t.Fatal(result, err)
	}
	a := list[0]
	path := "/api/conversations/" + c.ID + "/voice/1/reading"
	page := voiceSelection{ID: a.ID, Version: 1}
	if res := preferenceRequest(handler, "POST", path, page); res.Code == 200 {
		t.Fatal("尚未分享的作品进入通话")
	}
	result, err = e.Tools.Execute(ctx, c, m, w, toolCall("send_message", map[string]any{"messages": []string{"写好了"}, "evidence": []string{saved.Run}}))
	if err != nil || !strings.Contains(result, "msg_") {
		t.Fatal(result, err)
	}
	select {
	case err := <-done:
		t.Fatal("服务已断开", err)
	case item := <-artifacts:
		if item.ID != a.ID || item.Version != 1 || item.Content != "" {
			t.Fatal(item)
		}
	case <-ctx.Done():
		t.Fatal("没有收到作品")
	}
	post := func(q voiceSelection, want string) {
		t.Helper()
		res := preferenceRequest(handler, "POST", path, q)
		if res.Code != 200 {
			t.Fatal(res.Body.String())
		}
		if want == "" {
			return
		}
		var frame map[string]any
		if err := wsjson.Read(ctx, remote, &frame); err != nil || frame["type"] != "session.thinking.append" || frame["content"] != want || frame["delegation_id"] != nil {
			t.Fatal(frame, err)
		}
	}
	post(page, "对方正在查看《光》，作品编号 "+a.ID+"，第 1 版。")
	page.Text = "这里亮一些。"
	post(page, "对方选中了《光》第 1 版中的这段内容：\n「这里亮一些。」")
	voicePart(t, s, v, "input", "这一段为什么这样写", 2100)
	follow := request("explain")
	if !strings.Contains(follow.Reason, a.ID) || strings.Count(follow.Reason, page.Text) != 1 || strings.Contains(follow.Reason, "写在前面") || follow.Instruction != "" {
		t.Fatal(follow)
	}
	// 从真实成员请求确认所选段落确实到了后台。工作完成后只给电话送一次口头答复。
	e.Model = modelFunc(func(_ context.Context, in []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		wire, _ := memberRequestMessages(in)
		if strings.Count(asJSON(wire), page.Text) != 1 || strings.Contains(asJSON(wire), "写在前面。") {
			t.Fatal(asJSON(wire))
		}
		return jsonReply(Outcome{Outcome: "已答复", Reply: "想让你看到阳光。"}), nil
	})
	if ok, err := s.Claim(follow.ID); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err = e.process(ctx, follow); err != nil {
		t.Fatal(err)
	}
	var frame map[string]any
	if err := wsjson.Read(ctx, remote, &frame); err != nil || frame["content"] != "想让你看到阳光。" || frame["type"] != "session.commentary.append" || frame["delegation_id"] != "explain" {
		t.Fatal(err, frame)
	}
	var n int
	if err = s.db.QueryRow("SELECT count(*) FROM messages WHERE work_id=?", follow.ID).Scan(&n); err != nil || n != 0 {
		t.Fatal("通话答复多发了私聊", n, err)
	}
	post(voiceSelection{}, "")
	voicePart(t, s, v, "input", "还有件别的事", 4100)
	if other := request("another"); other.Reason != "语音通话中的请求" {
		t.Fatal(other)
	}
	if err := remote.Write(ctx, websocket.MessageText, []byte(`{"type":"session.closed","usage":{"seconds":8}}`)); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if res := preferenceRequest(handler, "POST", path, page); res.Code != 404 {
		t.Fatal("结束后仍在发送选段")
	}
}

// 委托先于第一句转写，发送作品入口时其他房间占满通知队列。工作完成后
// 不再发任何同房间提醒，电话仍要在下一个续费点取到原答复。
func TestVoiceMissedNotification(t *testing.T) {
	s, c, m, v := voiceFixture(t)
	cfg := testConfig()
	e := NewEngine(s, modelFunc(func(_ context.Context, _ []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		return jsonReply(Outcome{Outcome: "写好了", Reply: "结论在第二节。"}), nil
	}), cfg)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	call, err := s.reserveCall(withUsageCall(ctx, usageCall{member: m.ID, room: c.ID}), cfg, voiceCost(liveInitialSeconds), "live", liveModel, "voice")
	if err != nil {
		t.Fatal(err)
	}
	defer s.finishUsageCall(call, "", false)
	client, remote := voiceSockets(t, ctx)
	ready, leave := e.Hub.Subscribe()
	defer leave()
	blocked, resume := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- e.watchVoice(ctx, client, cfg, call, time.Now().Add(-13*time.Second), time.Second, v, func(_ Artifact) {
			close(blocked)
			select {
			case <-resume:
			case <-ctx.Done():
			}
		})
	}()
	for _, frame := range []string{
		`{"type":"session.delegation.created","offset_ms":900,"delegation":{"id":"write"}}`,
		`{"type":"session.input_transcript.delta","start_ms":10,"end_ms":800,"delta":"写篇东西"}`,
	} {
		if err := remote.Write(ctx, websocket.MessageText, []byte(frame)); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-ready:
	case err := <-done:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	jobs, err := s.Works(c.ID)
	if err != nil || len(jobs) != 1 {
		t.Fatal(jobs, err)
	}
	w := jobs[0]
	raw, err := e.Tools.Execute(ctx, c, m, w, toolCall("save_artifact", map[string]string{"title": "光", "content": "这是正文", "format": "markdown"}))
	var saved struct {
		Run string `json:"tool_run_id"`
	}
	if err != nil || json.Unmarshal([]byte(raw), &saved) != nil || saved.Run == "" {
		t.Fatal(raw, err)
	}
	if err := s.Publish(Message{ID: newID("msg"), AuthorID: m.ID, ConversationID: c.ID, Body: "作品", Evidence: []string{saved.Run}, CreatedAt: now(), workID: w.ID}, c.Revision); err != nil {
		t.Fatal(err)
	}
	e.Hub.Publish(c.ID)
	select {
	case <-blocked:
	case err := <-done:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// 先清掉作品保存时可能已排队的同房间提醒。若留着一条，它就能
	// 顺便读到稍后才提交的结论，测试也就没有模拟到真正的通知丢失。
	e.Hub.mu.Lock()
	for sub := range e.Hub.subscribers {
		for len(sub) > 0 {
			<-sub
		}
	}
	e.Hub.mu.Unlock()
	for range cap(ready) {
		e.Hub.Publish("other")
	}
	if ok, err := s.Claim(w.ID); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err := e.process(ctx, w); err != nil {
		t.Fatal(err)
	}
	e.Hub.Publish(c.ID)
	close(resume)
	var got map[string]any
	if err := wsjson.Read(ctx, remote, &got); err != nil || got["delegation_id"] != "write" || got["content"] != "结论在第二节。" {
		t.Fatal(got, err)
	}
	var reserved int64
	if err := s.db.QueryRow("SELECT reserved_micros FROM usage_calls WHERE id=?", call.id).Scan(&reserved); err != nil || reserved != voiceCost(30) {
		t.Fatal(reserved, err)
	}
	if err := remote.Write(ctx, websocket.MessageText, []byte(`{"type":"session.closed","usage":{"seconds":16}}`)); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// 先收到委托，字幕却按“新话题、原问题”的顺序到达。两项委托分别等待，
// 其中一项有了原话不能清空另一项。服务端已发 close 后也可能收到挂断前的委托。
func TestVoiceOutOfOrderAndClosing(t *testing.T) {
	for _, mode := range []string{"交错到达", "收尾时补到原请求", "缺失原话"} {
		t.Run(mode, func(t *testing.T) {
			s, c, m, v := voiceFixture(t)
			cfg := testConfig()
			e := NewEngine(s, nil, cfg)
			ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
			defer cancel()
			run, hangup := context.WithCancel(ctx)
			defer hangup()
			call, err := s.reserveCall(withUsageCall(ctx, usageCall{member: m.ID, room: c.ID}), cfg, voiceCost(liveInitialSeconds), "live", liveModel, "voice")
			if err != nil {
				t.Fatal(err)
			}
			defer s.finishUsageCall(call, "", false)
			conn, peer := voiceSockets(t, ctx)
			done := make(chan error, 1)
			go func() { done <- e.watchVoice(run, conn, cfg, call, time.Now(), 2*time.Second, v, func(Artifact) {}) }()
			send := func(event liveEvent) {
				t.Helper()
				if err := wsjson.Write(ctx, peer, event); err != nil {
					t.Fatal(err)
				}
			}
			delegate := func(id string, at int64) {
				event := liveEvent{Type: "session.delegation.created", Offset: at}
				event.Delegation.ID = id
				send(event)
			}
			part := func(at int64, body string) {
				send(liveEvent{Type: "session.input_transcript.delta", EventID: fmt.Sprint(at), Start: at, End: at + 100, Delta: body})
			}
			if mode == "收尾时补到原请求" {
				hangup()
				var closeEvent liveEvent
				if err = wsjson.Read(ctx, peer, &closeEvent); err != nil || closeEvent.Type != "session.close" {
					t.Fatal(closeEvent, err)
				}
			}
			delegate("first", 1200)
			if mode == "交错到达" {
				delegate("second", 4200)
			}
			part(4000, "新话题")
			if mode != "缺失原话" {
				part(1000, "原问题")
			}
			delegate("first", 1200) // 上游重发同一编号
			end := liveEvent{Type: "session.closed"}
			seconds := int64(5)
			end.Usage.Seconds = &seconds
			send(end)
			select {
			case err = <-done:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if mode == "缺失原话" {
				if err == nil || !strings.Contains(err.Error(), "未收到对应的语音转写") {
					t.Fatal(err)
				}
				tasks, err := s.Works(c.ID)
				if err != nil || len(tasks) != 0 {
					t.Fatal(tasks, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err = s.endVoice(v, 5*time.Second); err != nil {
				t.Fatal(err)
			}
			want := map[string]string{"first": "原问题"}
			if mode == "交错到达" {
				want["second"] = "新话题"
			}
			for id, body := range want {
				var got string
				if err = s.db.QueryRow(`SELECT m.body FROM voice_requests q JOIN work w ON q.work_id=w.id JOIN messages m ON w.source_id=m.id
 WHERE q.call_id=? AND q.delegation=?`, v.id, id).Scan(&got); err != nil || got != body {
					t.Fatal(id, got, err)
				}
			}
		})
	}
}

// 服务中断前收到无时间戳的片段，恢复后的时长和进行中都可能是零。
// 卡片、阅读器要同时根据真实通话状态判断，不用时长代替状态。
func TestVoiceZeroDurationState(t *testing.T) {
	s, c, _, v := voiceFixture(t)
	if err := s.recordFragment(v, liveEvent{Type: "session.input_transcript.delta", Delta: "你好"}); err != nil {
		t.Fatal(err)
	}
	if err := s.syncRoomVoice(c.ID, ""); err != nil {
		t.Fatal(err)
	}
	h := NewHandler(NewEngine(s, nil, testConfig()))
	for _, live := range []bool{true, false} {
		if !live {
			if err := s.recoverVoice(); err != nil {
				t.Fatal(err)
			}
		}
		path := "/api/conversations/" + c.ID
		var list struct{ Messages []Message }
		res := preferenceRequest(h, "GET", path, nil)
		if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil || len(list.Messages) != 1 {
			t.Fatal(list, err)
		}
		card := list.Messages[0].VoiceTime
		if card == nil || card.Live != live || card.Duration != 0 {
			t.Fatal(card)
		}
		res = preferenceRequest(h, "GET", path+"/voice/1?index", nil)
		var page voicePage
		if err := json.Unmarshal(res.Body.Bytes(), &page); err != nil || page.Live != live || page.Duration != 0 || !strings.Contains(res.Body.String(), `"live":`) {
			t.Fatal(page, err)
		}
	}
}
