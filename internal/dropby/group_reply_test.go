package dropby

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"drop_by/internal/dropby/tools/chat"
)

// 从正常群聊入口驱动三人。A 的失败只影响本人；B 真正发出的消息必须进入 C 的第一次请求。
func TestGroupReplyPredecessor(t *testing.T) {
	for _, mode := range []string{"quiet", "error", "timeout", "published", "send_failed", "parallel_middle", "parallel_all", "initial_mention", "later_mention"} {
		t.Run(mode, func(t *testing.T) {
			s, c, _ := groupWithMembers(t, 3)
			a, b, last := c.MemberIDs[0], c.MemberIDs[1], c.MemberIDs[2]
			if mode == "initial_mention" {
				a, b = b, a
			}
			cfg := testConfig()
			cfg.GroupReplyWaitPercent = 80
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			type request struct{ id, body string }
			calls := make(chan request, 3)
			gate := make(chan struct{})
			var seen sync.Map
			var laterSent bool // A 的模型调用在自己的行动内串行。
			if mode == "send_failed" {
				// 第二个气泡写入失败。第一个也应回滚，等待者应在 A 继续行动时就能开始。
				_, err := s.db.Exec(`CREATE TRIGGER fail_second BEFORE INSERT ON messages WHEN NEW.body='模拟第二条写入失败'
					BEGIN SELECT RAISE(ABORT,'发送中断'); END`)
				if err != nil {
					t.Fatal(err)
				}
			}
			e := NewEngine(s, groupTestModel(func(callCtx context.Context, ms []ChatMessage, defs []ToolDefinition, _ bool) (ChatMessage, error) {
				id := callCtx.Value(usageCallKey{}).(usageCall).member
				if sceneFromContext(callCtx) == sceneQuickDecision {
					// 可控的异步判断：B 在 A 已入队后返回，C 在 B 已入队后返回。
					// 即使它们属于不同批次，原先的相邻等待用例也必须成立。
					prior := ""
					if id == b {
						prior = a
					}
					if id == last {
						prior = b
					}
					for prior != "" {
						var admitted bool
						if err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM group_reply_state WHERE conversation_id=? AND member_id=? AND judged_seq>0)`, c.ID, prior).Scan(&admitted); err != nil {
							return ChatMessage{}, err
						}
						if admitted {
							break
						}
						select {
						case <-callCtx.Done():
							return ChatMessage{}, callCtx.Err()
						case <-time.After(time.Millisecond):
						}
					}
					return jsonReply(map[string]bool{"join": true}), nil
				}
				if _, loaded := seen.LoadOrStore(id, true); loaded {
					// A 已经发言，但本次工具往返还没有结束。
					if id == a && (mode == "published" || mode == "send_failed") {
						select {
						case <-gate:
							if mode == "published" && !laterSent {
								laterSent = true
								return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{toolCall("send_message", map[string]any{"messages": []string{"A后来的补充"}})}}, nil
							}
						case <-ctx.Done():
							return ChatMessage{}, ctx.Err()
						}
					}
					return jsonReply(Outcome{}), nil
				}
				if !strings.Contains(ms[0].Content, chat.Guidance) || !strings.Contains(ms[0].Content, "用你平时说话的口气聊天。") {
					t.Error("群聊首次请求缺少说明")
				}
				calls <- request{id, asJSON(ms)}
				if id == a {
					if mode == "published" {
						return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{toolCall("send_message", map[string]any{"messages": []string{"A的观察", "A接着说的细节"}})}}, nil
					}
					if mode == "send_failed" {
						return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{toolCall("send_message", map[string]any{"messages": []string{"未提交的观察", "模拟第二条写入失败"}})}}, nil
					}
					select {
					case <-gate:
					case <-ctx.Done():
						return ChatMessage{}, ctx.Err()
					}
					switch mode {
					case "error":
						return ChatMessage{}, errors.New("模拟成员失败")
					case "timeout":
						return ChatMessage{}, context.DeadlineExceeded
					}
				}
				if id == b {
					return jsonReply(Outcome{Message: "B补充的细节"}), nil
				}
				return jsonReply(Outcome{}), nil
			}), cfg)
			e.shuffleGroup = func(int, func(int, int)) {}
			draws := 0
			e.drawGroupWait = func(int) int {
				draws++
				if mode == "parallel_all" || (mode == "parallel_middle" && draws == 1) {
					return 80
				}
				return 79
			}
			msg := userMessage(c, "聊聊这个细节")
			if mode == "initial_mention" {
				msg.Mentions = []string{a}
			}
			if err := e.Submit(msg); err != nil {
				t.Fatal(err)
			}
			w := latestChatWork(t, s, c.ID)
			if ok, err := s.Claim(w.ID); err != nil || !ok {
				t.Fatal("领取工作", err)
			}
			done := make(chan error, 1)
			go func() { done <- e.process(ctx, w) }()
			next := func() request {
				t.Helper()
				select {
				case r := <-calls:
					return r
				case <-ctx.Done():
					t.Fatal("后续成员未开始", ctx.Err())
					return request{}
				}
			}
			first := next()
			if mode != "parallel_middle" && mode != "parallel_all" && first.id != a {
				t.Fatal("首位错误", first.id)
			}
			if mode == "later_mention" {
				more := userMessage(c, "等待时新增的条件")
				more.Mentions = []string{b}
				if err := e.Submit(more); err != nil {
					t.Fatal(err)
				}
			}
			switch mode {
			case "quiet", "timeout", "error", "initial_mention":
				close(gate)
			}
			requests := map[string]string{first.id: first.body}
			for range 2 {
				r := next()
				requests[r.id] = r.body
			}
			if mode != "parallel_all" && !strings.Contains(requests[last], "B补充的细节") {
				t.Fatal("C 的实际输入缺少 B 的消息")
			}
			if mode == "published" {
				first, second := strings.Index(requests[b], "A的观察"), strings.Index(requests[b], "A接着说的细节")
				if first < 0 || second <= first {
					t.Fatal("B 的首次请求没有按发送顺序读到 A 的完整一批")
				}
			}
			if mode == "send_failed" && strings.Contains(requests[b], "未提交的观察") {
				t.Fatal("B 读到了发送失败的消息")
			}
			if mode == "later_mention" && !strings.Contains(requests[b], "等待时新增的条件") {
				t.Fatal("没有读取新的点名")
			}
			switch mode {
			case "parallel_middle", "parallel_all", "later_mention", "published", "send_failed":
				close(gate)
			}
			err := <-done
			if mode == "published" {
				msgs, readErr := s.Messages(c.ID, 0, -1)
				if readErr != nil || len(msgs) == 0 || msgs[len(msgs)-1].Body != "A后来的补充" {
					t.Fatal("后续补充没有按原行动发出", msgs, readErr)
				}
			}
			if mode != "error" && mode != "timeout" && err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestGroupToolScope(t *testing.T) {
	s, c, m := fixture(t)
	e := NewEngine(s, nil, testConfig())
	for _, room := range []string{"group", "direct", "personal"} {
		for _, kind := range []string{"chat", "followup", "research", "revisit", "share", "explore"} {
			c.Kind = room
			defs := e.Tools.Definitions(m, c, Work{Kind: kind})
			want := room == "group" && (kind == "chat" || kind == "followup")
			if strings.Contains(asJSON(defs), chat.Guidance) || strings.Contains(actionSystem(c, Work{Kind: kind}, m, "").Content, chat.Guidance) != want {
				t.Fatalf("工具场景 %s/%s", room, kind)
			}
		}
	}
}

// 与默认愿意接话的行动测试桩不同，这个模拟器向用例交付每一次轻量和正式请求。
type groupTestModel modelFunc

func (f groupTestModel) Complete(ctx context.Context, ms []ChatMessage, defs []ToolDefinition, json bool) (ChatMessage, error) {
	return f(ctx, ms, defs, json)
}

// 在群聊发起私聊应复用同一会话和发送回执，不向群里发消息或提前释放轮次。
func TestPrivateTargetFromGroup(t *testing.T) {
	s, c, m := fixture(t)
	e := NewEngine(s, nil, testConfig())
	w := addWork(t, s, c, m, "chat")
	call := toolCall("send_message", map[string]any{"target": "private", "messages": []string{"第一条", "第二条"}, "notify": true})
	if chat.ReleasesTurn("send_message", call.Function.Arguments, c.ID) || chat.ReleasesTurn("send_message", `{"reaction":{"message_id":"anchor","emoji":"👍","present":true}}`, c.ID) {
		t.Fatal("跨会话或表情提前释放轮次")
	}
	for range 2 {
		out, err := e.Tools.Execute(t.Context(), c, m, w, call)
		if err != nil || !strings.Contains(out, "succeeded") {
			t.Fatal(out, err)
		}
	}
	direct, err := s.CreateConversation(m.Name, "direct", []string{m.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Messages(direct.ID, 0, -1)
	if err != nil || len(got) != 2 || got[1].Body != "第二条" || !got[0].Notify {
		t.Fatal(got, err)
	}
	if group, err := s.Messages(c.ID, 0, -1); err != nil || len(group) != 0 {
		t.Fatal(group, err)
	}
	// 原来的发起私聊只投递，不像向其他群发言那样额外建立回访。
	var pending int
	if err := s.db.QueryRow("SELECT count(*) FROM work WHERE conversation_id=? AND kind='followup'", direct.ID).Scan(&pending); err != nil || pending != 0 {
		t.Fatal("私聊意外新增回访", pending, err)
	}
	if _, err := s.db.Exec("UPDATE conversations SET discussion_paused=1 WHERE id=?", direct.ID); err != nil {
		t.Fatal(err)
	}
	call.ID = "another"
	out, err := e.Tools.Execute(t.Context(), c, m, w, call)
	if err != nil || !strings.Contains(out, "暂停") {
		t.Fatal(out, err)
	}
}
