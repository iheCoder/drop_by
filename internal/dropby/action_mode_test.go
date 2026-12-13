package dropby

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestActionModeRoundTrip(t *testing.T) {
	// 用真实工具执行和存储，模拟成员切换后再查一次资料，随后在模型请求中断处恢复。
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "chat")
	cfg := testConfig()
	const prompt = "你现在处于深入研究模式。"
	cfg.Models.modes = map[modelScene]actionMode{sceneChat: {}, sceneResearch: {Prompt: prompt}, sceneQuickDecision: {}}
	interrupted := errors.New("模拟中断")
	step := 0
	model := groupTestModel(func(ctx context.Context, ms []ChatMessage, defs []ToolDefinition, _ bool) (ChatMessage, error) {
		step++
		want := map[int]modelScene{1: sceneChat, 2: sceneResearch, 3: sceneResearch, 4: sceneResearch, 5: sceneQuickDecision, 6: sceneChat, 7: sceneChat}[step]
		if sceneFromContext(ctx) != want || strings.Contains(ms[0].Content, prompt) != (want == sceneResearch) || !strings.Contains(ms[0].Content, m.Profile) {
			t.Fatalf("第 %d 次模型请求场景或身份错误，实际 %s", step, sceneFromContext(ctx))
		}
		found := false
		for _, d := range defs {
			if d.Function.Name == "switch_mode" {
				found = strings.Contains(d.Function.Description, "当前模式为 "+string(want)+"。")
			}
		}
		if !found {
			t.Fatalf("第 %d 次未正确声明当前模式", step)
		}
		call := func(name string, args any) (ChatMessage, error) {
			return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{toolCall(name, args)}}, nil
		}
		switch step {
		case 1:
			return call("switch_mode", modeSelection{sceneResearch})
		case 2:
			return call("read_conversation", map[string]any{})
		case 3, 7:
			return ChatMessage{}, interrupted
		case 4:
			return call("switch_mode", modeSelection{sceneQuickDecision})
		case 5:
			return call("switch_mode", modeSelection{sceneChat})
		case 6:
			return jsonReply(Outcome{}), nil
		}
		return ChatMessage{}, interrupted
	})
	act := func(work Work) error {
		_, err := NewEngine(s, model, cfg).actLocked(t.Context(), c, m, work, "继续")
		return err
	}
	if err := act(w); !errors.Is(err, interrupted) {
		t.Fatal(err)
	}
	cp, err := s.loadAction(w.ID, m.ID)
	if err != nil || cp.Mode != sceneResearch || !strings.Contains(asJSON(cp.Messages), "read_conversation") {
		t.Fatal("遗漏研究断点", cp.Mode, err)
	}
	if err := act(w); err != nil || step != 6 {
		t.Fatal("恢复后未完成切换", step, err)
	}
	// 上一场历史中有研究模式回执，新工作也必须从聊天开始。
	step = 6
	if err := act(addWork(t, s, c, m, "chat")); !errors.Is(err, interrupted) || step != 7 {
		t.Fatal(step, err)
	}
}
