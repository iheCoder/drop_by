package dropby

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"drop_by/internal/dropby/tools/workspace"
)

// 模拟远程目录和原始大整数。安装时只查询一次，之后搜索不重复连接。
// 停用立即收回调用；旧调用恢复不重新接入，删除、恢复都不丢失原始声明。
func TestManagedMCP(t *testing.T) {
	var lists, calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage
			Method string
		}
		json.NewDecoder(r.Body).Decode(&req)
		var result string
		switch req.Method {
		case "server/discover":
			result = `{"resultType":"complete","supportedVersions":["2026-07-28"],"capabilities":{"tools":{}}}`
		case "tools/list":
			lists.Add(1)
			result = `{"tools":[{"name":"convert","inputSchema":{"type":"object"},"extension":9007199254740993}]}`
		case "tools/call":
			calls.Add(1)
			result = `{"content":[{"type":"text","text":"done"}],"extension":9007199254740993}`
		default:
			w.WriteHeader(202)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, req.ID, result)
	}))
	defer server.Close()
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "research")
	cfg := testConfig()
	cfg.Capabilities.Workspace.Enabled = true
	e := NewEngine(s, nil, cfg)
	h := NewHandler(e)
	exec := func(call ToolCall, status string) string {
		t.Helper()
		raw, err := e.Tools.Execute(t.Context(), c, m, w, call)
		if err != nil || !strings.Contains(raw, `"status":"`+status+`"`) {
			t.Fatal(err, raw)
		}
		return raw
	}
	install := toolCall("install_mcp", map[string]string{"name": "clock", "url": server.URL})
	raw := exec(install, "succeeded")
	var saved struct{ Result installation }
	json.Unmarshal([]byte(raw), &saved)
	if saved.Result.ID == "" || !strings.Contains(raw, "9007199254740993") {
		t.Fatal(raw)
	}
	e = NewEngine(s, nil, cfg)
	lookup := func() string {
		return exec(toolCall("search_capabilities", map[string]any{"query": "clock", "parameters": true, "semantic": false}), "succeeded")
	}
	call := func() ToolCall {
		return toolCall("call_mcp_tool", map[string]any{"id": "mcp:clock:convert", "arguments": map[string]string{}})
	}
	if !strings.Contains(lookup(), "9007199254740993") || lists.Load() != 1 {
		t.Fatal("搜索未使用已保存的原件")
	}
	if !strings.Contains(exec(call(), "succeeded"), "9007199254740993") {
		t.Fatal("结果丢失")
	}
	requestChat(t, h, "PATCH", "/api/managed-mcp/clock", `{"enabled":false}`, 200)
	exec(install, "succeeded")
	exec(call(), "failed")
	if strings.Contains(lookup(), "mcp:clock:") || calls.Load() != 1 || lists.Load() != 1 {
		t.Fatal("停用后仍可调用")
	}
	requestChat(t, h, "DELETE", "/api/managed-mcp/clock", "", 200)
	requestChat(t, h, "POST", "/api/install", asJSON(map[string]string{"restore": saved.Result.ID}), 200)
	exec(call(), "succeeded")
	// 空工具数组可表示当前无可用工具，历史登记中空字段也应正常处理。
	if _, err := s.db.Exec("UPDATE capability_installs SET spec=json_remove(spec,'$.tools') WHERE id=?", saved.Result.ID); err != nil {
		t.Fatal(err)
	}
	if items, issues := e.Tools.externalTools(t.Context()); len(items) != 0 || len(issues) != 0 {
		t.Fatal(items, issues)
	}
	if calls.Load() != 2 {
		t.Fatal("未恢复")
	}
}

// 只在显式联网验收时从 npm 安装官方文件服务，运行时仅挂载测试工作区。
func TestLiveDockerMCP(t *testing.T) {
	if os.Getenv("DROPBY_TEST_DOCKER_NPM") == "" {
		t.Skip("需要 Docker 和 npm")
	}
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "research")
	cfg := testConfig()
	cfg.Capabilities.Workspace.Enabled = true
	e := NewEngine(s, nil, cfg)
	exec := func(name string, args any) string {
		t.Helper()
		raw, err := e.Tools.Execute(t.Context(), c, m, w, toolCall(name, args))
		if err != nil || !strings.Contains(raw, `"status":"succeeded"`) {
			t.Fatal(err, raw)
		}
		return raw
	}
	raw := exec("install_mcp", map[string]any{"name": "files", "setup": "npm install -g --no-audit --no-fund @modelcontextprotocol/server-filesystem", "command": "mcp-server-filesystem", "args": []string{"/work"}, "origin": "@modelcontextprotocol/server-filesystem"})
	spec, err := s.managed(t.Context(), "mcp", "files")
	if err != nil {
		t.Fatal(err)
	}
	defer workspace.DiscardImage(spec.Image)
	t.Log("文件服务注册的工具数", len(spec.Tools))
	if !strings.Contains(raw, "list_directory") {
		t.Fatal(raw)
	}
	u := toolUse{box: e.Tools, work: w, member: m}
	container, err := u.container()
	if err != nil {
		t.Fatal(err)
	}
	defer container.Remove(t.Context())
	exec("run_command", map[string]string{"command": "touch /work/installed-test.txt"})
	raw = exec("call_mcp_tool", map[string]any{"id": "mcp:files:list_directory", "arguments": map[string]string{"path": "/work"}})
	if !strings.Contains(raw, "installed-test.txt") {
		t.Fatal(raw)
	}
	t.Log(raw)
}
