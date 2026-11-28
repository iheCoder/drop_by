package dropby

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// 从正常群聊入口驱动三人。A 的失败只影响本人；B 真正发出的消息必须进入 C 的第一次请求。
func TestGroupReplyPredecessor(t *testing.T) {
	for _, mode := range []string{"quiet", "error", "timeout", "published", "parallel_middle", "parallel_all", "initial_mention", "later_mention"} {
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
			e := NewEngine(s, modelFunc(func(callCtx context.Context, ms []ChatMessage, defs []ToolDefinition, _ bool) (ChatMessage, error) {
				id := callCtx.Value(usageCallKey{}).(usageCall).member
				if _, loaded := seen.LoadOrStore(id, true); loaded {
					// A 已经发言，但本次工具往返还没有结束。
					if id == a && mode == "published" {
						select {
						case <-gate:
						case <-ctx.Done():
							return ChatMessage{}, ctx.Err()
						}
					}
					return jsonReply(Outcome{}), nil
				}
				if !strings.Contains(asJSON(defs), groupChatGuidance) {
					t.Error("群聊首次请求缺少说明")
				}
				calls <- request{id, asJSON(ms)}
				if id == a {
					if mode == "published" {
						return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{toolCall("send_message", map[string]string{"message": "A的观察"})}}, nil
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
			if mode == "published" && !strings.Contains(requests[b], "A的观察") {
				t.Fatal("B 没读到 A 的发言")
			}
			if mode == "later_mention" && !strings.Contains(requests[b], "等待时新增的条件") {
				t.Fatal("没有读取新的点名")
			}
			switch mode {
			case "parallel_middle", "parallel_all", "later_mention", "published":
				close(gate)
			}
			err := <-done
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
			if strings.Contains(asJSON(defs), groupChatGuidance) != want {
				t.Fatalf("工具场景 %s/%s", room, kind)
			}
		}
	}
}
