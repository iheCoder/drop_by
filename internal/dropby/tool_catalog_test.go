package dropby

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
)

func TestToolCatalogMatchesExecutableTools(t *testing.T) {
	// 召集人同时持有临时职责，群聊中可见全部工具。声明和执行必须取同一份目录，
	// 模型侧适配当次声明后，不能污染下一次调用或成员的配置。
	s, c, m := fixture(t)
	if _, err := s.db.Exec("UPDATE conversations SET coordinator_id=? WHERE id=?", m.ID, c.ID); err != nil {
		t.Fatal(err)
	}
	c.Responsibilities = []Responsibility{{ID: "active", ScopeID: "scope", MemberID: m.ID}}
	w := Work{Kind: "chat", ID: "scope", MemberID: m.ID, ConversationID: c.ID}
	cfg := testConfig()
	cfg.Browser.Enabled = true
	box := NewEngine(s, nil, cfg).Tools
	defer box.Close()
	want := []string{
		"apply_instruction", "set_wakeup_rhythm", "set_personal_focus", "read_domain_profile", "organize_context",
		"send_message", "read_tool_result", "recall", "remember", "read_work", "artifact_app", "save_artifact", "cancel_work", "group_chat",
		"schedule_followup", "schedule_exploration", "close_responsibility", "delegate_work", "react_to_message",
		"chat_card", "ask_question", "send_private", "search", "read_page", "browser", "read_conversation", "search_capabilities", "load_skill", "install_skill",
	}
	var got []string
	for _, def := range box.Definitions(m, c, w) {
		name := def.Function.Name
		got = append(got, name)
		tool, ok := box.lookup(m, c, w, name)
		if !ok || tool.run == nil || asJSON(def) != asJSON(tool.definition) || asJSON(def.Discovery) != asJSON(tool.definition.Discovery) {
			t.Errorf("%s 的声明和执行入口不一致", name)
		}
		if def.Discovery != nil {
			def.Discovery.Description = ""
		}
		delete(def.Function.Parameters.(map[string]any), "properties")
	}
	if !slices.Equal(got, want) {
		t.Fatalf("工具清单或顺序变化 %v", got)
	}
	// 研究时直接提供作品工具，浏览器按需加载。暂停后要同步收回执行入口。
	w.Kind = "research"
	for _, name := range []string{"save_artifact", "browser"} {
		tool, ok := box.lookup(m, c, w, name)
		discovery := tool.definition.Discovery
		if !ok || tool.definition.Function.Parameters.(map[string]any)["properties"] == nil || (name == "browser") != (discovery != nil) || (discovery != nil && discovery.Description == "") {
			t.Fatalf("%s 的研究场景声明错误 %+v", name, discovery)
		}
	}
	c.ResearchPaused = true
	for _, name := range []string{"search", "read_page", "browser", "schedule_exploration", "schedule_followup", "delegate_work"} {
		if _, ok := box.lookup(m, c, w, name); ok {
			t.Errorf("暂停后仍能执行 %s", name)
		}
	}
	if !slices.Equal(m.Tools, defaultMemberTools()) {
		t.Fatalf("成员配置被改写 %v", m.Tools)
	}
}

func TestSearchRejectsMalformedQueryBeforeBilling(t *testing.T) {
	// 模拟一个对错误入参也返回成功的供应商，确认参数错误在本地就变成失败回执。
	s, c, m := fixture(t)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		fmt.Fprint(w, `{"results":[{"url":"https://example.com"}]}`)
	}))
	defer server.Close()
	cfg := testConfig()
	cfg.SearchURL = server.URL
	box := NewEngine(s, nil, cfg).Tools
	defer box.Close()
	work := addWork(t, s, c, m, "research")
	for _, query := range []any{[]string{"wrong"}, 42, true, map[string]string{"a": "b"}} {
		call := toolCall("search", map[string]any{"query": query})
		raw, err := box.Execute(context.Background(), c, m, work, call)
		var r toolReceipt
		if err != nil || json.Unmarshal([]byte(raw), &r) != nil || r.ID == "" || r.Status != "failed" {
			t.Errorf("非法 query 没有得到失败回执 %s %v", raw, err)
		}
	}
	var billed int
	if err := s.db.QueryRow("SELECT count(*) FROM usage_calls").Scan(&billed); err != nil || requests.Load() != 0 || billed != 0 {
		t.Fatalf("requests=%d usage_calls=%d err=%v", requests.Load(), billed, err)
	}
}
