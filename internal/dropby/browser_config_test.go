package dropby

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// 从配置读取开始验证。默认清单的旧成员和新建成员一致，手工精简过的工具列表保留。
func TestBrowserConfiguration(t *testing.T) {
	s, c, m := fixture(t)
	for _, enabled := range []bool{false, true} {
		cfg, err := decodeConfig(strings.NewReader(fmt.Sprintf(`browser:
  enabled: %v
  profile: Profile 2
  token_file: local-pairing
  worker: custom/main.mjs
  shutdown_grace: 7s
  event_capacity: 8192
models: {}`, enabled)), func(string) string { return "" })
		if err != nil {
			t.Fatal(err)
		}
		e := NewEngine(s, nil, cfg)
		if (e.Tools.sessions != nil) != enabled {
			t.Fatal("配置与执行器不一致")
		}
		if enabled && (cfg.Browser.Endpoint != "extension://chrome/Profile 2" || cfg.Browser.TokenFile != "local-pairing" || cfg.Browser.Worker != "custom/main.mjs" || cfg.Browser.ShutdownGrace != 7*time.Second || cfg.Browser.EventCapacity != 8192) {
			t.Fatal("浏览器参数未传递")
		}
		for _, tc := range []struct {
			tools            []string
			paused, expected bool
		}{
			{m.Tools, false, enabled}, {defaultMemberTools(), false, enabled}, {[]string{"search"}, false, false}, {[]string{"browser"}, false, enabled}, {m.Tools, true, false},
		} {
			member := m
			member.Tools = tc.tools
			c.ResearchPaused = tc.paused
			var found int
			for _, def := range e.Tools.Definitions(member, c, Work{Kind: "chat"}) {
				if def.Function.Name == "browser" {
					found++
					if def.Discovery == nil || def.Discovery.Name != "local_browser" {
						t.Fatal("未按需发现")
					}
				}
			}
			actual := e.memberIdentity(member, c)["tools"].([]string)
			if found > 1 || (found == 1) != tc.expected || slices.Contains(actual, "browser") != tc.expected {
				t.Fatal(tc, found, actual)
			}
		}
		if enabled {
			if e.Tools.sessions.Worker(m.ID) != nil {
				t.Error("仅列工具就启动了浏览器")
			}
		}
		after, err := s.Member(m.ID)
		if err != nil || !slices.Equal(m.Tools, after.Tools) || after.Profile != m.Profile {
			t.Fatal("改变了成员资料", err)
		}
	}
}

// 服务启动、用户发言、后台调度、工具发现、真实网页、行动回执和进程回收。
// 测试模型只发出一个打开网页的意图，页面证据必须经完整的正式路径交还给它。
func TestBrowserEngineLifecycle(t *testing.T) {
	cfg, site := browserHost(t)
	s, _, m := fixture(t)
	c, err := s.CreateConversation("浏览接入", "direct", []string{m.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	config := testConfig()
	config.Browser = cfg
	config.Models.Scenes = map[modelScene]modelSettings{sceneChat: config.Models.Scenes[sceneChat]}
	received := make(chan string, 1)
	model := modelFunc(func(ctx context.Context, msgs []ChatMessage, defs []ToolDefinition, _ bool) (ChatMessage, error) {
		last := msgs[len(msgs)-1]
		if last.Role == "tool" {
			select {
			case received <- last.Content:
			default:
			}
			return jsonReply(map[string]string{"outcome": "完成"}), nil
		}
		for _, def := range defs {
			if def.Function.Name == "browser" && def.Discovery != nil {
				return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{toolCall("browser", map[string]string{"action": "goto", "url": site.URL})}}, nil
			}
		}
		return ChatMessage{}, fmt.Errorf("未发现浏览器工具")
	})
	e := NewEngine(s, model, config)
	if err = e.Submit(userMessage(c, "用浏览器打开测试页")); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(t.Context(), 30*time.Second)
	done := make(chan struct{})
	go func() { e.Run(ctx); close(done) }()
	defer func() { stop(); <-done }()
	select {
	case got := <-received:
		if !strings.Contains(got, "已登录") || !strings.Contains(got, site.URL) {
			t.Fatal(got)
		}
	case <-ctx.Done():
		t.Fatal("没有收到已登录页面")
	}
	proc := e.Tools.sessions.Worker(m.ID)
	if proc == nil {
		t.Fatal("正式服务没有启动成员浏览器")
	}
	stop()
	<-done
	select {
	case <-proc.Done():
	default:
		t.Fatal("服务退出时 Worker 仍在执行")
	}
}
