package dropby

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestInvalidOpenAICallIDsCannotPublishMessages(t *testing.T) {
	// 同批即使有一条有效的发送，缺号或重复号也不能执行半批。验证工作入口、
	// 聊天记录和实际用量，再单独验证旧版本已落盘的同类断点。
	for _, invalidID := range []string{"", "first"} {
		name := "missing"
		if invalidID != "" {
			name = "duplicate"
		}
		t.Run(name, func(t *testing.T) {
			s, c, m := fixture(t)
			first := toolCall("send_message", map[string]any{"messages": []string{"第一条"}})
			second := toolCall("send_message", map[string]any{"messages": []string{"第二条"}})
			first.ID, second.ID = "first", invalidID
			var output []map[string]string
			for _, call := range []ToolCall{first, second} {
				item := map[string]string{"type": "function_call", "name": call.Function.Name, "arguments": call.Function.Arguments}
				if call.ID != "" {
					item["call_id"] = call.ID
				}
				output = append(output, item)
			}
			// 若错误批次被放行，模型也能正常完成下一轮。这样测试只会因批次被错误执行而失败。
			var responses atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/responses/input_tokens" {
					_ = json.NewEncoder(w).Encode(map[string]int{"input_tokens": 240})
					return
				}
				if r.URL.Path != "/responses" {
					http.NotFound(w, r)
					return
				}
				if responses.Add(1) > 1 {
					_, _ = w.Write([]byte(`{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"{\"outcome\":\"完成\"}"}]}],"usage":{"input_tokens":200,"output_tokens":8}}`))
					return
				}
				if err := json.NewEncoder(w).Encode(map[string]any{"status": "completed", "output": output, "usage": map[string]int{"input_tokens": 120, "output_tokens": 12}}); err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			cfg := testConfig()
			cfg.setModelEndpoint(server.URL)
			e := NewEngine(s, &HTTPModel{Config: cfg, Store: s, Client: server.Client()}, cfg)
			msg := mentionedMessage(c, m, "请回复这两条")
			if err := e.Submit(msg); err != nil {
				t.Fatal(err)
			}
			work := latestChatWork(t, s, c.ID)
			err := e.process(t.Context(), work)
			if err == nil || !strings.Contains(err.Error(), "调用 ID") {
				t.Fatalf("非法批次未在模型入口被拒绝: %v", err)
			}
			usage, err := s.Usage()
			if err != nil || usage.Calls != 1 || usage.InputTokens != 120 || usage.UnsettledMicros != 0 {
				t.Fatal(usage, err)
			}
			runs, err := s.ToolRuns(c.ID, work.ID)
			if err != nil || len(runs) != 0 {
				t.Fatal(runs, err)
			}

			cp := actionCheckpoint{ID: s.ids.New("msg"), WorkID: work.ID, MemberID: m.ID, Messages: []ChatMessage{{Role: "assistant", ToolCalls: []ToolCall{first, second}}}}
			if err := s.saveAction(cp); err != nil {
				t.Fatal(err)
			}
			if err := e.process(t.Context(), work); err == nil || !strings.Contains(err.Error(), "调用 ID") {
				t.Fatalf("已保存的错误批次被继续执行: %v", err)
			}
			history, err := s.Messages(c.ID, 0, -1)
			if err != nil {
				t.Fatal(err)
			}
			for _, message := range history {
				if message.AuthorID == m.ID {
					t.Fatalf("成员意外发出了消息: %+v", message)
				}
			}
		})
	}
}

func TestToolIDRechecksTheOriginalArgumentsOnRecovery(t *testing.T) {
	s, c, m := fixture(t)
	e := NewEngine(s, nil, testConfig())
	w := addWork(t, s, c, m, "chat")
	call := toolCall("send_message", map[string]any{"messages": []string{"已送达"}})
	raw, err := e.Tools.Execute(t.Context(), c, m, w, call)
	if err != nil {
		t.Fatal(err)
	}
	var sent toolReceipt
	if err := json.Unmarshal([]byte(raw), &sent); err != nil || sent.Status != "succeeded" {
		t.Fatal(raw, err)
	}
	if _, err := s.db.Exec("UPDATE tool_runs SET arguments=? WHERE id=?", `{ "messages" : [ "已送达" ] }`, sent.ID); err != nil {
		t.Fatal(err)
	}
	// 原来存储的空白不会破坏同一次回放。新的正文即使借用旧号，也不能拿走旧回执。
	if replay, err := e.Tools.Execute(t.Context(), c, m, w, call); err != nil || replay != raw {
		t.Fatal(replay, err)
	}
	call.Function.Arguments = asJSON(map[string]any{"messages": []string{"不同的消息"}})
	if replay, err := e.Tools.Execute(t.Context(), c, m, w, call); err == nil || replay != "" {
		t.Fatal(replay, err)
	}
	restored, err := e.resumeReceipts([]ChatMessage{{Role: "assistant", ToolCalls: []ToolCall{call}}}, w, m)
	if err != nil || len(restored) != 2 || !strings.Contains(restored[1].Content, `"status":"failed"`) || strings.Contains(restored[1].Content, sent.ID) {
		t.Fatal(restored, err)
	}
	history, err := s.Messages(c.ID, 0, -1)
	if err != nil || len(history) != 1 || history[0].Body != "已送达" {
		t.Fatal(history, err)
	}
}

func TestChatCardMessageCollisionAndRestart(t *testing.T) {
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "chat")
	call := toolCall("chat_card", map[string]any{"kind": "poll", "text": "周末去哪？", "options": []string{"山上", "海边"}})
	hash := callDigest(w.ID, m.ID, call.ID)
	occupied := "msg_" + hash[:16]
	if err := s.Publish(Message{ID: occupied, ConversationID: c.ID, AuthorID: "user", Body: "旧的普通消息", CreatedAt: now()}, c.Revision); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(s.path)
	s.Close()
	active, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer active.Close()
	e := NewEngine(active, nil, testConfig())
	raw, err := e.Tools.Execute(t.Context(), c, m, w, call)
	var published toolReceipt
	var card struct {
		MessageID string `json:"message_id"`
	}
	if err != nil || json.Unmarshal([]byte(raw), &published) != nil || published.Status != "succeeded" || json.Unmarshal(published.Result, &card) != nil || card.MessageID != "msg_"+hash[:20] {
		t.Fatal(raw, err)
	}
	// 回执丢失时，读取实际落库的原卡。再次执行也只能找到原来的那一张。
	if _, err := active.db.Exec("UPDATE tool_runs SET status='running',result='' WHERE id=?", published.ID); err != nil {
		t.Fatal(err)
	}
	restore := func() toolReceipt {
		t.Helper()
		history, err := e.resumeReceipts([]ChatMessage{{Role: "assistant", ToolCalls: []ToolCall{call}}}, w, m)
		var r toolReceipt
		if err != nil || len(history) != 2 || json.Unmarshal([]byte(history[1].Content), &r) != nil {
			t.Fatal(history, err)
		}
		return r
	}
	if r := restore(); r.Status != "succeeded" || !strings.Contains(string(r.Result), card.MessageID) {
		t.Fatal(r)
	}
	if _, err := e.Tools.Execute(t.Context(), c, m, w, call); err != nil {
		t.Fatal(err)
	}
	page := preferenceRequest(NewHandler(e), "GET", "/api/conversations/"+c.ID+"/messages", nil)
	var chat chatMessagePage
	if page.Code != 200 || json.Unmarshal(page.Body.Bytes(), &chat) != nil || len(chat.Messages) != 2 || chat.Messages[0].ID != occupied || chat.Messages[0].Card != nil || chat.Messages[1].ID != card.MessageID || chat.Messages[1].Card == nil {
		t.Fatalf("聊天中应有一条普通消息和一张新卡: %d %s", page.Code, page.Body)
	}
	// 模拟旧版留下的中断记录，它的目标编号恰好是那条普通消息。恢复不能假报已发卡。
	if _, err := active.db.Exec("UPDATE tool_runs SET id=?,status='running',result='' WHERE id=?", "tool_"+hash[:16], published.ID); err != nil {
		t.Fatal(err)
	}
	if r := restore(); r.Status != "unconfirmed" {
		t.Fatal(r)
	}
	raw, err = e.Tools.Execute(t.Context(), c, m, w, call)
	var old toolReceipt
	if err != nil || json.Unmarshal([]byte(raw), &old) != nil || old.Status != "failed" {
		t.Fatal(raw, err)
	}
}

// 人为占用本次调用的前 16 位。新调用须延长，两个气泡均使用最终分配的号。
// 重开数据库后模拟回执丢失，恢复只能认领这次发送，不能复用碰撞记录或重复发言。
func TestShortToolIDCollisionAndRestart(t *testing.T) {
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "chat")
	call := toolCall("send_message", map[string]any{"messages": []string{"第一条", "第二条"}})
	hash := callDigest(w.ID, m.ID, call.ID)
	occupied := "tool_" + hash[:16]
	if err := s.RecordTool(ToolRun{ID: occupied, WorkID: w.ID, MemberID: m.ID, CallID: "different-origin", ConversationID: c.ID, Name: "search", Status: "succeeded", Result: `{"older":true}`, CreatedAt: now()}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(s.path)
	s.Close()
	active, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer active.Close()
	e := NewEngine(active, nil, testConfig())
	raw, err := e.Tools.Execute(t.Context(), c, m, w, call)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		ID     string `json:"tool_run_id"`
		Result sendReceipt
	}
	if err = json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	base := "msg_" + hash[:20]
	if result.ID != "tool_"+hash[:20] || len(result.Result.MessageIDs) != 2 || result.Result.MessageIDs[0] != base || result.Result.MessageIDs[1] != base+"_2" {
		t.Fatal(raw)
	}
	if _, err = active.db.Exec("UPDATE tool_runs SET status='running',result='' WHERE id=?", result.ID); err != nil {
		t.Fatal(err)
	}
	active.Close()
	reopened, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	e = NewEngine(reopened, nil, testConfig())
	history, err := e.resumeReceipts([]ChatMessage{{Role: "assistant", ToolCalls: []ToolCall{call}}}, w, m)
	if err != nil || len(sentContextMessages(history)) != 2 {
		t.Fatal(history, err)
	}
	if _, err = e.Tools.Execute(t.Context(), c, m, w, call); err != nil {
		t.Fatal(err)
	}
	rows, err := reopened.Messages(c.ID, 0, -1)
	if err != nil || len(rows) != 2 {
		t.Fatal(rows, err)
	}
	var prior string
	if err = reopened.db.QueryRow("SELECT result FROM tool_runs WHERE id=?", occupied).Scan(&prior); err != nil || prior != `{"older":true}` {
		t.Fatal(prior, err)
	}
}
