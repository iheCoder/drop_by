package dropby

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

// 升级前成功的工具调用可以恢复原回执。新模型调用只提供统一的 recall 入口。
func TestUserContextLegacyReceiptSurvivesToolRemoval(t *testing.T) {
	s, room, member := fixture(t)
	w := addWork(t, s, room, member, "chat")
	box := NewEngine(s, nil, testConfig()).Tools
	if slices.ContainsFunc(box.Definitions(member, room, w), func(d ToolDefinition) bool { return d.Function.Name == readUserContextTool }) {
		t.Fatal("旧工具仍在成员可选工具里")
	}
	call := toolCall(readUserContextTool, map[string]any{"query": "相机"})
	if _, err := box.Execute(t.Context(), room, member, w, call); err == nil {
		t.Fatal("还能创建旧式读取")
	}
	id := "tool_" + sentMessageID(w, member, call)[4:]
	entry, err := s.AddUserUnderstanding(t.Context(), "收藏老相机", true)
	if err != nil {
		t.Fatal(err)
	}
	stored := ToolRun{ID: id, WorkID: w.ID, ConversationID: room.ID, MemberID: member.ID, Name: readUserContextTool,
		Arguments: []byte(call.Function.Arguments), Status: "succeeded", Result: asJSON(map[string]any{"understandings": []UserUnderstanding{entry}}), CreatedAt: now()}
	if err = s.RecordTool(stored); err != nil {
		t.Fatal(err)
	}
	raw, err := box.Execute(t.Context(), room, member, w, call)
	if err != nil || !strings.Contains(raw, entry.Body) || !strings.Contains(raw, id) {
		t.Fatal(raw, err)
	}
	messages := []ChatMessage{{Role: "assistant", ToolCalls: []ToolCall{call}}, {Role: "tool", ToolCallID: call.ID, Content: raw}}
	if err = s.ForgetUserUnderstanding(t.Context(), entry.ID, entry.Revision); err != nil {
		t.Fatal(err)
	}
	if err = s.refreshUserContextReadings(t.Context(), member.ID, messages); err != nil || strings.Contains(messages[1].Content, entry.Body) {
		t.Fatal("旧工具的回执未随遗忘撤出", err)
	}
}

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
