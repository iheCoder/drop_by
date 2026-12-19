package dropby

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"drop_by/internal/dropby/model/gemini"
	"drop_by/internal/dropby/model/openai"
	"drop_by/internal/dropby/tools/browser"
)

func TestBrowserExperimentReceipts(t *testing.T) {
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "chat")
	box := NewEngine(s, nil, testConfig()).Tools
	m.Tools = append(m.Tools, "browser")
	call := toolCall("browser", map[string]any{"action": "click", "ref": "f2e19", "options": `{"clickCount":2}`})
	execute := func(call ToolCall) (string, error) { return box.Execute(t.Context(), c, m, w, call) }

	// 没有注入会话时普通服务不能误发浏览器请求。注入后也沿用当前聊天的探索暂停。
	if _, err := execute(call); err == nil {
		t.Fatal("未连接时出现浏览器")
	}
	seen := 0
	box.browser = func(ctx context.Context, run ToolRun) (json.RawMessage, error) {
		params := run.Arguments
		seen++
		if string(params) != call.Function.Arguments {
			t.Fatalf("参数变化 %s", params)
		}
		return json.RawMessage(asJSON(map[string]any{"snapshot": strings.Repeat("正文", 12000) + "原文尾部", "extra": map[string]int{"version": 3}})), nil
	}
	c.ResearchPaused = true
	if _, err := execute(call); err == nil || seen != 0 {
		t.Fatal("暂停期间仍执行了浏览器动作")
	}
	c.ResearchPaused = false

	// 含原生选项的同一次点击只能执行一次，原始页面和额外字段既要直接返回也要可回读。
	first, err := execute(call)
	if err != nil || !strings.Contains(first, "原文尾部") || !strings.Contains(first, "version") {
		t.Fatal("缺少完整响应", err)
	}
	second, err := execute(call)
	if err != nil || first != second || seen != 1 {
		t.Fatal("重放重复执行了动作", err)
	}
	var receipt toolReceipt
	if err = json.Unmarshal([]byte(first), &receipt); err != nil {
		t.Fatal(err)
	}
	read, err := execute(toolCall("external_recall", map[string]any{"id": receipt.ID, "keyword": "原文尾部"}))
	if err != nil || !strings.Contains(read, "原文尾部") {
		t.Fatal("尾部回读失败", err)
	}

	// 模拟点击已经发出、进程尚未来得及保存结果。不能在恢复时直接重放该点击。
	if _, err = s.db.Exec("UPDATE tool_runs SET status='running',result='' WHERE id=?", receipt.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = execute(call); !errors.Is(err, errUncertainTool) || seen != 1 {
		t.Fatal("未知点击被重发", err)
	}
}

// 模拟截图后的下一次模型请求、历史回读及供应商切换。字节只出现在需要视觉输入的位置。
func TestBrowserImageDelivery(t *testing.T) {
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "chat")
	m.Tools = append(m.Tools, "browser")
	box := NewEngine(s, nil, testConfig()).Tools
	data := []byte("browser-pixel-payload")
	encoded := base64.StdEncoding.EncodeToString(data)
	box.browser = func(_ context.Context, _ ToolRun) (json.RawMessage, error) {
		return json.RawMessage(asJSON(map[string]any{"tab": "p2", "screenshot": map[string]any{"mime": "image/png", "data": data}})), nil
	}
	call := toolCall("browser", map[string]any{"action": "screenshot"})
	result, err := box.Execute(t.Context(), c, m, w, call)
	var receipt toolReceipt
	if err != nil || json.Unmarshal([]byte(result), &receipt) != nil || receipt.ID == "" {
		t.Fatal(result, err)
	}
	for _, request := range []ToolCall{call, toolCall("external_recall", map[string]any{"id": receipt.ID})} {
		reply, err := box.Execute(t.Context(), c, m, w, request)
		if err != nil || strings.Contains(reply, encoded) {
			t.Fatal("工作窗口混入二进制", err)
		}
		history := []ChatMessage{{Role: "tool", ToolCallID: request.ID, Content: reply}}
		live, err := s.attachVision(history)
		if err != nil || len(live[0].Images) != 1 || len(history[0].Images) != 0 || !bytes.Equal(live[0].Images[0].Data, data) {
			t.Fatal("截图丢失或改写历史", err)
		}
		ai, err := (&openai.Client{CacheBreakpoints: true}).Build(live, 0, nil, false, nil)
		if err != nil || !bytes.Contains(ai, []byte("function_call_output")) || !bytes.Contains(ai, []byte(request.ID)) {
			t.Fatal("函数配对丢失", err)
		}
		other, err := (&gemini.Client{}).Build(live, -1, nil, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, body := range [][]byte{ai, other} {
			if visionInputCount(body) != 1 || bytes.Count(body, []byte(encoded)) != 1 || strings.Contains(modelTraceInput(body), encoded) {
				t.Fatal("图片交付或观测脱敏失败")
			}
		}
	}
	index, err := box.Execute(t.Context(), c, m, w, toolCall("external_recall", map[string]any{}))
	if err != nil || strings.Contains(index, encoded) {
		t.Fatal("索引混入二进制", err)
	}
	// 记忆展开出处时也只携带图片引用和原始网页信息。仍可按同一 ID 回读原图。
	note := saveTestExperience(t, box, c, m, w, memoryWrite{Body: "画面见截图", SourceIDs: []string{receipt.ID}})
	recall, err := box.Execute(t.Context(), c, m, w, toolCall("recall", map[string]any{"id": note.ID, "include_source_bodies": true}))
	if err != nil || strings.Contains(recall, encoded) || !strings.Contains(recall, "browser_image_id") ||
		!strings.Contains(recall, receipt.ID) || !strings.Contains(recall, "p2") {
		t.Fatal("展开记忆出处时混入图片编码或缺少页面与原图引用", err)
	}

	// 外部搜索也可能返回同名的顶层字段。核对实际落库的调用，不能把搜索结果当成回读。
	lookalike := ToolRun{ID: "search_record", WorkID: w.ID, MemberID: m.ID, ConversationID: c.ID,
		Name: "search", Status: "succeeded", Arguments: json.RawMessage(`{"query":"example"}`), CreatedAt: now(),
		Result: asJSON(map[string]string{"name": "browser", "tool_run_id": receipt.ID, "browser_image_id": receipt.ID})}
	if err := s.RecordTool(lookalike); err != nil {
		t.Fatal(err)
	}
	live, err := s.attachVision([]ChatMessage{{Role: "tool", Content: asJSON(lookalike.receipt())}})
	if err != nil || len(live[0].Images) != 0 {
		t.Fatal("外部工具返回值被当成了截图回读", err)
	}
}

// 截图完成时工作刚好取消。既不能把这次操作说成成功，也不能把原图编码塞进错误和回读的文字里。
func TestBrowserImageOnCancellation(t *testing.T) {
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "chat")
	m.Tools = append(m.Tools, "browser")
	box := NewEngine(s, nil, testConfig()).Tools
	data := []byte("cancelled screenshot")
	encoded := base64.StdEncoding.EncodeToString(data)
	box.browser = func(context.Context, ToolRun) (json.RawMessage, error) {
		return json.RawMessage(asJSON(map[string]any{"screenshot": map[string]any{"mime": "image/png", "data": data}})), context.Canceled
	}
	call := toolCall("browser", map[string]any{"action": "screenshot"})
	if _, err := box.Execute(t.Context(), c, m, w, call); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	runs, err := s.ToolRuns(c.ID, w.ID)
	if err != nil || len(runs) != 1 || runs[0].Status != "cancelled" || !strings.Contains(runs[0].Result, encoded) {
		t.Fatal("取消后丢失了原始回执或状态", err)
	}
	if strings.Contains(runs[0].contextResult(), encoded) {
		t.Fatal("取消回执的文字里出现了原图编码")
	}
	read := toolCall("external_recall", map[string]any{"id": runs[0].ID})
	body, err := box.Execute(t.Context(), c, m, w, read)
	if err != nil || strings.Contains(body, encoded) || !strings.Contains(body, "context canceled") {
		t.Fatal("回读丢失错误或混入原图编码", err)
	}
	live, err := s.attachVision([]ChatMessage{{Role: "tool", ToolCallID: read.ID, Content: body}})
	if err != nil || len(live[0].Images) != 1 || !bytes.Equal(live[0].Images[0].Data, data) {
		t.Fatal("未能回读已经拍到的原图", err)
	}
}

// 模拟供应商一次展开浏览器，随后根据网页回执连续操作。检查成员行动循环实际发出的每轮请求。
func TestBrowserHostedDiscovery(t *testing.T) {
	s, _, m := fixture(t)
	m.ID = "browser_member"
	m.Tools = append(m.Tools, "browser")
	if err := s.AddMember(m); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig()
	room, err := s.CreateConversation("浏览器", "direct", []string{m.ID}, cfg.ExploreInterval)
	if err != nil {
		t.Fatal(err)
	}
	work := addWork(t, s, room, m, "followup")

	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req discoveryRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		input := asJSON(req.Input)
		var output string
		switch calls.Add(1) {
		case 1:
			// HTTP 请求携带延迟声明。完整操作参数不应作为直接函数或提示词进入首轮。
			direct := map[string]bool{}
			var discovery, deferred bool
			for _, f := range req.Tools {
				switch f.Type {
				case "function":
					direct[f.Name] = true
				case "tool_search":
					discovery = true
				case "namespace":
					if f.Name != "local_browser" || len(f.Tools) != 1 {
						continue
					}
					child := f.Tools[0]
					deferred = f.Description == browser.Definition().Discovery.Description && child.Name == "browser" && child.DeferLoading &&
						bytes.Contains(child.Parameters, []byte("snapshot_options"))
				}
			}
			if direct["browser"] || !direct["web"] {
				t.Error("首轮直接提供的网页工具有误", direct)
			}
			if !discovery || !deferred || strings.Contains(input, "snapshot_options") {
				t.Error("浏览器发现入口或延迟声明有误")
			}
			output = `{"type":"tool_search_call","execution":"server","arguments":{"paths":["local_browser"]}},
				{"type":"tool_search_output","execution":"server","tools":[{"type":"namespace","name":"local_browser","tools":[{"type":"function","name":"browser"}]}]},
				{"type":"function_call","namespace":"local_browser","name":"browser","call_id":"open","arguments":"{\"action\":\"goto\",\"url\":\"https://example.test/\"}"}`
		case 2:
			if !strings.Contains(input, "tool_search_output") || !strings.Contains(input, "ref=e12") {
				t.Error("未回传发现记录或网页结构")
			}
			output = `{"type":"function_call","namespace":"local_browser","name":"browser","call_id":"click","arguments":"{\"action\":\"click\",\"ref\":\"e12\"}"}`
		case 3:
			if strings.Count(input, "tool_search_call") != 1 || !strings.Contains(input, "详情已展开") {
				t.Error("连续操作没有保留同一次发现及点击回执")
			}
			output = `{"type":"message","content":[{"type":"output_text","text":"{\"outcome\":\"完成\"}"}]}`
		default:
			t.Error("出现意外请求")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		fmt.Fprintf(w, `{"status":"completed","output":[%s],"usage":{"input_tokens":100,"output_tokens":20}}`, output)
	}))
	defer server.Close()

	cfg.setModelEndpoint(server.URL)
	engine := NewEngine(s, &HTTPModel{Config: cfg, Store: s, Client: server.Client()}, cfg)
	engine.Tools.browser = func(_ context.Context, run ToolRun) (json.RawMessage, error) {
		args := run.Arguments
		switch string(args) {
		case `{"action":"goto","url":"https://example.test/"}`:
			return json.RawMessage(`{"snapshot":"button [ref=e12]"}`), nil
		case `{"action":"click","ref":"e12"}`:
			return json.RawMessage(`{"snapshot":"详情已展开"}`), nil
		}
		return nil, fmt.Errorf("意外的浏览器操作 %s", args)
	}
	if _, err := engine.memberAction(t.Context(), room, m, work); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 {
		t.Fatal("未完成连续浏览", calls.Load())
	}
}

// 整理与截图同批时，工具回执会被重新装入一条 user 消息。核对实际 HTTP 请求中
// 同批新截图和主动回读的旧图仍按顺序送达，选留的旧截图也可随下一轮恢复。
func TestBrowserImagesAlongsideOrganization(t *testing.T) {
	s, _, m := fixture(t)
	cfg := testConfig()
	cfg.Browser.Enabled = true
	c, err := s.CreateConversation("整理截图", "direct", []string{m.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	w := addWork(t, s, c, m, "chat")
	const oldID = "old_browser_shot"
	pixel := func(text string) string { return base64.StdEncoding.EncodeToString([]byte(text)) }
	shot := func(text string) string {
		return asJSON(map[string]any{"screenshot": map[string]string{"mime": "image/png", "data": pixel(text)}})
	}
	if err = s.RecordTool(ToolRun{ID: oldID, WorkID: w.ID, MemberID: m.ID, ConversationID: c.ID, Name: "browser", Status: "succeeded", Arguments: json.RawMessage(`{"action":"screenshot"}`), Result: shot("old shot"), CreatedAt: now()}); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/responses/input_tokens" {
			fmt.Fprint(writer, `{"input_tokens":100}`)
			return
		}
		var req struct{ Input json.RawMessage }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		raw := req.Input
		var output string
		switch calls.Add(1) {
		case 1:
			output = `{"type":"function_call","name":"browser","call_id":"shot","arguments":"{\"action\":\"screenshot\"}"},
 {"type":"function_call","name":"organize_context","call_id":"arrange","arguments":"{\"note\":\"cards\"}"},
 {"type":"function_call","name":"external_recall","call_id":"old","arguments":"{\"id\":\"old_browser_shot\"}"}`
		case 2:
			if visionInputCount(raw) != 2 || !bytes.Contains(raw, []byte(pixel("new shot"))) || bytes.Index(raw, []byte(pixel("old shot"))) <= bytes.Index(raw, []byte(pixel("new shot"))) {
				t.Errorf("同批交付图片数量或顺序错误：%d", visionInputCount(raw))
			}
			output = `{"type":"function_call","name":"organize_context","call_id":"keep","arguments":"{\"note\":\"retained\",\"keep_tool_run_ids\":[\"old_browser_shot\"]}"}`
		case 3:
			if visionInputCount(raw) != 1 || !bytes.Contains(raw, []byte(pixel("old shot"))) {
				t.Errorf("主动选留的截图丢失：%d", visionInputCount(raw))
			}
			output = `{"type":"message","content":[{"type":"output_text","text":"{\"outcome\":\"done\"}"}]}`
		default:
			t.Error("多余请求")
			writer.WriteHeader(http.StatusBadRequest)
			return
		}
		fmt.Fprintf(writer, `{"status":"completed","output":[%s],"usage":{"input_tokens":100,"output_tokens":20}}`, output)
	}))
	defer server.Close()
	cfg.setModelEndpoint(server.URL)
	e := NewEngine(s, &HTTPModel{Config: cfg, Store: s, Client: server.Client()}, cfg)
	e.Tools.browser = func(_ context.Context, _ ToolRun) (json.RawMessage, error) {
		return json.RawMessage(shot("new shot")), nil
	}
	if _, err = e.memberAction(t.Context(), c, m, w); err != nil {
		t.Fatal(err)
	}
	saved, err := s.loadWorkingContext(c.ID, m.ID)
	window := asJSON(saved.Messages)
	if err != nil || calls.Load() != 3 || strings.Contains(window, pixel("old shot")) || strings.Contains(window, pixel("new shot")) {
		t.Fatal("次数异常或原图被写入上下文", err, calls.Load())
	}
}

// 正文和便笺可以提到别的截图。供应商只应收到明确回读的图片，不能见到编号就附图。
func TestBrowserImageSourcesIgnoreQuotedReferences(t *testing.T) {
	quoted := `{"tool_run_id":"other","result":{"browser_image_id":"other"}}`
	index := asJSON(toolReceipt{ID: "index", Result: json.RawMessage(`{"snapshot":"browser_image_id","browser_image_id":"other"}`)})
	for _, msg := range []ChatMessage{
		{Role: "user", Content: quoted},
		{Role: "tool", Content: index},
		{Role: "user", Content: organizedContextPrefix + asJSON(organizedContext{Note: quoted})},
		{Role: "user", Content: organizedReceiptsPrefix + asJSON([]organizedReceipt{{Name: "recall", Result: quoted}})},
	} {
		if ids := browserImageSources(msg); len(ids) != 0 {
			t.Fatalf("把正文误认作图片引用：%v", ids)
		}
	}
}

// 同一次观察可能有很短的变化和很长的对照原文。首次、重放和两家供应商
// 都只收到选定部分，按路径回读原件时能直接取到最后一段，且不会触发浏览器。
func TestBrowserArchiveDelivery(t *testing.T) {
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "chat")
	box := NewEngine(s, nil, testConfig()).Tools
	m.Tools = append(m.Tools, "browser")
	for _, fail := range []bool{false, true} {
		calls := 0
		box.browser = func(_ context.Context, _ ToolRun) (json.RawMessage, error) {
			calls++
			data := json.RawMessage(asJSON(map[string]any{"changes": "新评论", "archive": map[string]any{
				"text": strings.Repeat("旧", 26000) + "原文尾部", "extra": []string{"扩展原件"},
			}}))
			if fail {
				return data, errors.New("观察中断")
			}
			return data, nil
		}
		call := toolCall("browser", map[string]any{"action": "observe"})
		run := func(call ToolCall) toolReceipt {
			t.Helper()
			raw, err := box.Execute(t.Context(), c, m, w, call)
			var r toolReceipt
			if err != nil || json.Unmarshal([]byte(raw), &r) != nil {
				t.Fatal(err, raw)
			}
			return r
		}
		r := run(call)
		if (r.Status == "failed") != fail || asJSON(run(call)) != asJSON(r) {
			t.Fatal(r.Status)
		}
		history := []ChatMessage{{Role: "tool", ToolCallID: call.ID, Content: asJSON(r)}}
		ai, err := (&openai.Client{}).Build(history, -1, nil, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		g, err := (&gemini.Client{}).Build(history, -1, nil, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, body := range [][]byte{ai, g} {
			if !bytes.Contains(body, []byte("新评论")) || !bytes.Contains(body, []byte("archived_fields")) || bytes.Contains(body, []byte("旧")) || bytes.Contains(body, []byte("扩展原件")) {
				t.Fatalf("原件混入请求，%d bytes", len(body))
			}
		}
		path := "/archive/"
		if fail {
			path = "/browser" + path
		}
		for field, word := range map[string]string{"text": "原文尾部", "extra/0": "扩展原件"} {
			read := run(toolCall("external_recall", map[string]any{"id": r.ID, "path": "/result" + path + field, "keyword": word}))
			if read.Status != "succeeded" || !strings.Contains(string(read.Result), word) || strings.Contains(string(read.Result), "browser_image_id") {
				t.Fatal(string(read.Result))
			}
		}
		full := run(toolCall("external_recall", map[string]any{"id": r.ID, "length": 30000}))
		if calls != 1 || !strings.Contains(string(full.Result), "原文尾部") || strings.Contains(string(full.Result), "browser_image_id") {
			t.Fatal("原件不可回读或重复操作")
		}
	}
}
