package dropby

import (
	"context"
	"strings"
	"testing"
	"time"
)

// 使用测试控制的计时信号。从正常 Submit 到真实参与记录，检查模型实际收到的现场。
func TestGroupStartReadsAtDeadlineOrMention(t *testing.T) {
	for _, name := range []string{"initial_mention", "plain_name_then_deadline", "later_mention"} {
		t.Run(name, func(t *testing.T) {
			s, room, member := fixture(t)
			cfg := testConfig()
			cfg.GroupReplyDelay = groupReplyDelay{Min: time.Second, Max: 10 * time.Second}
			inputs := make(chan string, 4)
			e := NewEngine(s, modelFunc(func(ctx context.Context, messages []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
				inputs <- asJSON(messages)
				return jsonReply(Outcome{}), nil
			}), cfg)
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			timers := make(chan time.Duration, 4)
			deadline := make(chan time.Time)
			e.groupStartAfter = func(d time.Duration) <-chan time.Time { timers <- d; return deadline }
			msg := userMessage(room, member.Name+"，来聊聊")
			if name == "initial_mention" {
				msg.Mentions = []string{member.ID}
			}
			if err := e.Submit(msg); err != nil {
				t.Fatal(err)
			}
			w := latestChatWork(t, s, room.ID)
			if ok, err := s.Claim(w.ID); err != nil || !ok {
				t.Fatal("领取聊天", err)
			}
			done := make(chan error, 1)
			go func() { done <- e.process(ctx, w) }()
			if name != "initial_mention" {
				select {
				case d := <-timers:
					if d < time.Second || d > 10*time.Second {
						t.Fatal(d)
					}
				case <-inputs:
					t.Fatal("仅在正文叫名字就提前读取了现场")
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				more := userMessage(room, "这是等待期间追加的条件")
				if name == "later_mention" {
					more.Mentions = []string{member.ID}
				}
				if err := e.Submit(more); err != nil {
					t.Fatal(err)
				}
				if name == "plain_name_then_deadline" {
					close(deadline)
				}
			}
			select {
			case body := <-inputs:
				if !strings.Contains(body, msg.ID) || (name != "initial_mention" && !strings.Contains(body, "这是等待期间追加的条件")) {
					t.Fatal("模型未读取起步时的最新现场")
				}
			case <-ctx.Done():
				t.Fatal("成员未按时开始", ctx.Err())
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if len(inputs) != 0 || len(timers) != 0 {
				t.Fatalf("额外调用 %d，额外延时 %d", len(inputs), len(timers))
			}
		})
	}
}

func TestMentionOnlyExpeditesNamedGroupMember(t *testing.T) {
	// 第一位先发言，另外两位各有自己的起步信号。等候者到点才能读到先发出的消息。
	s, room, people := groupWithMembers(t, 3)
	cfg := testConfig()
	cfg.GroupReplyDelay = groupReplyDelay{Max: time.Second}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	type input struct{ member, body string }
	calls := make(chan input, 8)
	e := NewEngine(s, modelFunc(func(ctx context.Context, ms []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		who := ctx.Value(usageCallKey{}).(usageCall).member
		calls <- input{who, asJSON(ms)}
		if who == people[0].ID {
			return jsonReply(Outcome{Message: "我先看到了另一个细节"}), nil
		}
		return jsonReply(Outcome{}), nil
	}), cfg)
	timers := make(chan chan time.Time, 4)
	e.groupStartAfter = func(time.Duration) <-chan time.Time { tick := make(chan time.Time); timers <- tick; return tick }
	msg := userMessage(room, "聊一聊")
	msg.Mentions = []string{people[0].ID}
	if err := e.Submit(msg); err != nil {
		t.Fatal(err)
	}
	w := latestChatWork(t, s, room.ID)
	done := make(chan error, 1)
	events, unsubscribe := e.Hub.Subscribe()
	defer unsubscribe()
	go func() { done <- e.process(ctx, w) }()
	select {
	case first := <-calls:
		if first.member != people[0].ID {
			t.Fatal("未点名成员抢先开始")
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	for !testMemberSpoke(s, room.ID, people[0].ID) {
		select {
		case <-events:
		case <-ctx.Done():
			t.Fatal("被点名者未独立发布")
		}
	}
	for range 2 {
		select {
		case tick := <-timers:
			close(tick)
		case <-ctx.Done():
			t.Fatal("没有独立起步时间")
		}
		select {
		case next := <-calls:
			if next.member == people[0].ID || !strings.Contains(next.body, "我先看到了另一个细节") {
				t.Fatal("没有在到点后读到同伴消息")
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	records, err := s.Participations(room.ID)
	if err != nil || len(records) != 3 || len(calls) != 0 {
		t.Fatalf("参与机会重复：%+v, %v", records, err)
	}
}
