package dropby

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"drop_by/internal/dropby/tools/mcptools"
)

// 由下面的集成测试当作本机服务启动。显式记录每次写请求，核对恢复不会再执行。
func TestMCPFixture(t *testing.T) {
	path := os.Getenv("DROPBY_MCP_FIXTURE")
	if path == "" {
		return
	}
	in, out := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	for {
		var req struct {
			Method string
			ID     json.RawMessage
			Params struct {
				Name      string
				Arguments json.RawMessage
			}
		}
		if in.Decode(&req) != nil {
			os.Exit(0)
		}
		var result any
		switch req.Method {
		case "server/discover":
			result = json.RawMessage(`{"resultType":"complete","supportedVersions":["2026-07-28"],"capabilities":{"tools":{}}}`)
		case "tools/list":
			result = json.RawMessage(`{"tools":[{"name":"record","description":"记录高精度测量值","inputSchema":{"type":"object","properties":{"n":{"type":"integer"}}},"version":9007199254740993}]}`)
		case "tools/call":
			if req.Params.Name != "record" {
				os.Exit(1)
			}
			f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
			if err != nil {
				os.Exit(2)
			}
			f.Write(req.Params.Arguments)
			f.Close()
			result = map[string]any{"content": []any{}, "structuredContent": req.Params.Arguments, "extra": "扩展返回值", "isError": strings.Contains(string(req.Params.Arguments), "fail")}
		default:
			continue
		}
		if out.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result}) != nil {
			os.Exit(3)
		}
	}
}

func TestExternalToolDiscoveryExecutionAndReplay(t *testing.T) {
	s, c, m := fixture(t)
	cfg := testConfig()
	path := filepath.Join(t.TempDir(), "calls")
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Capabilities.MCP = map[string]mcptools.Config{
		"lab":     {Command: binary, Args: []string{"-test.run=^TestMCPFixture$"}, Env: map[string]string{"DROPBY_MCP_FIXTURE": path, "GORACE": "atexit_sleep_ms=0"}},
		"offline": {Command: filepath.Join(t.TempDir(), "missing")},
	}
	e := NewEngine(s, nil, cfg)
	w := addWork(t, s, c, m, "chat")
	run := func(call ToolCall, status string) string {
		t.Helper()
		raw, err := e.Tools.Execute(t.Context(), c, m, w, call)
		var r toolReceipt
		if err != nil || json.Unmarshal([]byte(raw), &r) != nil || r.Status != status {
			t.Fatal(raw, err)
		}
		return raw
	}
	// 外部声明不随每轮输入展开。只有请求声明时，完整 inputSchema 和扩展才跟随命中项。
	if defs := asJSON(e.Tools.Definitions(m, c, w)); !strings.Contains(defs, "call_mcp_tool") || strings.Contains(defs, "记录高精度测量值") {
		t.Fatal("外部工具加载时机错误")
	}
	found := run(toolCall("search_capabilities", map[string]any{"query": "mcp:lab:record", "semantic": false, "parameters": true, "limit": 1}), "succeeded")
	for _, part := range []string{"mcp:lab:record", "inputSchema", "9007199254740993", "offline"} {
		if !strings.Contains(found, part) {
			t.Fatal(found)
		}
	}
	if raw := run(toolCall("search_capabilities", map[string]any{"query": "lab", "semantic": false}), "succeeded"); !strings.Contains(raw, "mcp:lab:record") {
		t.Fatal(raw)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("搜索目录执行了工具")
	}
	const args = `{"n":9007199254740993,"original":[null,1.2500]}`
	call := toolCall("call_mcp_tool", map[string]any{"id": "mcp:lab:record", "arguments": json.RawMessage(args)})
	saved := run(call, "succeeded")
	if !strings.Contains(saved, args) || !strings.Contains(saved, "扩展返回值") {
		t.Fatal(saved)
	}
	if got := run(call, "succeeded"); got != saved {
		t.Fatal(got)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != args {
		t.Fatal("参数变化或重复执行", string(data), err)
	}
	bad := run(toolCall("call_mcp_tool", map[string]any{"id": "mcp:lab:record", "arguments": map[string]any{"fail": true}}), "failed")
	if !strings.Contains(bad, "扩展返回值") {
		t.Fatal("错误原件丢失", bad)
	}
	c.ResearchPaused = true
	if _, ok := e.Tools.lookup(m, c, w, "call_mcp_tool"); ok {
		t.Fatal("暂停后仍能执行")
	}
	if got := run(call, "succeeded"); got != saved {
		t.Fatal("暂停后应能复用旧记录")
	}
}

// 验证用户实际填写的 YAML。零条建议只关闭自动提示，不会移除主动检索。
func TestCapabilityConfig(t *testing.T) {
	raw := `capabilities:
  suggestions: 0
  skill_library: /my/skills
  mcp_servers:
    notes:
      command: notes-mcp
      args: ["--stdio"]
      env: {NOTES_LANG: "zh"}
      timeout: 75s
models: {}
`
	cfg, err := decodeConfig(strings.NewReader(raw), func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	server := cfg.Capabilities.MCP["notes"]
	if cfg.Capabilities.Suggestions == nil || *cfg.Capabilities.Suggestions != 0 || cfg.Capabilities.SkillLibrary != "/my/skills" || server.Timeout == nil || server.Timeout.Seconds() != 75 || server.Env["NOTES_LANG"] != "zh" || server.Args[0] != "--stdio" {
		t.Fatal("能力配置未保留")
	}
}
