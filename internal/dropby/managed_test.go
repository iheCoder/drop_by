package dropby

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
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

// 只在显式联网验收时从 npm 安装官方文件服务，在新任务中复用安装并读取该任务的文件。
func TestLiveNativeMCP(t *testing.T) {
	if os.Getenv("DROPBY_TEST_NATIVE_NPM") == "" {
		t.Skip("需要 macOS 和 npm")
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
	raw := exec("install_mcp", map[string]any{"name": "files", "setup": "npm install -g --no-audit --no-fund @modelcontextprotocol/server-filesystem", "command": "mcp-server-filesystem", "args": []string{"."}, "origin": "@modelcontextprotocol/server-filesystem"})
	spec, err := s.managed(t.Context(), "mcp", "files")
	if err != nil {
		t.Fatal(err)
	}

	t.Log("文件服务注册的工具数", len(spec.Tools))
	if !strings.Contains(raw, "list_directory") {
		t.Fatal(raw)
	}
	w = addWork(t, s, c, m, "research")
	u := toolUse{box: e.Tools, work: w, member: m}
	paths, err := u.workspacePaths()
	if err != nil {
		t.Fatal(err)
	}
	exec("run_command", map[string]string{"command": "touch installed-test.txt"})
	raw = exec("call_mcp_tool", map[string]any{"id": "mcp:files:list_directory", "arguments": map[string]string{"path": paths.Work}})
	if !strings.Contains(raw, "installed-test.txt") {
		t.Fatal(raw)
	}
	t.Log(raw)
}

// 沙盒内自建一个 stdio 服务，不依赖网络或 Node。安装、启动与业务请求
// 均使用真实工具路径，重建引擎后验证 argv、env 和工作文件。
func TestManagedLocalMCP(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("需要 macOS")
	}
	s, c, m := fixture(t)
	cfg := testConfig()
	cfg.Capabilities.Workspace.Enabled = true
	e := NewEngine(s, nil, cfg)
	w := addWork(t, s, c, m, "chat")
	run := func(name string, args any) string {
		t.Helper()
		raw, err := e.Tools.Execute(t.Context(), c, m, w, toolCall(name, args))
		if err != nil || !strings.Contains(raw, `"status":"succeeded"`) {
			t.Fatal(err, raw)
		}
		return raw
	}
	const setup = `set -e
mkdir bin
cat > bin/show-file <<'END'
#!/usr/bin/python3
import sys, json, os
assert sys.argv[1:]==["two words","--exact"]
assert os.environ["SERVICE_LABEL"]=="文件"
for line in sys.stdin:
    msg=json.loads(line)
    method=msg['method']
    if method=='server/discover':
        result={'resultType':'complete','supportedVersions':['2026-07-28'],'capabilities':{'tools':{}}}
    elif method=='tools/list':
        result={'tools':[{'name':'read','inputSchema':{'type':'object'}}]}
    elif method=='tools/call':
        result={'content':[{'type':'text','text':open(msg['params']['arguments']['path']).read()}]}
    else:
        continue
    print(json.dumps({'jsonrpc':'2.0','id':msg['id'],'result':result}),flush=True)
END
chmod +x bin/show-file`
	run("install_mcp", map[string]any{"name": "local", "setup": setup, "command": "show-file", "args": []string{"two words", "--exact"}, "env": map[string]string{"SERVICE_LABEL": "文件"}})
	spec, err := s.managed(t.Context(), "mcp", "local")
	if err != nil || filepath.Dir(spec.Directory) != "mcp" {
		t.Fatal(err, spec.Directory)
	}
	e = NewEngine(s, nil, cfg)
	w = addWork(t, s, c, m, "chat")
	run("run_command", map[string]string{"command": "echo receipt-42 > result"})
	got := run("call_mcp_tool", map[string]any{"id": "mcp:local:read", "arguments": map[string]string{"path": "result"}})
	if !strings.Contains(got, "receipt-42") {
		t.Fatal(got)
	}
}
