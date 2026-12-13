package dropby

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"drop_by/internal/dropby/tools/mcptools"
)

func TestSkillDiscoveryOnWire(t *testing.T) {
	s, c, m := fixture(t)
	dir := filepath.Join(filepath.Dir(s.path), "skills", "story")
	content := "---\nname: story\ndescription: 小说续写\naliases: [再写一段]\ndependencies: [save_artifact, missing_dependency]\nmetadata: {version: '2026'}\n---\n" + strings.Repeat("细节", 9000) + "正文尽头"
	writeSkill(t, dir, content)
	// 原话有直接的词法命中，只有主动查询后才应出现候选，点名另有独立测试。
	message := userMessage(c, "关于小说续写，继续刚才的。")
	if err := s.Publish(message, c.Revision); err != nil {
		t.Fatal(err)
	}
	work := addWork(t, s, c, m, "chat")
	work.SourceID, work.Instruction = message.ID, message.Body

	// 一次搜索同时发现本机技能、工具和在线候选。另一个来源返回非 JSON
	// 错误页，成员应当先看到失败原因，需要时再用回执里的 ID 调出原件。
	old := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = old })
	http.DefaultClient = &http.Client{Transport: directoryTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "skills.sh" {
			data := `{"skills":[{"id":"org/online/writing"}],"extra":"extra-field"}`
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}, nil
		}
		return &http.Response{StatusCode: 503, Status: "503 Service Unavailable", Header: http.Header{"X-Trace": {"upstream-id"}}, Body: io.NopCloser(strings.NewReader("error-page"))}, nil
	})}
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/input_tokens") {
			fmt.Fprint(w, `{"input_tokens":26400}`)
			return
		}
		var req discoveryRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		input := asJSON(req.Input)
		call := func(name, args string) {
			fmt.Fprintf(w, `{"status":"completed","output":[{"type":"function_call","call_id":%q,"name":%q,"arguments":%q}],"usage":{"input_tokens":150,"output_tokens":20}}`, name, name, args)
		}
		switch requests.Add(1) {
		case 1:
			if !strings.Contains(asJSON(req.Tools), "search_capabilities") || !strings.Contains(input, message.Body) || strings.Contains(input, "suggested_skills") || strings.Contains(input, "正文尽头") {
				t.Error("未提供发现工具或过早加载")
			}
			call("search_capabilities", `{"query":"继续刚才的","hints":["再写一段","save_artifact"],"semantic":false,"limit":27,"online":[{"source":"skills.sh","query":"writing"},{"source":"github","query":"story"}]}`)
		case 2:
			for _, want := range []string{"skill:story", "tool:save_artifact", "dependencies", "missing_dependency", "org/online/writing", "github 查询失败", "503 Service Unavailable"} {
				if !strings.Contains(input, want) {
					t.Errorf("搜索回执缺少 %s", want)
				}
			}
			for _, unexpected := range []string{"正文尽头", dir, "unavailable_dependencies", "extra-field", "upstream-id", "error-page"} {
				if strings.Contains(input, unexpected) {
					t.Errorf("搜索回执意外附带 %s", unexpected)
				}
			}
			// 核对模型看到的记录号与数据库中的同一次搜索相符，再请求原件。
			runs, err := s.ToolRuns(c.ID, work.ID)
			if err != nil || len(runs) != 1 || !strings.Contains(input, runs[0].ID) {
				t.Error("没有可回读的搜索记录号", err)
				return
			}
			call("read_tool_result", asJSON(map[string]any{"id": runs[0].ID, "length": 50000}))
		case 3:
			for _, want := range []string{"extra-field", "upstream-id", "error-page"} {
				if !strings.Contains(input, want) {
					t.Errorf("搜索原件缺少 %s", want)
				}
			}
			call("load_skill", `{"name":"story"}`)
		case 4:
			if !strings.Contains(input, "正文尽头") || !strings.Contains(input, "2026") {
				t.Error("未交付完整原文")
			}
			fmt.Fprint(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"{\"outcome\":\"已阅读\"}"}]}],"usage":{"input_tokens":300,"output_tokens":10}}`)
		default:
			t.Error("多余请求")
		}
	}))
	defer server.Close()
	cfg := testConfig()
	cfg.setModelEndpoint(server.URL)
	e := NewEngine(s, &HTTPModel{Store: s, Config: cfg, Client: server.Client()}, cfg)
	if _, err := e.memberAction(t.Context(), c, m, work); err != nil {
		t.Fatal(err)
	}
	runs, err := s.ToolRuns(c.ID, work.ID)
	if err != nil || requests.Load() != 4 || len(runs) != 3 {
		t.Fatal(requests.Load(), len(runs), err)
	}
	for _, run := range runs {
		if run.Name == "load_skill" {
			var out struct{ Content string }
			if json.Unmarshal([]byte(run.Result), &out) != nil || out.Content != content {
				t.Fatal("完整原件未保存")
			}
		}
	}
}

func TestSearchAndReadSkillScope(t *testing.T) {
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "chat")
	box := NewEngine(s, nil, testConfig()).Tools
	defer box.Close()
	dir := filepath.Join(filepath.Dir(s.path), "skills", "maps")
	writeSkill(t, dir, "---\nname: maps\ndescription: 地图路线\n---\n参考 guide.txt")
	if err := os.WriteFile(filepath.Join(dir, "guide.txt"), []byte("地图🐋尾"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(s.path, filepath.Join(dir, "outside")); err != nil {
		t.Fatal(err)
	}
	run := func(call ToolCall, status string) string {
		t.Helper()
		raw, err := box.Execute(t.Context(), c, m, w, call)
		var receipt toolReceipt
		if err != nil || json.Unmarshal([]byte(raw), &receipt) != nil || receipt.Status != status {
			t.Fatal(raw, err)
		}
		return raw
	}
	t.Setenv("DROPBY_RECALL_PYTHON", filepath.Join(t.TempDir(), "missing"))
	got := run(toolCall("search_capabilities", map[string]any{"query": "路线"}), "succeeded")
	if !strings.Contains(got, "warning") || !strings.Contains(got, "skill:maps") {
		t.Fatal(got)
	}
	c.ResearchPaused = true
	got = run(toolCall("search_capabilities", map[string]any{"kind": "tool", "parameters": true, "limit": 200, "query": "search", "semantic": false}), "succeeded")
	if strings.Contains(got, `"id":"tool:search"`) || !strings.Contains(got, "parameters") {
		t.Fatal(got)
	}
	read := toolCall("load_skill", map[string]any{"name": "maps", "file": "guide.txt", "offset": 2, "limit": 1})
	raw := run(read, "succeeded")
	if !strings.Contains(raw, "🐋") || !strings.Contains(raw, `"next_offset":3`) {
		t.Fatal(raw)
	}
	for _, file := range []string{"outside", "../../dropby.sqlite"} {
		run(toolCall("load_skill", map[string]any{"name": "maps", "file": file}), "failed")
	}
	if err := s.changeSkill("maps", new(bool)); err != nil {
		t.Fatal(err)
	}
	// 停用立即影响新搜索和新读取。旧调用号仍准确返回当时的结果。
	if got := run(toolCall("search_capabilities", map[string]any{"kind": "skill"}), "succeeded"); strings.Contains(got, "maps") {
		t.Fatal(got)
	}
	run(toolCall("load_skill", map[string]any{"name": "maps"}), "failed")
	if again := run(read, "succeeded"); again != raw {
		t.Fatal(again)
	}
}

func TestLocalSkillEncoder(t *testing.T) {
	if os.Getenv("DROPBY_TEST_SKILL_ENCODER") == "" {
		t.Skip("需要本机 BGE-M3")
	}
	s, c, m := fixture(t)
	dir := filepath.Join(filepath.Dir(s.path), "skills")
	for name, desc := range map[string]string{"minutes": "Turn meeting audio into a transcript with speaker labels", "layout": "Create a slide deck", "itinerary": "Plan travel routes"} {
		writeSkill(t, filepath.Join(dir, name), fmt.Sprintf("---\nname: %s\ndescription: %s\n---\n", name, desc))
	}
	w := addWork(t, s, c, m, "chat")
	e := NewEngine(s, nil, testConfig())
	raw, err := e.Tools.Execute(t.Context(), c, m, w, toolCall("search_capabilities", map[string]any{"kind": "skill", "query": "帮我将录音转成文字", "limit": 1}))
	if err != nil || strings.Contains(raw, "warning") || !strings.Contains(raw, "skill:minutes") {
		t.Fatal(raw, err)
	}
	t.Log(raw)
}

// 查技能只读取包声明。无关技能提到的外部工具不应启动，
// 也不能把未登记在工具目录中的本机命令报告为缺失。
func TestSkillMetadataWithoutProbes(t *testing.T) {
	s, c, m := fixture(t)
	var requests atomic.Int32
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); w.WriteHeader(503) }))
	defer service.Close()
	cfg := testConfig()
	cfg.Capabilities.MCP = map[string]mcptools.Config{"lab": {RemoteURL: service.URL}}
	e := NewEngine(s, nil, cfg)
	w := addWork(t, s, c, m, "chat")
	writeSkill(t, filepath.Join(s.skillsDir(), "lab"), "---\nname: lab\ndescription: 测量\ndependencies: ['mcp:lab:measure']\n---\n")
	writeSkill(t, filepath.Join(s.skillsDir(), "slides"), "---\nname: slides\ndescription: 演示文稿\ndependencies: python3\n---\n")
	writeSkill(t, filepath.Join(s.skillsDir(), "notes"), "---\nname: notes\ndescription: 笔记\ndependencies: {node: '>=20'}\naliases: {zh: 便笺}\n---\n正文")
	raw, err := e.Tools.Execute(t.Context(), c, m, w, toolCall("search_capabilities", map[string]any{"kind": "skill", "query": "python3", "semantic": false}))
	if err != nil || !strings.Contains(raw, "skill:slides") || strings.Contains(raw, "unavailable_dependencies") || strings.Contains(raw, "issues") || requests.Load() != 0 {
		t.Fatal(raw, err, requests.Load())
	}
	// 第三方扩展格式仍能在完整原文中找回。
	raw, err = e.Tools.Execute(t.Context(), c, m, w, toolCall("load_skill", map[string]string{"name": "notes"}))
	if err != nil || !strings.Contains(raw, "dependencies: {node:") || !strings.Contains(raw, "便笺") {
		t.Fatal(raw, err)
	}
}
