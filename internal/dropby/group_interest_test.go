package dropby

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// 用两个模拟场景走实际 HTTP 请求。第一份判断发出后再追加消息，否定只消费第一份快照。
func TestGroupInterestSnapshotsAndRoute(t *testing.T) {
	s, c, m := fixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	first, finish := make(chan struct{}), make(chan struct{})
	var judges, actions atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model        string
			Input        json.RawMessage
			Instructions string
			Tools        []json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		request := string(req.Input)
		// 判断与行动使用同一份已整理的历史。取出真实请求来核对，防止跨模型
		// 编码时把旧工具回执丢掉，或把旧行动的任务、最终记录又当成指令。
		for _, text := range []string{"同伴选好纸色后再继续", "样纸已经送达", "第一句"} {
			if strings.Count(request, text) != 1 {
				t.Errorf("%s 未正确续接 %q", req.Model, text)
			}
		}
		if strings.Contains(req.Instructions+request, "过期的行动要求") || strings.Contains(request, "只供运行记录") {
			t.Error("仍在交付旧指令或旧结论")
		}
		out := `{}`
		switch req.Model {
		case "gpt-6-luna":
			n := judges.Add(1)
			if len(req.Tools) != 0 || !strings.Contains(req.Instructions+request, m.Profile) {
				t.Error("判断请求缺少人格或携带了工具")
			}
			var turns []struct{ Content json.RawMessage }
			if err := json.Unmarshal(req.Input, &turns); err != nil {
				t.Error(err)
				return
			}
			var snapshot struct {
				Boards []boardView `json:"whiteboards"`
				All    []Message
				New    []string `json:"new_message_ids"`
			}
			// Responses 会按内容块编码用户输入，回读真正发给供应商的 JSON。
			for _, turn := range turns {
				var body string
				if json.Unmarshal(turn.Content, &body) != nil {
					var parts []struct{ Text string }
					_ = json.Unmarshal(turn.Content, &parts)
					for _, p := range parts {
						body += p.Text
					}
				}
				if _, batch, ok := messageBlock(ChatMessage{Role: "user", Content: body}); ok {
					snapshot.All = append(snapshot.All, batch...)
				}
				_ = json.Unmarshal([]byte(body), &snapshot)
			}
			if len(snapshot.Boards) != 1 || snapshot.Boards[0].Content != "确认款式后再排版" || !strings.Contains(req.Instructions+request, "想说点什么，或做点什么") {
				t.Error("实际快速判断没有读到白板和行动提示")
			}
			var fresh []string
			for _, msg := range snapshot.All {
				if contains(snapshot.New, msg.ID) {
					fresh = append(fresh, msg.Body)
				}
			}
			if n == 1 {
				if !reflect.DeepEqual(fresh, []string{"第一句", "第二句"}) {
					t.Errorf("第一次实际看到 %v", fresh)
				}
				close(first)
				select {
				case <-finish:
				case <-ctx.Done():
					return
				}
				out = `{"join":false}`
			} else {
				if n != 2 || !reflect.DeepEqual(fresh, []string{"后来补的"}) || len(snapshot.All) != 3 {
					t.Errorf("重复或漏判 %v %+v", n, snapshot)
				}
				out = `{"join":true}`
			}
		case "gpt-6.1-terra":
			actions.Add(1)
			if !strings.Contains(request, "确认款式后再排版") || !strings.Contains(asJSON(req.Tools), "whiteboard") || strings.Contains(asJSON(req.Tools), "delegate_work") {
				t.Error("正式 HTTP 请求缺少白板或仍有旧工具")
			}
			if !strings.Contains(request, "后来补的") || !strings.Contains(request, "第一句") || len(req.Tools) == 0 {
				t.Error("正式请求没有读到完整现场和聊天工具")
			}
			out = `{"message":"我对后来那句有兴趣"}`
		default:
			t.Errorf("意外模型 %s", req.Model)
		}
		fmt.Fprintf(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":%q}]}],"usage":{"input_tokens":20,"output_tokens":8}}`, out)
	}))
	defer server.Close()
	cfg := testConfig()
	cfg.setModelEndpoint(server.URL)
	cfg.editScenes([]modelScene{sceneQuickDecision}, func(s *modelSettings) { s.Model = "gpt-6-luna" })
	e := NewEngine(s, &HTTPModel{Config: cfg, Store: s, Client: server.Client()}, cfg)
	// 测试服务器同时核对轻量和正式两种请求的真实编码。
	call := toolCall("recall", map[string]string{"id": "old"})
	history := []ChatMessage{
		{Role: "system", Content: "过期的行动要求"},
		{Role: "user", Content: organizedContextPrefix + `{"note":"同伴选好纸色后再继续"}`},
		{Role: "assistant", NativeSource: "previous", ToolCalls: []ToolCall{call}},
		{Role: "tool", ToolCallID: call.ID, Content: `{"result":"样纸已经送达"}`},
		{Role: "assistant", Content: `{"outcome":"只供运行记录"}`},
	}
	if _, err := s.db.Exec("INSERT INTO working_contexts(conversation_id,member_id,seen,messages) VALUES(?,?,0,?)", c.ID, m.ID, asJSON(history)); err != nil {
		t.Fatal(err)
	}
	seed := addWork(t, s, c, m, "research")
	boardCall(t, e, c, m, seed, map[string]any{"action": "create", "title": "排版", "content": "确认款式后再排版", "participating": true})
	for _, body := range []string{"第一句", "第二句"} {
		if err := e.Submit(userMessage(c, body)); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan error, 1)
	work := latestChatWork(t, s, c.ID)
	ok, err := s.Claim(work.ID)
	if !ok || err != nil {
		t.Fatal(err)
	}
	go func() { done <- e.process(ctx, work) }()
	select {
	case <-first:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := e.Submit(userMessage(c, "后来补的")); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := s.db.QueryRow("SELECT messages FROM working_contexts WHERE conversation_id=? AND member_id=?", c.ID, m.ID).Scan(&stored); err != nil || stored != asJSON(history) {
		t.Error("判断改写了成员的工作窗口", err)
	}
	close(finish)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// 新真人消息留下的持久通知随后执行，也不能对同一现场再判断一次。
	if err := e.process(ctx, latestChatWork(t, s, c.ID)); err != nil {
		t.Fatal(err)
	}
	if judges.Load() != 2 || actions.Load() != 1 {
		t.Fatal("判断或正式调用次数不符", judges.Load(), actions.Load())
	}
	var entries int
	if err := s.db.QueryRow(`SELECT entries FROM group_reply_state WHERE conversation_id=? AND member_id=?`, c.ID, m.ID).Scan(&entries); err != nil || entries != 1 {
		t.Fatal(entries, err)
	}
}

// 每条同伴消息在一次独立的持久唤醒中到达。每次替换引擎，确认队列清空和重启均不重置计数。
func TestGroupInterestQuota(t *testing.T) {
	s, c, m := fixture(t)
	cfg := testConfig()
	other, err := s.CreateConversation("另一个群", "group", []string{m.ID}, cfg.ExploreInterval)
	if err != nil {
		t.Fatal(err)
	}
	var judges, actions int
	model := groupTestModel(func(ctx context.Context, _ []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		if sceneFromContext(ctx) == sceneQuickDecision {
			judges++
			return jsonReply(map[string]bool{"join": true}), nil
		}
		actions++
		return jsonReply(Outcome{}), nil
	})
	// 自己的消息进入历史，也会有通知，但不会触发轻量判断。
	post := func(room Conversation, author string) {
		t.Helper()
		msg := userMessage(room, "群里的一句新话")
		msg.AuthorID = author
		err := s.Guard(room.ID, room.Revision, func(tx *sql.Tx) error { return insertMessage(tx, msg) })
		if err != nil {
			t.Fatal(err)
		}
		w := Work{ID: newID("work"), ConversationID: room.ID, Kind: "followup", SourceID: msg.ID}
		if err := s.Guard(room.ID, room.Revision, func(tx *sql.Tx) error { return insertWork(tx, w) }); err != nil {
			t.Fatal(err)
		}
		if err := NewEngine(s, model, cfg).process(t.Context(), w); err != nil {
			t.Fatal(err)
		}
	}
	post(c, m.ID)
	for range 11 {
		post(c, "another-member")
	}
	if judges != 10 || actions != 10 {
		t.Fatal("本人自触发、第十次被拦或第十一次仍调用", judges, actions)
	}
	post(other, "another-member")
	// 原群满额也能发布后台研究结果，且不消耗任何人的自动入队次数。
	e := NewEngine(s, groupTestModel(func(context.Context, []ChatMessage, []ToolDefinition, bool) (ChatMessage, error) {
		return jsonReply(Outcome{Message: "研究完成了"}), nil
	}), cfg)
	if err := e.process(t.Context(), addWork(t, s, c, m, "research")); err != nil {
		t.Fatal(err)
	}
	msgs, err := s.Messages(c.ID, 0, 1)
	if err != nil || len(msgs) != 1 || msgs[0].Body != "研究完成了" {
		t.Fatal(msgs, err)
	}
	reply := userMessage(c, "继续聊")
	reply.ReplyTo = msgs[0].ID
	if err := s.AddUserMessage(reply, time.Hour); err != nil {
		t.Fatal(err)
	}
	var here, there int
	for _, probe := range []struct {
		id string
		n  *int
	}{{c.ID, &here}, {other.ID, &there}} {
		if err := s.db.QueryRow(`SELECT entries FROM group_reply_state WHERE conversation_id=? AND member_id=?`, probe.id, m.ID).Scan(probe.n); err != nil {
			t.Fatal(err)
		}
	}
	if here != 0 || there != 1 {
		t.Fatal("引用只应清零当前群", here, there)
	}
	if err := NewEngine(s, model, cfg).process(t.Context(), latestChatWork(t, s, c.ID)); err != nil {
		t.Fatal(err)
	}
	if judges != 12 || actions != 12 {
		t.Fatal(judges, actions)
	}
}

// 正在判断时真人点名，本人立刻行动。故意让旧判断比正式回复还晚返回，不能再占一个位置。
func TestGroupMentionDuringInterest(t *testing.T) {
	s, c, m := fixture(t)
	cfg := testConfig()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	started, answered := make(chan struct{}), make(chan struct{})
	var judges, actions atomic.Int32
	e := NewEngine(s, groupTestModel(func(call context.Context, ms []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		if sceneFromContext(call) == sceneQuickDecision {
			if judges.Add(1) != 1 {
				return ChatMessage{}, fmt.Errorf("重复判断")
			}
			close(started)
			select {
			case <-answered:
			case <-ctx.Done():
				return ChatMessage{}, ctx.Err()
			}
			return jsonReply(map[string]bool{"join": true}), nil
		}
		if actions.Add(1) != 1 {
			return ChatMessage{}, fmt.Errorf("重复入队")
		}
		if !strings.Contains(asJSON(ms), "后来点名") {
			t.Error("点名没有进正式上下文")
		}
		close(answered)
		return jsonReply(Outcome{}), nil
	}), cfg)
	if err := e.Submit(userMessage(c, "正文提到"+m.Name)); err != nil {
		t.Fatal(err)
	}
	work := latestChatWork(t, s, c.ID)
	if _, err := s.Claim(work.ID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- e.process(ctx, work) }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := e.Submit(mentionedMessage(c, m, "后来点名")); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var entries int
	if err := s.db.QueryRow(`SELECT entries FROM group_reply_state WHERE conversation_id=? AND member_id=?`, c.ID, m.ID).Scan(&entries); err != nil || entries != 0 || actions.Load() != 1 || judges.Load() != 1 {
		t.Fatal("点名与旧判断重复", entries, actions.Load(), judges.Load(), err)
	}
}

// 模拟已扣次、尚未生成正式行动断点时重启。恢复已用满额度的位置不能被上限挡住，也不再扣次。
func TestGroupResumeAdmittedPosition(t *testing.T) {
	s, c, m := fixture(t)
	cfg := testConfig()
	cfg.GroupAutoReplyLimit = 1
	if err := s.AddUserMessage(userMessage(c, "想聊这句"), time.Hour); err != nil {
		t.Fatal(err)
	}
	w := latestChatWork(t, s, c.ID)
	msgs, err := s.Messages(c.ID, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.saveGroupDecision(t.Context(), c, m.ID, msgs[0].Seq, w.ID, 1); err != nil {
		t.Fatal(err)
	}
	actions := 0
	model := groupTestModel(func(ctx context.Context, _ []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		if sceneFromContext(ctx) == sceneQuickDecision {
			return ChatMessage{}, fmt.Errorf("重做入队判断")
		}
		actions++
		if actions == 1 {
			return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{toolCall("send_message", map[string]any{"messages": []string{"我想说第一句", "还有第二句"}})}}, nil
		}
		return jsonReply(Outcome{}), nil
	})
	for range 2 {
		if err := NewEngine(s, model, cfg).process(t.Context(), w); err != nil {
			t.Fatal(err)
		}
	}
	var entries int
	var queued string
	if err := s.db.QueryRow(`SELECT entries,queued_work FROM group_reply_state WHERE conversation_id=? AND member_id=?`, c.ID, m.ID).Scan(&entries, &queued); err != nil || entries != 1 || queued != "" || actions != 2 {
		t.Fatal(entries, queued, actions, err)
	}
}
