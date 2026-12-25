package dropby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"drop_by/internal/dropby/model"
	"drop_by/internal/dropby/tools/web"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// 使用真实配置加载路径，但所有供应商均指向测试服务，环境变量也只读测试桩。
func webTestConfig(t *testing.T, endpoint, extra string) Config {
	t.Helper()
	cfg, err := decodeConfig(strings.NewReader(fmt.Sprintf(`
models:
  providers:
    OpenAI: {protocol: openai_responses, base_url: %s/v1, api_key: search-secret, mid_turn_steering: false}
    Gemini: {protocol: gemini_generate_content, base_url: %s, api_key: gemini-secret}
  scenes:
    chat: {provider: Gemini, model: gemini-4-hydrogen, options: {generationConfig: {maxOutputTokens: 4096}}}
search:
  provider: openai
  base_url: %s/old
  openai:
    model: gpt-6.2-sol
    options: {max_output_tokens: 700, reasoning: {effort: low}, include: [message.output_text.logprobs]}
    web_search: {search_context_size: high}
%s`, endpoint, endpoint, endpoint, extra)), func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

const searchOutput = `[
 {"type":"web_search_call","status":"completed","id":"ws_a","action":{"type":"search","queries":["改写一","改写二"],"sources":[{"type":"url","url":"https://example.org/source"}]},"results":[{"type":"text_result","url":"https://example.org/a","title":"来源","snippet":"网页片段","future":{"value":9007199254740993}}]},
 {"type":"web_search_call","status":"completed","id":"ws_b","action":{"type":"open_page","url":"https://example.org/a"}},
 {"type":"web_search_call","status":"completed","id":"ws_c","action":{"type":"find_in_page","url":"https://example.org/a","pattern":"资料"}},
 {"type":"web_search_call","status":"completed","id":"ws_d","action":{"type":"search","query":"实际搜索"},"results":[{"type":"image_result","image_url":"https://example.org/pic"}]},
 {"type":"message","role":"assistant","content":[{"type":"output_text","text":"搜索模型的总结","annotations":[{"type":"url_citation","url":"https://example.org/cite","title":"引用"}]}]}
]`

func TestOpenAIWebStandalone(t *testing.T) {
	s, c, m := fixture(t)
	work := addWork(t, s, c, m, "chat")
	var requests, fetches atomic.Int32
	query := strings.Repeat("中文原始词", 40)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/old/fetch" {
			if r.Header.Get("Authorization") != "Bearer fetch-secret" {
				t.Error("读页密钥混用")
			}
			fetches.Add(1)
			fmt.Fprint(w, `{"content":"读页原文"}`)
			return
		}
		n := requests.Add(1)
		var req map[string]any
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer search-secret" || req["model"] != "gpt-6.2-sol" || req["input"] != query || req["store"] != false || req["tool_choice"] != "required" || req["max_output_tokens"] != float64(700) || req["max_tool_calls"] != float64(3) || asJSON(req["reasoning"]) != `{"effort":"low"}` {
			t.Error("独立搜索请求不匹配", req)
		}
		tools, ok := req["tools"].([]any)
		if !ok || len(tools) != 1 {
			t.Error(req)
			return
		}
		tool := tools[0].(map[string]any)
		size := "low"
		if n == 3 {
			size = "high"
		}
		if tool["type"] != "web_search" || tool["external_web_access"] != false || tool["search_context_size"] != size || tool["return_token_budget"] != "unlimited" || asJSON(tool["filters"]) != `{"allowed_domains":["example.org"]}` || asJSON(tool["user_location"]) != `{"city":"上海","type":"approximate"}` || asJSON(tool["image_settings"]) != `{"caption":false,"max_results":6}` || asJSON(tool["search_content_types"]) != `["text","image"]` {
			t.Error("工具原生参数丢失", tool)
		}
		if asJSON(req["include"]) != `["message.output_text.logprobs","web_search_call.action.sources","web_search_call.results"]` || strings.Contains(asJSON(req), "refresh") || strings.Contains(asJSON(req), "need_content") || strings.Contains(asJSON(req), m.Profile) {
			t.Error("请求混入其他场景或缺少原始数据", req)
		}
		fmt.Fprintf(w, `{"status":"completed","output":%s,"usage":{"input_tokens":1000,"output_tokens":100,"input_tokens_details":{"cached_tokens":400,"cache_write_tokens":200}},"ext":"%s原件尾部"}`, searchOutput, strings.Repeat("页", 12000))
	}))
	defer server.Close()
	cfg := webTestConfig(t, server.URL, "  api_key: fetch-secret\n  fetch_provider: deepseek")
	box := Toolbox{Store: s, Config: cfg, Hub: NewHub()}
	exec := func(name string, args any) toolReceipt {
		t.Helper()
		out, err := box.Execute(t.Context(), c, m, work, toolCall(name, args))
		var receipt toolReceipt
		if err != nil || json.Unmarshal([]byte(out), &receipt) != nil || receipt.Status != "succeeded" {
			t.Fatal(err, out)
		}
		return receipt
	}
	// 显式 false 覆盖默认值。只有首次、强刷、变更参数三次实际请求。
	params := map[string]any{"query": query, "max_tool_calls": 3, "search_context_size": "low", "external_web_access": false, "return_token_budget": "unlimited", "filters": map[string]any{"allowed_domains": []string{"example.org"}}, "user_location": map[string]string{"type": "approximate", "city": "上海"}, "image_settings": map[string]any{"caption": false, "max_results": 6}, "search_content_types": []string{"text", "image"}}
	r := exec("web", params)
	for _, key := range []string{"网页片段", "改写二", "实际搜索", "https://example.org/cite", "https://example.org/pic", "9007199254740993"} {
		if !strings.Contains(string(r.Result), key) {
			t.Fatal(key, string(r.Result))
		}
	}
	if strings.Contains(string(r.Result), "搜索模型的总结") || strings.Contains(string(r.Result), "原件尾部") {
		t.Fatal("成员现场重复装入供应商原包")
	}
	if repeat := exec("web", params); !strings.Contains(string(repeat.Result), `"reused":true`) {
		t.Fatal(string(repeat.Result))
	}
	params["refresh"] = true
	exec("web", params)
	delete(params, "refresh")
	delete(params, "search_context_size")
	exec("web", params)
	if tail := exec("external_recall", map[string]any{"id": r.ID, "keyword": "原件尾部"}); !strings.Contains(string(tail.Result), "原件尾部") {
		t.Fatal(string(tail.Result))
	}
	if got := exec("web", map[string]any{"urls": []string{"https://example.org/a", "https://example.org/a"}}); !strings.Contains(string(got.Result), "读页原文") {
		t.Fatal(string(got.Result))
	}
	// 两个搜索动作共 2 美分，不按查询词数或 open_page 计价。各笔费用仍归原成员和工作。
	var rows int
	err := s.db.QueryRow(`SELECT count(*) FROM usage_calls WHERE purpose='search' AND model='gpt-6.2-sol' AND provider='OpenAI' AND work_id=? AND member_id=? AND status='settled' AND cost_micros=22340 AND input_tokens=1000 AND cached_tokens=400 AND output_tokens=100`, work.ID, m.ID).Scan(&rows)
	usage, _ := s.Usage()
	if err != nil || rows != 3 || requests.Load() != 3 || fetches.Load() != 1 || usage.CostMicros != 3*22340+750 || usage.UnsettledMicros != 0 {
		t.Fatal(err, rows, requests.Load(), fetches.Load(), usage)
	}
}

func TestOpenAIWebUnavailableAndSettlement(t *testing.T) {
	s, c, m := fixture(t)
	work := addWork(t, s, c, m, "chat")
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		var body struct{ Input string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch body.Input {
		case "balance":
			w.WriteHeader(http.StatusPaymentRequired)
			fmt.Fprint(w, `{"error":{"message":"Insufficient Balance","code":"insufficient_balance"}}`)
		case "refused":
			w.WriteHeader(400)
			fmt.Fprint(w, `{"error":{"message":"invalid field search-secret"}}`)
		case "missing":
			fmt.Fprint(w, `{"status":"completed","output":[],"usage":{"input_tokens":100,"output_tokens":10}}`)
		case "empty":
			fmt.Fprint(w, `{"status":"completed","output":[{"type":"web_search_call","status":"completed","action":{"type":"search"},"results":[]}],"usage":{"input_tokens":100,"output_tokens":10}}`)
		default:
			fmt.Fprint(w, `{"status":"completed","output":[]}`)
		}
	}))
	defer server.Close()
	cfg := webTestConfig(t, server.URL, "")
	box := Toolbox{Store: s, Config: cfg, Hub: NewHub()}
	if cfg.SearchKey != "" || !cfg.SearchReady() || cfg.fetchReady() {
		t.Fatal("OpenAI 依赖了旧密钥")
	}
	tool, ok := box.lookup(m, c, work, "web")
	props := tool.definition.Function.Parameters.(map[string]any)["properties"].(map[string]any)
	if !ok || props["query"] == nil || props["filters"] == nil || props["url"] != nil || props["need_content"] != nil {
		t.Fatal(props)
	}
	c.ResearchPaused = true
	if _, ok := box.lookup(m, c, work, "web"); ok {
		t.Fatal("暂停后仍暴露搜索")
	}
	c.ResearchPaused = false
	m.Tools = []string{"read_page"}
	if _, ok := box.lookup(m, c, work, "web"); ok {
		t.Fatal("仅读页成员获得搜索")
	}
	m.Tools = []string{"search"}
	do := func(q string) (string, error) {
		return box.Execute(context.Background(), c, m, work, toolCall("web", map[string]string{"query": q}))
	}
	// 明确未收费的失败释放预留。有用量但没有调用搜索的响应结算模型费，绝不当空结果缓存。
	// 成功执行搜索即使结果为空仍按 OpenAI 费率结算。无用量的异常回执保留未知。
	for _, q := range []string{"balance", "refused", "missing", "missing", "empty", "empty", "lost"} {
		raw, err := do(q)
		if err != nil || strings.Contains(raw, "search-secret") || strings.Contains(raw, `"status":"succeeded"`) != (q == "empty") {
			t.Fatal(q, err, raw)
		}
	}
	u, _ := s.Usage()
	if requests.Load() != 6 || u.UnsettledMicros == 0 || u.CostMicros-u.UnsettledMicros != 10900 {
		t.Fatal(requests.Load(), u)
	}
	box.Config.WeeklyBudgetMicros = 1
	if _, err := do("blocked"); !errors.Is(err, ErrBudget) || requests.Load() != 6 {
		t.Fatal(err, requests.Load())
	}
}

// 真正走完一次群聊的入口、供应商协议转换、工具回执和后续发言。
// 主模型只收到网页材料，独立搜索模型只收到选中的查询词。
func TestOpenAIWebFromGemini(t *testing.T) {
	s, c, m := fixture(t)
	if err := s.AddUserMessage(mentionedMessage(c, m, "讨论用的私有前情，不应该送到搜索服务。"), time.Hour); err != nil {
		t.Fatal(err)
	}
	work := latestChatWork(t, s, c.ID)
	var turns, searches, rejected atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/v1beta/models/gemini-4-hydrogen:generateContent":
			if turns.Add(1) == 1 {
				if !strings.Contains(string(raw), `"name":"web"`) || !strings.Contains(string(raw), `"search_context_size"`) || strings.Contains(string(raw), `"need_content"`) {
					t.Error("Gemini 所见的 web 声明不符")
				}
				fmt.Fprint(w, `{"candidates":[{"finishReason":"STOP","content":{"role":"model","parts":[{"functionCall":{"name":"web","args":{"query":"公共查询"}}}]}}],"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":20,"totalTokenCount":120}}`)
				return
			}
			if !strings.Contains(string(raw), "网页片段") || !strings.Contains(string(raw), "functionResponse") || strings.Contains(string(raw), "搜索模型的总结") {
				t.Error("Gemini 未收到来自 OpenAI 的网页材料")
			}
			fmt.Fprintf(w, `{"candidates":[{"finishReason":"STOP","content":{"role":"model","parts":[{"text":%s}]}}],"usageMetadata":{"promptTokenCount":150,"candidatesTokenCount":10,"totalTokenCount":160}}`, asJSON(asJSON(Outcome{Message: "读到了。"})))
		case "/v1/responses":
			// 首选原生模型明确未执行，允许切换。备用 Gemini 拿到的仍是
			// 完整的 web 查询能力，不能因为首选用原生搜索而丢失。
			if strings.Contains(string(raw), `"model":"gpt-6.1-terra"`) {
				rejected.Add(1)
				if !strings.Contains(string(raw), `"type":"web_search"`) || strings.Contains(string(raw), `"name":"web"`) {
					t.Error("首选主模型没走原生搜索")
				}
				w.WriteHeader(429)
				fmt.Fprint(w, `{"error":{"code":"insufficient_quota"}}`)
				return
			}
			searches.Add(1)
			if !strings.Contains(string(raw), `"input":"公共查询"`) || strings.Contains(string(raw), "私有前情") || strings.Contains(string(raw), m.Name) {
				t.Error("独立搜索收到额外上下文")
			}
			fmt.Fprintf(w, `{"status":"completed","output":%s,"usage":{"input_tokens":100,"output_tokens":10}}`, searchOutput)
		default:
			t.Error(r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	cfg := webTestConfig(t, server.URL, "")
	cfg.editProviders(func(p *modelProvider) {
		if p.Protocol == responsesProtocol {
			p.NativeWebSearch = new(true)
		}
	})
	cfg.Models.pools[sceneChat] = []modelCandidate{
		{modelSettings: testConfig().Models.Scenes[sceneChat]},
		{modelSettings: cfg.Models.Scenes[sceneChat]},
	}
	if err := resolveProbabilities(cfg.Models.pools[sceneChat]); err != nil {
		t.Fatal(err)
	}
	client := &HTTPModel{Config: cfg, Store: s, Client: server.Client()}
	if err := NewEngine(s, client, cfg).process(t.Context(), work); err != nil {
		t.Fatal(err)
	}
	messages, err := s.Messages(c.ID, 0, 10)
	if err != nil || len(messages) != 2 || messages[1].Body != "读到了。" || turns.Load() != 2 || searches.Load() != 1 || rejected.Load() != 1 {
		t.Fatal(messages, turns.Load(), searches.Load(), rejected.Load(), err)
	}
}

// 同一批托管动作在普通 HTTP 和允许真人追加消息的 WebSocket 路径
// 都应只产生一笔主模型费用。原生记录可按 ID 回读，不能作为函数再次发出。
func TestOpenAIWebNative(t *testing.T) {
	for _, steer := range []bool{false, true} {
		t.Run(fmt.Sprintf("steer=%v", steer), func(t *testing.T) {
			s, c, m := fixture(t)
			if err := s.AddUserMessage(mentionedMessage(c, m, "看看原文"), time.Hour); err != nil {
				t.Fatal(err)
			}
			work := latestChatWork(t, s, c.ID)
			var count atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				var conn *websocket.Conn
				var err error
				if count.Add(1) != 1 || r.URL.Path != "/v1/responses" {
					t.Error("不应有独立搜索请求", r.URL.Path)
					http.NotFound(w, r)
					return
				}
				if steer {
					conn, err = websocket.Accept(w, r, nil)
					if err != nil {
						t.Error(err)
						return
					}
					defer conn.CloseNow()
					// 完整工具声明会超过测试服务器默认的 32 KiB 帧限制。
					conn.SetReadLimit(-1)
					err = wsjson.Read(r.Context(), conn, &body)
				} else {
					err = json.NewDecoder(r.Body).Decode(&body)
				}
				if err != nil {
					t.Error(err)
					return
				}
				if body["model"] != "gpt-6.1-terra" || body["tool_choice"] != nil || asJSON(body["include"]) != `["reasoning.encrypted_content","web_search_call.action.sources","web_search_call.results"]` {
					t.Error("主模型参数被替换", body["model"], body["include"])
				}
				if strings.Contains(asJSON(body["text"]), "json_object") {
					t.Error("OpenAI 不允许同时使用原生搜索和 JSON 模式")
				}
				var native, local int
				for _, entry := range body["tools"].([]any) {
					tool := entry.(map[string]any)
					if tool["type"] == "web_search" && tool["search_context_size"] == "high" {
						native++
					}
					if tool["name"] == "web" {
						local++
					}
				}
				if native != 1 || local != 0 {
					t.Error("原生搜索和独立搜索重复声明", native, local)
				}
				output := strings.Replace(searchOutput, "搜索模型的总结", `{\"message\":\"查到了。\"}`, 1)
				reply := fmt.Sprintf(`{"id":"resp","status":"completed","output":%s,"usage":{"input_tokens":1000,"output_tokens":100}}`, output)
				if steer {
					if err := conn.Write(r.Context(), websocket.MessageText, []byte(`{"type":"response.created","response":{"id":"resp"}}`)); err != nil {
						t.Error(err)
					}
					if err := conn.Write(r.Context(), websocket.MessageText, []byte(`{"type":"response.completed","response":`+reply+`}`)); err != nil {
						t.Error(err)
					}
				} else {
					fmt.Fprint(w, reply)
				}
			}))
			defer server.Close()
			cfg := webTestConfig(t, server.URL, "")
			cfg.editProviders(func(p *modelProvider) {
				if p.Protocol == responsesProtocol {
					p.NativeWebSearch = new(true)
					p.ToolDiscovery = new(true)
					p.MidTurnSteering = &steer
				}
			})
			cfg.Models.Scenes[sceneChat] = testConfig().Models.Scenes[sceneChat]
			engine := NewEngine(s, &HTTPModel{Config: cfg, Store: s, Client: server.Client()}, cfg)
			if err := engine.process(t.Context(), work); err != nil {
				t.Fatal(err)
			}
			msgs, err := s.Messages(c.ID, 0, 5)
			if err != nil || len(msgs) != 2 || msgs[1].Body != "查到了。" {
				t.Fatal(err, msgs)
			}
			usage, err := s.Usage()
			if err != nil || count.Load() != 1 || usage.Calls != 1 || usage.CostMicros != 21500 || usage.UnsettledMicros != 0 {
				t.Fatal(err, usage, count.Load())
			}
			start, end := budgetWeek(time.Now())
			report, err := s.readUsageReport(t.Context(), start, end, time.Now())
			if err != nil || len(report.Entries) != 1 || report.Entries[0].WebSearchCalls != 2 || report.Entries[0].Purpose != "chat" {
				t.Fatal("个人中心应看到一笔包含两次搜索的主模型账单", report.Entries, err)
			}
			tools, err := s.ToolRuns(c.ID, work.ID)
			if err != nil || len(tools) != 4 {
				t.Fatal(err, len(tools))
			}
			for _, run := range tools {
				if run.Name != "web" || run.Status != "succeeded" || run.MemberID != m.ID {
					t.Error(run)
				}
				if strings.Contains(string(run.Arguments), "改写二") {
					saved, err := engine.Tools.Execute(t.Context(), c, m, work, toolCall("external_recall", map[string]string{"id": run.ID}))
					if err != nil || !strings.Contains(saved, "9007199254740993") || !strings.Contains(saved, "https://example.org/source") {
						t.Fatal(err, saved)
					}
				}
			}
			list, err := s.actionTools(c, activityKey{WorkID: work.ID, Member: m.ID}, false)
			if err != nil || len(list) != 5 || list[0].Name != "search" || !strings.Contains(string(list[0].Arguments), "改写二") || list[1].Name != "read_page" || list[4].Name != "external_recall" {
				t.Fatal(list, err)
			}
		})
	}
}

// 路由转换不能改原目录。备用接入点、未授权搜索、研究暂停、仅允许读取
// 和普通 DeepSeek 配置下，均不应凭空多出一个原生搜索入口。
func TestOpenAIWebPerRoute(t *testing.T) {
	s, c, m := fixture(t)
	cfg := webTestConfig(t, "https://api.openai.com", "  fetch_provider: deepseek\n  api_key: another")
	box := Toolbox{Store: s, Config: cfg}
	settings := cfg.Models.Scenes[sceneResearch]
	k := cfg.Models.Providers[settings.Provider]
	if !k.nativeWebEnabled() {
		t.Fatal("官方接入点默认应可使用原生搜索")
	}
	for _, tc := range []struct {
		name                     string
		native, paused           bool
		access                   string
		wantNative, query, fetch bool
	}{
		{"both", true, false, "web", true, false, true},
		{"search", true, false, "search", true, false, false},
		{"fetch", true, false, "read_page", false, false, true},
		{"paused", true, true, "web", false, false, false},
		{"compatible", false, false, "web", false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k.NativeWebSearch = &tc.native
			c.ResearchPaused = tc.paused
			m.Tools = []string{tc.access}
			defs := box.Definitions(m, c, Work{})
			before := asJSON(defs)
			client := HTTPModel{Store: s, Config: cfg, Client: &http.Client{}}
			call, err := client.newModelCall(modelRoute{settings, k})
			if err != nil {
				t.Fatal(err)
			}
			selected, err := call.routeWebSearch(defs)
			if err != nil || asJSON(defs) != before {
				t.Fatal("改变了备用模型的目录", err)
			}
			var query, fetch bool
			for _, d := range selected {
				if d.Function.Name == "web" {
					p := d.Function.Parameters.(map[string]any)["properties"].(map[string]any)
					query, fetch = p["query"] != nil, p["url"] != nil
				}
			}
			if (call.webReserve > 0) != tc.wantNative || query != tc.query || fetch != tc.fetch {
				t.Fatal(call.webReserve, query, fetch)
			}
		})
	}
}

// 从已存在的 DeepSeek 工具声明切换。首轮搜完又发出旧式本地查询时，
// 返回可纠正的工具回执。下一轮带回原生结果，不能再次搜索或重新计价。
func TestOpenAIWebReplay(t *testing.T) {
	s, c, m := fixture(t)
	work := addWork(t, s, c, m, "chat")
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Model              string
			Tools, Input, Text json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
			t.Error(err)
			return
		}
		if b.Model != "gpt-6.1-terra" || string(b.Text) != `{"verbosity":"low"}` ||
			strings.Count(string(b.Tools), `"name":"web"`) != 1 || !strings.Contains(string(b.Tools), `"url"`) ||
			!strings.Contains(string(b.Tools), `"type":"web_search"`) || strings.Contains(string(b.Tools), `"query"`) ||
			strings.Contains(string(b.Input), "need_content") {
			t.Error("旧查询工具被重新声明，或当前读页、原生设置丢失", string(b.Tools), string(b.Text))
		}
		if requests.Add(1) == 1 {
			fmt.Fprint(w, `{"status":"completed","output":[
				{"type":"web_search_call","status":"completed","id":"ws1","action":{"type":"search"},"results":[{"url":"https://example.org/first"}]},
				{"type":"function_call","call_id":"old","name":"web","arguments":"{\"query\":\"旧式查询\"}"}
			],"usage":{"input_tokens":100,"output_tokens":10}}`)
			return
		}
		if !strings.Contains(string(b.Input), "https://example.org/first") || !strings.Contains(string(b.Input), "function_call_output") {
			t.Error("没有回放原生结果或本地工具回执")
		}
		fmt.Fprint(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"{}"}]}],"usage":{"input_tokens":100,"output_tokens":10}}`)
	}))
	defer server.Close()
	cfg := webTestConfig(t, server.URL, "  fetch_provider: deepseek\n  api_key: fetch-secret")
	cfg.editProviders(func(p *modelProvider) {
		if p.Protocol == responsesProtocol {
			p.NativeWebSearch = new(true)
			p.ToolDiscovery = new(true)
		}
	})
	settings := testConfig().Models.Scenes[sceneChat]
	settings.Options = map[string]any{"text": map[string]any{"verbosity": "low"}}
	cfg.Models.Scenes[sceneChat] = settings
	client := &HTTPModel{Config: cfg, Store: s, Client: server.Client()}
	box := Toolbox{Store: s, Config: cfg, Hub: NewHub()}
	call, err := client.newModelCall(cfg.Models.route(sceneChat))
	if err != nil {
		t.Fatal(err)
	}
	history, err := call.backend.(model.ToolHistorySession).PrepareToolHistory(
		[]ChatMessage{{Role: "user", Content: "看看网页"}}, []ToolDefinition{web.Definition("deepseek", true, true)})
	if err != nil {
		t.Fatal(err)
	}
	defs := []ToolDefinition{web.Definition("openai", true, true)}
	ctx := withUsageCall(context.WithValue(t.Context(), modelSceneKey{}, sceneChat), workUsage("chat", m.ID, c, work))
	reply, err := completeModel(ctx, client, &history, defs, true)
	if err != nil || len(reply.ToolCalls) != 1 {
		t.Fatal(err, reply)
	}
	result, err := box.Execute(ctx, c, m, work, reply.ToolCalls[0])
	if err != nil || !strings.Contains(result, "web_search") {
		t.Fatal(err, result)
	}
	history = append(history, reply, ChatMessage{Role: "tool", ToolCallID: "old", Content: result})
	if _, err := completeModel(ctx, client, &history, defs, true); err != nil {
		t.Fatal(err)
	}
	usage, err := s.Usage()
	if err != nil || requests.Load() != 2 || usage.CostMicros != 10300 || usage.Calls != 2 || usage.UnsettledMicros != 0 {
		t.Fatal(err, requests.Load(), usage)
	}
	list, err := s.actionTools(c, activityKey{WorkID: work.ID, Member: m.ID}, false)
	if err != nil || len(list) != 2 || list[0].Name != "search" || list[1].Status != "failed" {
		t.Fatal("未返回关键词的原生搜索应保留搜索身份", err, list)
	}
}

func TestOpenAIWebConfig(t *testing.T) {
	example, err := os.ReadFile("../../config.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	getenv := func(name string) string {
		switch name {
		case "OPENAI_API_KEY":
			return "official"
		case "DEEPSEEK_API_KEY":
			return "old"
		}
		return ""
	}
	// 即使仍配有两把密钥，切换一行后也不应再请求默认的 DeepSeek 读页。
	for _, text := range []string{string(example), "search: {}"} {
		cfg, err := decodeConfig(strings.NewReader(text), getenv)
		if err != nil || cfg.Search.Provider != "deepseek" || !cfg.fetchReady() || !cfg.SearchReady() {
			t.Fatal("旧配置和示例默认仍提供两项 DeepSeek 能力", err)
		}
	}
	cfg, err := decodeConfig(strings.NewReader(strings.Replace(string(example), "provider: deepseek", "provider: openai", 1)), getenv)
	if err != nil || cfg.Search.Provider != "openai" || !cfg.SearchReady() || cfg.fetchReady() ||
		cfg.Search.OpenAI.Model != "gpt-6-luna" || cfg.Models.Providers[cfg.Search.OpenAI.Provider].apiKey != "official" {
		t.Fatal("示例切换失败", err)
	}
}
