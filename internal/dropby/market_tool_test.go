package dropby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"drop_by/internal/dropby/tools/discovery"
	"drop_by/internal/dropby/tools/market"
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
	var calls atomic.Int32
	http.DefaultClient = &http.Client{Transport: directoryTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if strings.Contains(r.URL.String(), "private") {
			t.Error("向目录发送了本机检索词")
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
	if err != nil || !strings.Contains(got, `"id":"org/tools"`) || !strings.Contains(got, `"source":"github"`) {
		t.Fatal(got, err)
	}
	// 同一服务多个版本分别可见，均不能作为已接入工具的 ID。
	e.Tools.Config.Capabilities.Workspace.Enabled = true
	got, err = e.Tools.Execute(t.Context(), c, m, w, toolCall("search_capabilities", map[string]any{"online_only": true, "online": []map[string]string{{"source": "mcp", "query": "files"}}}))
	if err != nil || strings.Count(got, `"id":"org/files"`) != 2 || !strings.Contains(got, `"version":"1"`) || !strings.Contains(got, `"version":"2"`) || strings.Contains(got, "mcp:org/files") {
		t.Fatal(got, err)
	}
	c.ResearchPaused = true
	call.ID = newID("call")
	if _, err := e.Tools.perform(t.Context(), c, m, w, call); err == nil || calls.Load() != 4 {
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

// 用两个来源不同的结果数量复现挤掉下一目录的情况。结果按请求分组，
// 翻第二页只需要带上当前来源的偏移，不重新请求完整的第一组。
func TestMarketPagesIndependent(t *testing.T) {
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "chat")
	e := NewEngine(s, nil, testConfig())
	writeSkill(t, filepath.Join(s.skillsDir(), "local"), "---\nname: local\ndescription: 本机资料\n---\n")
	old := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = old })
	var skills, npm atomic.Int32
	http.DefaultClient = &http.Client{Transport: directoryTransport(func(r *http.Request) (*http.Response, error) {
		var response string
		if r.URL.Host == "skills.sh" {
			skills.Add(1)
			var entries []map[string]string
			for i := range 10 {
				entries = append(entries, map[string]string{"id": fmt.Sprintf("org/repo/pptx%d", i)})
			}
			response = asJSON(map[string]any{"skills": entries})
		} else {
			npm.Add(1)
			response = `{"total":2,"objects":[{"package":{"name":"report"}}],"unknown":"future-value"}`
			if r.URL.Query().Get("from") == "1" {
				response = `{"total":2,"objects":[{"package":{"name":"second"}}]}`
			}
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"X-Detail": {"upstream"}}, Body: io.NopCloser(strings.NewReader(response))}, nil
	})}
	args := map[string]any{"query": "本机", "kind": "skill", "semantic": false, "limit": 1, "online": []map[string]any{{"source": "skills.sh", "query": "pptx"}, {"source": "npm", "query": "slides", "limit": 1}}}
	raw, err := e.Tools.Execute(t.Context(), c, m, w, toolCall("search_capabilities", args))
	var r struct {
		ID     string `json:"tool_run_id"`
		Result struct {
			Items   []capabilityCard
			Sources []market.Result
		}
	}
	if err != nil || json.Unmarshal([]byte(raw), &r) != nil || len(r.Result.Items) != 1 || r.Result.Items[0].ID != "skill:local" || len(r.Result.Sources) != 2 {
		t.Fatal(raw, err)
	}
	pages := r.Result.Sources
	if len(pages[0].Items) != 10 || pages[0].Items[9].ID != "org/repo/pptx9" || len(pages[1].Items) != 1 || pages[1].Items[0].ID != "report" || !pages[1].HasMore || strings.Contains(raw, "future-value") || strings.Contains(raw, "upstream") {
		t.Fatal(raw)
	}
	saved, err := e.Tools.Execute(t.Context(), c, m, w, toolCall("read_tool_result", map[string]any{"id": r.ID, "length": 50000}))
	if err != nil || !strings.Contains(saved, "future-value") || !strings.Contains(saved, "upstream") {
		t.Fatal(saved, err)
	}
	raw, err = e.Tools.Execute(t.Context(), c, m, w, toolCall("search_capabilities", map[string]any{"online_only": true, "online": []map[string]any{{"source": "npm", "query": "slides", "limit": 1, "offset": pages[1].NextOffset}}}))
	if err != nil || !strings.Contains(raw, "second") || skills.Load() != 1 || npm.Load() != 2 {
		t.Fatal(raw, err, skills.Load(), npm.Load())
	}
}

// 慢源仍在等响应时，同一目录的另一条查询已发出。超时只影响该次查询，
// 本机候选及其余目录的结果按输入顺序交付。主动取消则终止整次搜索。
func TestOnlineSearchDeadlineAndCancel(t *testing.T) {
	s, c, m := fixture(t)
	cfg := testConfig()
	cfg.Capabilities.Market.Timeout = new(250 * time.Millisecond)
	e := NewEngine(s, nil, cfg)
	w := addWork(t, s, c, m, "chat")
	writeSkill(t, filepath.Join(s.skillsDir(), "slides"), "---\nname: slides\ndescription: 演示文稿\n---\n")
	old := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = old })
	slowStarted, fastStarted := make(chan struct{}), make(chan struct{})
	var overlap atomic.Bool
	http.DefaultClient = &http.Client{Transport: directoryTransport(func(r *http.Request) (*http.Response, error) {
		_, timed := r.Context().Deadline()
		if r.URL.Query().Has("timeout_seconds") {
			t.Error("本地超时传给了目录")
		}
		if r.URL.Query().Get("q") == "slow" {
			close(slowStarted)
			if !timed {
				return nil, errors.New("缺少超时")
			}
			select {
			case <-fastStarted:
				overlap.Store(true)
			case <-r.Context().Done():
			}
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		if timed {
			t.Error("显式 0 应跟随父请求")
		}
		<-slowStarted
		close(fastStarted)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"items":[{"full_name":"org/fast"}]}`))}, nil
	})}
	args := map[string]any{"kind": "skill", "query": "演示", "semantic": false, "online": []map[string]any{{"source": "github", "query": "slow"}, {"source": "github", "query": "fast", "timeout_seconds": 0}}}
	raw, err := e.Tools.Execute(context.Background(), c, m, w, toolCall("search_capabilities", args))
	var r struct {
		Result struct{ Sources []market.Result }
	}
	if err != nil || !overlap.Load() || json.Unmarshal([]byte(raw), &r) != nil || len(r.Result.Sources) != 2 || !strings.Contains(raw, "skill:slides") {
		t.Fatal(raw, err)
	}
	pages := r.Result.Sources
	if !strings.Contains(pages[0].Error, "deadline exceeded") || pages[1].Error != "" || len(pages[1].Items) != 1 || pages[1].Items[0].ID != "org/fast" {
		t.Fatal(raw)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var started, stopped atomic.Int32
	http.DefaultClient = &http.Client{Transport: directoryTransport(func(r *http.Request) (*http.Response, error) {
		if started.Add(1) == 2 {
			cancel()
		}
		<-r.Context().Done()
		stopped.Add(1)
		return nil, r.Context().Err()
	})}
	u := toolUse{ctx: ctx, box: e.Tools, member: m, room: c, work: w}
	if _, err := u.searchCapabilities(discovery.SearchArgs{OnlineOnly: true, Online: []market.Query{{Source: "github"}, {Source: "npm"}}}); !errors.Is(err, context.Canceled) || stopped.Load() != 2 {
		t.Fatal(err, stopped.Load())
	}
}

// 省略超时有默认值。读入配置后，单次查询可覆盖，不能修改后续查询的默认值。
func TestMarketTimeoutConfig(t *testing.T) {
	start := time.Now()
	ctx, cancel := (market.Config{}).WithTimeout(context.Background())
	defer cancel()
	if deadline, ok := ctx.Deadline(); !ok || deadline.Before(start.Add(10*time.Second)) || deadline.After(time.Now().Add(10*time.Second)) {
		t.Fatal(deadline)
	}
	cfg, err := decodeConfig(strings.NewReader("capabilities:\n  market:\n    timeout: 17s\n"), func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	old := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = old })
	for _, seconds := range []int{4, 17} {
		q := market.Query{Source: "npm", Query: "slides"}
		if seconds == 4 {
			q.Timeout = new(4)
		}
		start = time.Now()
		http.DefaultClient = &http.Client{Transport: directoryTransport(func(r *http.Request) (*http.Response, error) {
			deadline, ok := r.Context().Deadline()
			want := time.Duration(seconds) * time.Second
			if !ok || deadline.Before(start.Add(want)) || deadline.After(time.Now().Add(want)) {
				t.Error(deadline, seconds)
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"objects":[]}`))}, nil
		})}
		if _, err := cfg.Capabilities.Market.Search(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
}
