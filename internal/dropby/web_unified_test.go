package dropby

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// 只连接公开搜索服务。使用临时成员和账本，检查真实搜索结果能否作为下一次阅读的输入。
func TestLiveUnifiedWeb(t *testing.T) {
	if os.Getenv("DROPBY_LIVE_WEB") != "1" {
		t.Skip("显式启用 DeepSeek 搜索和读页")
	}
	cfg, err := LoadConfig()
	if err != nil || cfg.Search.Provider != "deepseek" || !cfg.SearchReady() || !cfg.fetchReady() {
		t.Fatal("缺少搜索配置", err)
	}
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "chat")
	box := Toolbox{Store: s, Config: cfg, Hub: NewHub()}
	execute := func(args any) toolReceipt {
		raw, err := box.Execute(t.Context(), c, m, w, toolCall("web", args))
		var r toolReceipt
		if err != nil || json.Unmarshal([]byte(raw), &r) != nil || r.Status != "succeeded" {
			t.Fatal(err, raw)
		}
		return r
	}
	r := execute(map[string]any{"query": "site:go.dev Go documentation", "count": 3})
	var a struct{ Results []struct{ URL string } }
	if json.Unmarshal(r.Result, &a) != nil || len(a.Results) == 0 {
		t.Fatal("搜索无结果")
	}
	args := map[string]string{"url": a.Results[0].URL}
	var page struct {
		Content string
		Reused  bool
	}
	if json.Unmarshal(execute(args).Result, &page) != nil || page.Content == "" || page.Reused {
		t.Fatal("未获取正文")
	}
	if json.Unmarshal(execute(args).Result, &page) != nil || !page.Reused {
		t.Fatal("未复用正文")
	}
	var n, cost int
	if err := s.db.QueryRow("SELECT count(*),sum(cost_micros) FROM usage_calls WHERE status='settled'").Scan(&n, &cost); err != nil || n != 2 {
		t.Fatal(err, n)
	}
	t.Logf("搜索 %d 条，首条 %s，正文 %d 字节，重复读取命中缓存，结算 %d 笔，估算 %d 微美元", len(a.Results), a.Results[0].URL, len(page.Content), n, cost)
}

func TestWebBatchAndMemberAccess(t *testing.T) {
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "chat")
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		var body map[string]any
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 1 || r.URL.Path != "/fetch" {
			t.Error(body, r.URL)
		}
		if body["url"] == "https://example.org/b" {
			fmt.Fprint(w, `{"content":""}`)
			return
		}
		fmt.Fprint(w, `{"content":"完整正文","extension":{"key":"原件"}}`)
	}))
	defer server.Close()
	cfg := testConfig()
	cfg.SearchURL = server.URL
	box := Toolbox{Store: s, Config: cfg, Hub: NewHub()}
	args := map[string]any{"urls": []string{"https://example.org/a", "https://example.org/b", "https://example.org/a"}}
	// 存量成员若仅有其中一项，不能因工具合并获得另一项。
	for _, name := range []string{"search", "read_page"} {
		m.Tools = []string{name}
		tool, ok := box.lookup(m, c, w, "web")
		props := tool.definition.Function.Parameters.(map[string]any)["properties"].(map[string]any)
		blocked := args
		if name == "read_page" {
			blocked = map[string]any{"query": "blocked"}
		}
		if !ok || (props["query"] != nil) != (name == "search") || (props["urls"] != nil) != (name == "read_page") {
			t.Fatal(name, props)
		}
		if _, err := box.perform(t.Context(), c, m, w, toolCall("web", blocked)); err == nil || requests != 0 {
			t.Fatal(name, err)
		}
	}
	raw, err := box.Execute(t.Context(), c, m, w, toolCall("web", args))
	var receipt toolReceipt
	var result struct {
		Pages []struct {
			Content, Error string
			Reused         bool
		}
	}
	if err != nil || json.Unmarshal([]byte(raw), &receipt) != nil || json.Unmarshal(receipt.Result, &result) != nil || len(result.Pages) != 3 || result.Pages[0].Content != "完整正文" || result.Pages[1].Error == "" || !result.Pages[2].Reused || requests != 2 {
		t.Fatal(err, requests, raw)
	}
	// 活动摘要只认领成功的页面，失败项与缓存命中各自保留状态。
	rows, err := s.actionTools(c, activityKey{WorkID: w.ID, Member: m.ID}, false)
	if err != nil || len(rows) != 3 || rows[1].Status != "failed" || !strings.Contains(rows[2].Result, "true") {
		t.Fatal(rows, err)
	}
	// 原件可回读，空页免费，重复地址命中缓存，不产生第三笔请求。
	saved, err := box.perform(t.Context(), c, m, w, toolCall("read_tool_result", map[string]string{"id": receipt.ID}))
	if err != nil || !strings.Contains(asJSON(saved), "原件") {
		t.Fatal(saved, err)
	}
	var n int
	var cost int64
	if err := s.db.QueryRow("SELECT count(*),sum(cost_micros) FROM usage_calls WHERE purpose='read_page'").Scan(&n, &cost); err != nil || n != 2 || cost != cfg.ToolCostMicros {
		t.Fatal(err, n, cost)
	}
}
