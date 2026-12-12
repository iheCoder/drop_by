package dropby

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type directoryTransport func(*http.Request) (*http.Response, error)

func (fn directoryTransport) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

// 指定目录的公开查询与本机的假想描述分离；一个目录故障不遮住另一个目录的技能。
func TestOnlineDiscovery(t *testing.T) {
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "research")
	e := NewEngine(s, nil, testConfig())
	old := http.DefaultClient
	defer func() { http.DefaultClient = old }()
	calls := 0
	http.DefaultClient = &http.Client{Transport: directoryTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if strings.Contains(r.URL.String(), "private") {
			t.Fatal("向目录发送了本机检索词")
		}
		data := `{"skills":[{"source":"org/test","skillId":"graphs","name":"graphs"}],"unknown":"tail-evidence"}`
		status := 200
		if r.URL.Host == "api.github.com" && r.URL.Query().Get("q") == "skill" {
			data = `{"items":[{"full_name":"org/tools","description":"example","name":"tools"}]}`
		} else if r.URL.Host == "registry.modelcontextprotocol.io" {
			data = `{"servers":[{"server":{"name":"org/files","version":"2"}},{"server":{"name":"org/files","version":"1"}}]}`
		} else if r.URL.Host != "skills.sh" {
			status = 503
			data = "offline"
		}
		return &http.Response{StatusCode: status, Status: http.StatusText(status), Body: io.NopCloser(strings.NewReader(data))}, nil
	})}
	call := toolCall("search_capabilities", map[string]any{"query": "private", "online_only": true, "semantic": false, "online": []map[string]string{{"source": "skills.sh", "query": "graphs"}, {"source": "github", "query": "diagrams"}}})
	raw, err := e.Tools.Execute(t.Context(), c, m, w, call)
	if err != nil || !strings.Contains(raw, "org/test/graphs") || !strings.Contains(raw, "github") || strings.Contains(raw, "tail-evidence") {
		t.Fatal(err, raw)
	}
	var receipt toolReceipt
	json.Unmarshal([]byte(raw), &receipt)
	var result string
	if err := s.db.QueryRow("SELECT result FROM tool_runs WHERE id=?", receipt.ID).Scan(&result); err != nil || !strings.Contains(result, "tail-evidence") || !strings.Contains(result, "offline") {
		t.Fatal(err, result)
	}
	// 一个代码仓库可包含多个技能，不能在 skill 筛选时丢掉所有仓库。
	got, err := e.Tools.Execute(t.Context(), c, m, w, toolCall("search_capabilities", map[string]any{"kind": "skill", "semantic": false, "online_only": true, "online": []map[string]string{{"source": "github", "query": "skill"}}}))
	if err != nil || !strings.Contains(got, "github:org/tools") || !strings.Contains(got, "SKILL.md") {
		t.Fatal(got, err)
	}
	// 同一服务多个版本分别可见，均不能作为已接入工具的 ID。
	e.Tools.Config.Capabilities.Workspace.Enabled = true
	got, err = e.Tools.Execute(t.Context(), c, m, w, toolCall("search_capabilities", map[string]any{"online_only": true, "online": []map[string]string{{"source": "mcp", "query": "files"}}}))
	if err != nil || !strings.Contains(got, "registry:org/files@1") || !strings.Contains(got, "registry:org/files@2") || strings.Contains(got, "mcp:org/files") || !strings.Contains(got, "install_mcp") {
		t.Fatal(got, err)
	}
	c.ResearchPaused = true
	call.ID = newID("call")
	if _, err := e.Tools.perform(t.Context(), c, m, w, call); err == nil || calls != 4 {
		t.Fatal("暂停后仍然联网")
	}
	r := httptest.NewRequest("GET", "http://localhost/api/market?source=skills.sh&query=graphs", nil)
	out := httptest.NewRecorder()
	NewHandler(e).ServeHTTP(out, r)
	if out.Code != 200 || !strings.Contains(out.Body.String(), "org/test/graphs") || strings.Contains(out.Body.String(), "tail-evidence") {
		t.Fatal(out.Body.String())
	}
}

func TestDirectoryDescription(t *testing.T) {
	// 结构化详情保留全文，搜索站的默认描述往往只有开头。
	body := `<meta name="description" content="预览…"><script type="application/ld+json">{"@type":"WebSite","description":"站点"}</script><script type="application/ld+json">{"@type":"SoftwareApplication","description":"预览和正文末尾"}</script>`
	if got := skillDescription(strings.NewReader(body)); got != "预览和正文末尾" {
		t.Fatal(got)
	}
	if got := skillDescription(strings.NewReader(`<meta content="A &amp; B" name="description"/>`)); got != "A & B" {
		t.Fatal(got)
	}
}
