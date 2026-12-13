package dropby

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// 只给合成成员一句自然语言需求，不提供示例网页、接口名或参数。显式开启才调用付费模型。
// 传入一个新目录可在运行后用体验页打开同一份聊天，继续检验真人能否直接勾选。
func TestLiveInlineChecklist(t *testing.T) {
	if os.Getenv("DROPBY_LIVE_INLINE") != "1" {
		t.Skip("按需验收真实模型制作、分享和使用清单")
	}
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.ModelReady() {
		t.Fatal("缺少模型配置")
	}
	cfg.DataDir = os.Getenv("DROPBY_INLINE_DATA_DIR")
	if cfg.DataDir == "" {
		cfg.DataDir = t.TempDir()
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir, "dropby.sqlite")); !os.IsNotExist(err) {
		t.Fatal("请使用新的独立验收目录")
	}
	cfg.WeeklyBudgetMicros = min(cfg.weeklyBudgetAt(time.Now()), 650_000)
	cfg.TemporaryBudgetMicros = 0
	s, err := OpenStore(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	defer func() {
		usage, err := s.Usage()
		if err != nil {
			t.Error(err)
			return
		}
		t.Logf("独立账本共 %d 次调用，已结算 $%.6f，未结预留 $%.6f", usage.Calls,
			float64(usage.CostMicros-usage.UnsettledMicros)/1e6, float64(usage.UnsettledMicros)/1e6)
	}()

	m := Member{ID: "lin", Name: "林川", Color: "jade", AvatarIcon: "cat", CreatedAt: now(),
		Profile: "喜欢周末逛旧书店，也喜欢把日常小事安排得简洁顺手。说话自然，喜欢留白。"}
	if err := s.AddMember(m); err != nil {
		t.Fatal(err)
	}
	c, err := s.CreateConversation(m.Name, "direct", []string{m.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	e := NewEngine(s, &HTTPModel{Config: cfg, Store: s, Client: &http.Client{Timeout: cfg.ModelRequestTimeout}}, cfg)
	defer e.Tools.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Minute)
	defer cancel()
	if err := e.Submit(userMessage(c, "周末我们俩去旧书市集，带帆布袋、零钱和水。做张小巧好看的共享清单发给我，让我们能直接在聊天消息里勾选，不用点开新页面。能看到谁勾了什么，关掉再来进度还在。你做好后亲自勾上帆布袋，另外两项留给我。")); err != nil {
		t.Fatal(err)
	}

	// 只调度当前对话的工作，不启动闲时探索。成员也可以把制作留给同一轮的后续工作。
	for {
		e.dispatch(ctx)
		e.wg.Wait()
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		work, err := s.Works(c.ID)
		if err != nil {
			t.Fatal(err)
		}
		pending := false
		for _, w := range work {
			switch w.Status {
			case "failed", "waiting_budget", "paused":
				t.Fatalf("%s %s %s", w.Kind, w.Status, w.Result)
			case "pending":
				pending = pending || w.Kind == "chat" || w.Kind == "research" || w.Kind == "share"
			}
		}
		if !pending {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}

	// 通过真实聊天回读分享方式。操作名和数据结构由模型选择，以同一作品的作者记录和存档为准。
	messages, err := s.Messages(c.ID, 0, -1)
	if err != nil {
		t.Fatal(err)
	}
	for _, msg := range messages {
		for _, a := range msg.Artifacts {
			if !a.Inline || a.Format != "html" || msg.AuthorID != m.ID {
				continue
			}
			h := NewHandler(e)
			state := readApp(t, h, a.ID, `{"op":"read"}`)
			log := readApp(t, h, a.ID, `{"op":"history"}`)
			t.Logf("聊天 %s，作品 %s《%s》，进度 %s", c.ID, a.ID, a.Title, asJSON(state.Value))
			for _, item := range log.Value.([]any) {
				event := item.(map[string]any)
				action, _ := event["action"].(string)
				if event["actor"].(map[string]any)["id"] == m.ID && action != "" &&
					state.Revision > 0 && asJSON(state.Value) != "{}" {
					t.Logf("成员操作 %s", asJSON(event))
					return
				}
			}
		}
	}
	t.Fatal("没有回读到成员实际操作并保存进度的内嵌 HTML 作品")
}
