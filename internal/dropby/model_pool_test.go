package dropby

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"drop_by/internal/dropby/model/openai"
	"drop_by/internal/observe"
)

// 从 YAML 的真实入口解析，覆盖默认顺序、两项补足、显式零和三项必须填齐。
func TestPoolProbabilitiesAndStableScenes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		probs   []string
		want    []int
		invalid bool
	}{
		{"ordered", []string{"", "", ""}, []int{100, 0, 0}, false},
		{"complement", []string{"80", ""}, []int{80, 20}, false},
		{"complement_first", []string{"", "20"}, []int{80, 20}, false},
		{"standby", []string{"80", "20", "0"}, []int{80, 20, 0}, false},
		{"zero_first", []string{"0", ""}, []int{0, 100}, false},
		{"incomplete", []string{"80", "", "0"}, nil, true},
		{"under", []string{"75", "20"}, nil, true},
		{"over", []string{"90", "20", "0"}, nil, true},
		{"negative", []string{"101", "-1"}, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var config strings.Builder
			config.WriteString("models:\n  scenes:\n    chat:\n      candidates:\n")
			for i, p := range tc.probs {
				fmt.Fprintf(&config, "        - model: gpt-6.1-terra\n          options: {metadata: {marker: '%d'}}\n", i)
				if p != "" {
					fmt.Fprintf(&config, "          probability: %s\n", p)
				}
			}
			cfg, err := decodeConfig(strings.NewReader(config.String()), func(string) string { return "" })
			if tc.invalid {
				if err == nil {
					t.Fatal("无效概率被接受")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			counts := make([]int, len(tc.probs))
			for n := range 100 {
				plan := cfg.Models.replyPool(sceneChat, true, nil, func() float64 { return (float64(n) + 0.5) / 100 })
				for i, item := range cfg.Models.pools[sceneChat] {
					if plan.remaining[0].key == item.key {
						counts[i]++
					}
				}
			}
			if !slices.Equal(counts, tc.want) {
				t.Fatalf("100 个等距抽样点：%v，希望 %v", counts, tc.want)
			}
			// 对私聊等稳定场景，即使名单配置了权重也不能触发抽样。
			p := cfg.Models.replyPool(sceneChat, false, nil, func() float64 { panic("稳定场景抽签") })
			if p.remaining[0].key != cfg.Models.pools[sceneChat][0].key {
				t.Fatal("默认顺序改变")
			}
		})
	}
}

func TestReplyPoolActualRequestsAndSettlement(t *testing.T) {
	// 模型返回一次真实协议的工具调用。检查下一次 HTTP 的接入点、原生参数、回执和账本。
	for _, tc := range []struct {
		name, kind string
		want       []string
		failed     bool
	}{
		{"safe_switch", "group", []string{"B", "A", "C", "C"}, false},
		{"unknown", "group", []string{"B"}, true},
		{"partial_output", "group", []string{"B"}, true},
		{"charged_rejection", "group", []string{"B"}, true},
		{"direct", "direct", []string{"A", "A"}, false},
		{"resume", "group", []string{"B", "A", "A", "A"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, room, member := fixture(t)
			if tc.kind == "direct" {
				var err error
				room, err = s.CreateConversation("私聊", "direct", []string{member.ID}, testConfig().ExploreInterval)
				if err != nil {
					t.Fatal(err)
				}
			}
			models := map[string]string{"A": "gpt-6.1-terra", "B": "gpt-6.1-sol", "C": "gpt-6-luna"}
			limits := map[string]int{"A": 480, "B": 550, "C": 610}
			var attempts []string
			var firstStepReserves []int64
			var mu sync.Mutex
			toolIssued := false
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				who := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/"), "/responses")
				var body struct {
					Model    string
					Max      int `json:"max_output_tokens"`
					Metadata map[string]string
					Input    json.RawMessage
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					return
				}
				if r.Header.Get("Authorization") != "Bearer fake-"+who || body.Model != models[who] || body.Max != limits[who] || body.Metadata["marker"] != who {
					t.Errorf("实际请求与候选不一致：%s %s %d", who, body.Model, body.Max)
				}
				attempts = append(attempts, who)
				if !toolIssued {
					// 首步没有旧推理项，实际请求的字节上界与该候选的输出上限决定本笔预留。
					price, err := openai.PriceForModel(body.Model)
					if err != nil {
						t.Error(err)
						return
					}
					firstStepReserves = append(firstStepReserves, price.ReserveMicros(int(r.ContentLength), body.Max))
				}
				if tc.name == "unknown" || (tc.name == "resume" && len(attempts) == 3) {
					w.WriteHeader(503)
					io.WriteString(w, `{"error":{"message":"upstream connection lost"}}`)
					return
				}
				if tc.name == "partial_output" {
					w.WriteHeader(429)
					io.WriteString(w, `{"error":{"code":"insufficient_quota"},"output":[{"type":"message","content":[{"type":"output_text","text":"partial"}]}]}`)
					return
				}
				if tc.name == "charged_rejection" {
					w.WriteHeader(429)
					io.WriteString(w, `{"error":{"code":"insufficient_quota"},"usage":{"input_tokens":100,"output_tokens":10}}`)
					return
				}
				if (tc.name == "safe_switch" && who != "C") || (tc.name == "resume" && who == "B") {
					w.WriteHeader(429)
					io.WriteString(w, `{"error":{"code":"insufficient_quota"}}`)
					return
				}
				if !toolIssued {
					toolIssued = true
					fmt.Fprintf(w, `{"status":"completed","output":[{"type":"function_call","call_id":"read1","name":"read_conversation","arguments":%q}],"usage":{"input_tokens":100,"output_tokens":10}}`, asJSON(map[string]string{"conversation_id": room.ID}))
					return
				}
				if !strings.Contains(string(body.Input), "function_call_output") || !strings.Contains(string(body.Input), "read1") {
					t.Error("续接请求缺少配对的工具回执")
				}
				io.WriteString(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"{}"}]}],"usage":{"input_tokens":100,"output_tokens":10}}`)
			}))
			defer provider.Close()
			var config strings.Builder
			config.WriteString("models:\n  providers:\n")
			for _, id := range []string{"A", "B", "C"} {
				fmt.Fprintf(&config, "    %s: {protocol: openai_responses, base_url: %s/%s, api_key: fake-%s}\n", id, provider.URL, id, id)
			}
			config.WriteString("  scenes:\n    chat:\n      candidates:\n")
			for i, id := range []string{"A", "B", "C"} {
				fmt.Fprintf(&config, "        - {provider: %s, model: %s, probability: %d, options: {max_output_tokens: %d, metadata: {marker: %s}}}\n", id, models[id], []int{80, 20, 0}[i], limits[id], id)
			}
			cfg, err := decodeConfig(strings.NewReader(config.String()), func(string) string { return "" })
			if err != nil {
				t.Fatal(err)
			}
			model := &HTTPModel{Config: cfg, Store: s, Client: provider.Client()}
			e := NewEngine(s, model, cfg)
			draws := 0
			e.drawGroupModel = func() float64 { draws++; return 0.85 }
			msg := userMessage(room, "一起聊")
			msg.Mentions = []string{member.ID}
			if err = e.Submit(msg); err != nil {
				t.Fatal(err)
			}
			w := latestChatWork(t, s, room.ID)
			err = e.process(t.Context(), w)
			if tc.name == "resume" {
				if err == nil {
					t.Fatal("用量未知没有停下")
				}
				cp, readErr := s.loadAction(w.ID, member.ID)
				if readErr != nil || len(cp.RouteOrder) != 2 || cp.RouteOrder[0] != cfg.Models.pools[sceneChat][0].key {
					t.Fatal("未保留已选备用模型", readErr)
				}
				// 模拟用户明确恢复失败工作。新执行器只能从数据库续接已完成的工具步骤。
				e = NewEngine(s, model, cfg)
				e.drawGroupModel = func() float64 { t.Error("恢复时重新抽签"); return 0.85 }
				err = e.process(t.Context(), w)
			}
			mu.Lock()
			defer mu.Unlock()
			if (err != nil) != tc.failed || !slices.Equal(attempts, tc.want) {
				t.Fatalf("实际请求 %v，期望 %v，错误 %v", attempts, tc.want, err)
			}
			expectedDraws := 1
			if tc.kind == "direct" {
				expectedDraws = 0
			}
			if draws != expectedDraws {
				t.Fatalf("抽签 %d 次", draws)
			}
			// 按实际供应商、型号和费率核对。未知请求保留预留；已拒绝的请求释放预留。
			rows, err := s.db.Query("SELECT provider,model,status,outcome,cost_micros,reserved_micros,input_tokens,output_tokens FROM usage_calls ORDER BY id")
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var billed []string
			for rows.Next() {
				var id, name, status, outcome string
				var cost, reserve, in, out int
				if err = rows.Scan(&id, &name, &status, &outcome, &cost, &reserve, &in, &out); err != nil {
					t.Fatal(err)
				}
				billed = append(billed, id)
				if i := len(billed) - 1; i < len(firstStepReserves) && int64(reserve) != firstStepReserves[i] {
					t.Fatalf("%s 的预留 %d，希望 %d", id, reserve, firstStepReserves[i])
				}
				if models[id] != name || reserve <= 0 {
					t.Fatal("账本未按实际路由预留", id, name, reserve)
				}
				switch {
				case tc.name == "unknown" || tc.name == "partial_output" || (tc.name == "resume" && len(billed) == 3):
					if status != "unknown" || in != 0 || out != 0 {
						t.Fatal("未知请求被误结算", status, outcome)
					}
				case (tc.name == "safe_switch" && id != "C") || (tc.name == "resume" && id == "B"):
					if status != "settled" || outcome != "released" || cost != 0 {
						t.Fatal("明确拒绝未释放", status, outcome, cost)
					}
				default:
					if status != "settled" || cost != map[string]int{"A": 150, "B": 300, "C": 15}[id] || in != 100 || out != 10 {
						t.Fatalf("实际费用/用量错误：%s %s %d %d %d", id, status, cost, in, out)
					}
				}
			}
			if err := rows.Err(); err != nil || !slices.Equal(billed, tc.want) {
				t.Fatal("路由与账本不对应", billed, err)
			}
		})
	}
}

func TestPoolFallbackAcrossProtocolsKeepsToolReceipt(t *testing.T) {
	// 顺序池先由 Responses 找到互动卡片并读取群聊，第二步被明确拒绝后才转到 Gemini。
	// 用测光的只读接口回看三次请求，同一个工具回执应在新协议里可见而且只执行过一次。
	s, room, member := fixture(t)
	var openCalls, geminiCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/responses":
			if openCalls.Add(1) == 1 {
				fmt.Fprintf(w, `{"status":"completed","output":[{"type":"tool_search_call","execution":"server","arguments":{"paths":["chat_extras"]}},{"type":"tool_search_output","id":"hosted-discovery","execution":"server","tools":[{"type":"namespace","name":"chat_extras","tools":[{"type":"function","name":"chat_card"}]}]},{"type":"function_call","call_id":"read-once","name":"read_conversation","arguments":%q}],"usage":{"input_tokens":100,"output_tokens":10}}`, asJSON(map[string]string{"conversation_id": room.ID}))
			} else {
				w.WriteHeader(429)
				io.WriteString(w, `{"error":{"code":"rate_limit_exceeded"}}`)
			}
		case "/v1beta/models/gemini-4-hydrogen:generateContent":
			geminiCalls.Add(1)
			body, err := io.ReadAll(r.Body)
			if err != nil || r.Header.Get("x-goog-api-key") != "fake-native" || !strings.Contains(string(body), "先前的工具结果（read-once）") || !strings.Contains(string(body), `"maxOutputTokens":512`) {
				t.Error("跨协议的回执或原生参数丢失", err)
			}
			if strings.Contains(string(body), "hosted-discovery") || strings.Contains(string(body), "tool_search") || !strings.Contains(string(body), `"name":"chat_card"`) {
				t.Error("切换供应商后，工具没有按 Gemini 原生目录重建")
			}
			io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"{}"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":10,"totalTokenCount":110}}`)
		default:
			t.Errorf("未知协议请求 %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	raw := fmt.Sprintf(`
models:
  providers:
    first: {protocol: openai_responses, base_url: %s, api_key: fake-first, tool_discovery: true}
    backup: {protocol: gemini_generate_content, base_url: %s, api_key: fake-native}
  scenes:
    chat:
      candidates:
        - {provider: first, model: gpt-6.1-terra}
        - {provider: backup, model: gemini-4-hydrogen, options: {generationConfig: {maxOutputTokens: 512}}}`, server.URL, server.URL)
	cfg, err := decodeConfig(strings.NewReader(raw), func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	e := NewEngine(s, &HTTPModel{Config: cfg, Store: s, Client: server.Client()}, cfg)
	path := filepath.Join(t.TempDir(), "observe.sqlite")
	log, err := observe.OpenLog(path)
	if err != nil {
		t.Fatal(err)
	}
	go log.Serve()
	defer log.Close()
	msg := userMessage(room, "我们来看看")
	msg.Mentions = []string{member.ID}
	if err = e.Submit(msg); err != nil {
		t.Fatal(err)
	}
	w := latestChatWork(t, s, room.ID)
	if err = e.process(observe.WithTrace(t.Context(), log, "group-sample"), w); err != nil {
		t.Fatal(err)
	}
	tools, err := s.ToolRuns(room.ID, "")
	if err != nil || len(tools) != 1 || tools[0].Status != "succeeded" || openCalls.Load() != 2 || geminiCalls.Load() != 1 {
		t.Fatal("跨协议续接未完成", tools, openCalls.Load(), geminiCalls.Load(), err)
	}
	log.Sync()
	reader, err := observe.OpenRead(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	steps, err := observe.ListSteps(reader, "group-sample")
	if err != nil {
		t.Fatal(err)
	}
	var states []string
	for _, step := range steps {
		if step.Kind != "model" {
			continue
		}
		var provider, model string
		if err = s.db.QueryRow("SELECT provider,model FROM usage_calls WHERE id=?", step.BusinessID).Scan(&provider, &model); err != nil {
			t.Fatal(err)
		}
		if step.Name != model || !strings.HasPrefix(step.Summary, provider+" · ") {
			t.Fatal("测光与对应账本路由不一致", step)
		}
		states = append(states, provider+"/"+step.CostStatus)
	}
	if !slices.Equal(states, []string{"first/settled", "first/released", "backup/settled"}) {
		t.Fatal("测光失败结算错误", states)
	}
}

// 从群聊入口触发一次被点名的回复。Gemini 模拟中转返回同一个 400，
// 只有不带用量的拒绝才切到备用；备用实际调用发送工具，两个气泡只发布一次。
func TestGroupGemini400Fallback(t *testing.T) {
	for _, charged := range []bool{false, true} {
		t.Run(fmt.Sprintf("with_usage_%t", charged), func(t *testing.T) {
			s, room, member := fixture(t)
			var gemini, backup atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1beta/models/gemini-4-hydrogen:countTokens":
					io.WriteString(w, `{"totalTokens":100}`)
				case "/v1beta/models/gemini-4-hydrogen:generateContent":
					gemini.Add(1)
					body := map[string]any{"error": map[string]string{"message": "The request could not be completed."}}
					if charged {
						body["usageMetadata"] = map[string]int{"promptTokenCount": 100, "candidatesTokenCount": 10, "totalTokenCount": 110}
					}
					w.WriteHeader(400)
					json.NewEncoder(w).Encode(body)
				case "/responses":
					if backup.Add(1) == 1 {
						var req struct {
							Tools []struct {
								Name       string
								Parameters struct {
									Properties map[string]json.RawMessage
									Required   []string
								}
							}
						}
						if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
							t.Error(err)
						}
						found := false
						for _, tool := range req.Tools {
							if tool.Name == "send_message" {
								found = tool.Parameters.Properties["message"] == nil && tool.Parameters.Properties["messages"] != nil && tool.Parameters.Properties["reaction"] != nil && tool.Parameters.Properties["target"] != nil && !slices.Contains(tool.Parameters.Required, "messages")
							}
						}
						if !found {
							t.Error("实际请求应允许多气泡、私聊和单独回应表情")
						}
						fmt.Fprintf(w, `{"status":"completed","output":[{"type":"function_call","call_id":"send1","name":"send_message","arguments":%q}],"usage":{"input_tokens":100,"output_tokens":10}}`, `{"messages":["我想去泉州。","逛老街也行。"]}`)
					} else {
						io.WriteString(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"{}"}]}],"usage":{"input_tokens":100,"output_tokens":10}}`)
					}
				default:
					t.Errorf("意外请求 %s", r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			raw := fmt.Sprintf(`
models:
  providers:
    Gemini: {protocol: gemini_generate_content, base_url: %s, api_key: fake-native}
    backup: {protocol: openai_responses, base_url: %s, api_key: fake-backup}
  scenes:
    chat:
      candidates:
        - {provider: Gemini, model: gemini-4-hydrogen, probability: 10}
        - {provider: backup, model: gpt-6.1-terra, probability: 90}`, server.URL, server.URL)
			cfg, err := decodeConfig(strings.NewReader(raw), func(string) string { return "" })
			if err != nil {
				t.Fatal(err)
			}
			e := NewEngine(s, &HTTPModel{Config: cfg, Store: s, Client: server.Client()}, cfg)
			e.drawGroupModel = func() float64 { return 0 }
			msg := userMessage(room, "想去哪儿？")
			msg.Mentions = []string{member.ID}
			if err := e.Submit(msg); err != nil {
				t.Fatal(err)
			}
			err = e.process(t.Context(), latestChatWork(t, s, room.ID))
			if (err != nil) != charged || gemini.Load() != 1 {
				t.Fatal(err, gemini.Load())
			}
			var status, outcome string
			var cost, in, pending int64
			if err := s.db.QueryRow("SELECT status,outcome,cost_micros,input_tokens FROM usage_calls WHERE provider='Gemini'").Scan(&status, &outcome, &cost, &in); err != nil {
				t.Fatal(err)
			}
			if err := s.db.QueryRow("SELECT sum(unsettled_micros) FROM usage").Scan(&pending); err != nil || pending != 0 || status != "settled" {
				t.Fatal(err, pending, status)
			}
			rows, err := s.Messages(room.ID, 0, -1)
			if err != nil {
				t.Fatal(err)
			}
			if charged {
				if cost <= 0 || in != 100 || backup.Load() != 0 || len(rows) != 1 {
					t.Fatal("带用量的失败未按实际结算", cost, in, backup.Load(), rows)
				}
			} else if cost != 0 || outcome != "released" || backup.Load() != 2 || len(rows) != 3 || rows[1].AuthorID != member.ID || rows[2].AuthorID != member.ID || rows[1].Body != "我想去泉州。" || rows[2].Body != "逛老街也行。" {
				t.Fatal("无用量的拒绝未释放或备用没有完成本次发言", cost, outcome, backup.Load(), rows)
			}
		})
	}
}
