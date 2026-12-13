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
	"time"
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
	install := toolCall("install_capability", map[string]string{"kind": "mcp", "name": "clock", "url": server.URL})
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
	raw := exec("install_capability", map[string]any{"kind": "mcp", "name": "files", "setup": "npm install -g --no-audit --no-fund @modelcontextprotocol/server-filesystem", "command": "mcp-server-filesystem", "args": []string{"."}, "origin": "@modelcontextprotocol/server-filesystem"})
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
	exec("workspace", map[string]string{"command": "touch installed-test.txt"})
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
	// 安装者把能运行的服务放在当次工作里。真实的探测应在安装时就说明
	// 缺了哪个文件，成员可以修正后直接再装，不能留下假登记。
	run("workspace", map[string]string{"command": setup + "\nmv bin/show-file server.py"})
	bad := map[string]any{"kind": "mcp", "name": "local", "command": "python3", "args": []string{"server.py", "two words", "--exact"}, "env": map[string]string{"SERVICE_LABEL": "文件"}}
	failed, err := e.Tools.Execute(t.Context(), c, m, w, toolCall("install_capability", bad))
	if err != nil || !strings.Contains(failed, `"status":"failed"`) || !strings.Contains(failed, "server.py") || !strings.Contains(failed, "No such file or directory") {
		t.Fatal("误用安装者工作目录，或未交付启动错误", failed, err)
	}
	if entries, err := os.ReadDir(filepath.Join(filepath.Dir(s.path), "mcp")); err != nil || len(entries) != 0 {
		t.Fatal("探测失败仍遗留安装目录", entries, err)
	}

	run("install_capability", map[string]any{"kind": "mcp", "name": "local", "setup": setup, "command": "show-file", "args": []string{"two words", "--exact"}, "env": map[string]string{"SERVICE_LABEL": "文件"}})
	spec, err := s.managed(t.Context(), "mcp", "local")
	if err != nil || filepath.Dir(spec.Directory) != "mcp" {
		t.Fatal(err, spec.Directory)
	}
	// 错误更新保留原版本。清理安装者的工作后，换成员、换工作、重建引擎，
	// 服务程序来自安装包，而服务读取的相对文件仍来自调用者。
	bad["update"] = true
	if got, err := e.Tools.Execute(t.Context(), c, m, w, toolCall("install_capability", bad)); err != nil || !strings.Contains(got, `"status":"failed"`) {
		t.Fatal(got, err)
	}
	if _, err := s.db.Exec("UPDATE work SET status='done' WHERE id=?", w.ID); err != nil {
		t.Fatal(err)
	}
	e.Tools.finishWork(w.ID)
	if _, err := os.Stat(s.workRoot(w.ID)); !os.IsNotExist(err) {
		t.Fatal("安装者的工作未清理", err)
	}
	m = Member{ID: "reader", Name: "读者", CreatedAt: now()}
	if err := s.AddMember(m); err != nil {
		t.Fatal(err)
	}
	c, err = s.CreateConversation("另一项工作", "direct", []string{m.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	e = NewEngine(s, nil, cfg)
	w = addWork(t, s, c, m, "chat")
	run("workspace", map[string]string{"command": "touch server.py; echo receipt-42 > result"})
	got := run("call_mcp_tool", map[string]any{"id": "mcp:local:read", "arguments": map[string]string{"path": "result"}})
	if !strings.Contains(got, "receipt-42") {
		t.Fatal(got)
	}
}
