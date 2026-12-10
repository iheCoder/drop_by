package dropby

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestMemberUsesCurrentUserContextAcrossActions(t *testing.T) {
	s, room, actor := fixture(t)
	ctx := t.Context()
	// 这条最早的记录排在原来第一页之后，用来核对旧页变化后重新翻阅的结果。
	if _, err := s.AddUserUnderstanding(ctx, "外出会带备用电池", true); err != nil {
		t.Fatal(err)
	}
	old, err := s.AddUserUnderstanding(ctx, "这次正在排镜头剧本", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddUserUnderstanding(ctx, "喜欢收藏老相机", true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddUserUnderstanding(ctx, "只告诉个人中心的一句话", false); err != nil {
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
			return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{toolCall(readUserContextTool, map[string]any{"limit": 2})}}, nil
		case 2:
			if !strings.Contains(input, old.Body) || !strings.Contains(input, "喜欢收藏老相机") || !strings.Contains(input, `"has_more":true`) || !strings.Contains(input, `"next_offset":2`) || strings.Contains(input, "外出会带备用电池") {
				t.Fatal("主动选择后没有收到完整的当前理解")
			}
		case 3:
			if strings.Contains(input, old.Body) || strings.Contains(input, "改成录音剪辑") || !strings.Contains(input, "喜欢收藏老相机") || !strings.Contains(input, "已有变化") {
				t.Fatal("续接使用了旧判断，自动填入修订，或吞掉了未变条目")
			}
			if strings.Contains(input, `"next_offset"`) || strings.Contains(input, `"has_more"`) {
				t.Fatal("仍在用失效页的翻页位置", input)
			}
			return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{toolCall(readUserContextTool, map[string]any{})}}, nil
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
			if err := s.EditUserUnderstanding(ctx, old.ID, old.Revision, "改成录音剪辑", true); err != nil {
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
	if err := s.db.QueryRow(`SELECT count(*) FROM tool_runs WHERE name=? AND instr(result,?)>0 AND instr(result,'"next_offset":2')>0`, readUserContextTool, old.Body).Scan(&receipts); err != nil || receipts != 1 {
		t.Fatal("原始工具回执未保留", receipts, err)
	}
}

func TestMemberUserContextPageAndExpiry(t *testing.T) {
	s, room, actor := fixture(t)
	ctx := t.Context()
	for _, body := range []string{"近况甲", "近况乙"} {
		if _, err := s.AddUserUnderstanding(ctx, body, true); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-time.Hour).Format(time.RFC3339)
	if _, err := s.AddUserUnderstanding(ctx, "活动期间在外地", true, UserUnderstandingTiming{TimeScope: "活动期间", ValidUntil: past}); err != nil {
		t.Fatal(err)
	}
	e := NewEngine(s, nil, testConfig())
	w := addWork(t, s, room, actor, "chat")
	read := func(args map[string]any) userContextPage {
		raw, err := e.Tools.Execute(ctx, room, actor, w, toolCall(readUserContextTool, args))
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Result userContextPage `json:"result"`
		}
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatal(err)
		}
		return out.Result
	}
	first := read(map[string]any{"query": "近况", "limit": 1})
	next := read(map[string]any{"query": "近况", "offset": first.NextOffset, "limit": 1})
	if len(first.Understandings) != 1 || !first.HasMore || len(next.Understandings) != 1 || next.HasMore || first.Understandings[0].ID == next.Understandings[0].ID {
		t.Fatal(first, next)
	}
	if got := read(map[string]any{"query": "外地"}); len(got.Understandings) != 0 {
		t.Fatal("已经结束的地点进入了当前近况")
	}
	if got := read(map[string]any{"query": "外地", "include_history": true}); len(got.Understandings) != 1 || !got.Understandings[0].Historical {
		t.Fatal("主动查看历史缺少时间状态", got)
	}
}

func TestIncomingUserMentionCanPromptOnlyItsVisibleTopic(t *testing.T) {
	s, first, actor := fixture(t)
	source := memoryStoreMessage(t, s, first, "钟楼修复小组周六要校音，先听铜片。", now())
	memoryStoreApply(t, s, source, UserMemoryChange{Action: "upsert", Kind: "stated", Body: source.Body, SourceIDs: []string{source.ID}, Cues: []string{"钟楼修复小组"}})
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
	// 有来由可查的线索，同群新成员只看到新话，两人都不自动收到旧做法。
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
		if seen != (person.ID == actor.ID) {
			t.Fatalf("成员 %s 收到线索=%t", person.Name, seen)
		}
	}
	for _, body := range []string{"今天晚上吃什么？", ""} {
		m := userMessage(room, body)
		input := map[string]any{}
		if err := s.cueUserContext(t.Context(), actor.ID, []Message{m}, []string{m.ID}, "", input); err != nil || len(input) != 0 {
			t.Fatal("无关消息触发了旧理解", input, err)
		}
	}
	if mentionsUserCue("the party", "art") || !mentionsUserCue("聊art。", "art") {
		t.Fatal("外文专名的词界识别有误")
	}
}
