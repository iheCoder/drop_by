package dropby

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestExplorationWebOpeningAndResume(t *testing.T) {
	s, _, m := fixture(t)
	personal, err := s.personalConversation(m.ID)
	if err != nil {
		t.Fatal(err)
	}
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var args struct{ URL string }
		if err := json.NewDecoder(r.Body).Decode(&args); err != nil {
			t.Error(err)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/search") {
			fmt.Fprint(w, `{"results":[{"title":"旧搜索结果中的独有内容","url":"https://example.org/match"}]}`)
			return
		}
		path := strings.TrimPrefix(args.URL, "https://example.org/")
		_ = json.NewEncoder(w).Encode(map[string]string{"title": "论文 " + path, "content": "实验正文-" + path})
	}))
	defer web.Close()
	cfg := testConfig()
	cfg.SearchURL = web.URL
	previous := addWork(t, s, personal, m, "explore")
	base := NewEngine(s, nil, cfg)
	// 通过真正的工具存原件。工作窗口里有普通回执、整理同批的回执，以及成员明确选留的材料。
	execute := func(name string, args any) (ToolCall, string, string) {
		t.Helper()
		call := toolCall(name, args)
		raw, err := base.Tools.Execute(t.Context(), personal, m, previous, call)
		var receipt toolReceipt
		if err != nil || json.Unmarshal([]byte(raw), &receipt) != nil || receipt.Status != "succeeded" {
			t.Fatalf("旧工具 %s 失败：%s %v", name, raw, err)
		}
		return call, raw, receipt.ID
	}
	page, pageBody, pageID := execute("read_page", map[string]string{"url": "https://example.org/old"})
	search, searchBody, searchID := execute("search", map[string]string{"query": "同类实验"})
	_, _, selectedID := execute("read_page", map[string]string{"url": "https://example.org/selected"})
	note, err := s.organizeContext(personal, m, asJSON(map[string]any{"note": "下次想核对分组", "keep_tool_run_ids": []string{selectedID}}))
	if err != nil {
		t.Fatal(err)
	}
	history := []ChatMessage{
		{Role: "user", Content: organizedContextPrefix + asJSON(note)},
		{Role: "user", Content: organizedReceiptsPrefix + asJSON([]organizedReceipt{{Name: "search", CallID: search.ID, Result: searchBody}})},
		{Role: "assistant", ToolCalls: []ToolCall{page}},
		{Role: "tool", ToolCallID: page.ID, Content: pageBody},
	}
	if _, err := s.db.Exec(`INSERT INTO working_contexts(conversation_id,member_id,seen,messages) VALUES('',?,0,?)`, m.ID, asJSON(history)); err != nil {
		t.Fatal(err)
	}

	// 接收供应商实际会收到的 HTTP 请求。新场自己读一篇论文，下一次请求断线，然后新建引擎从断点恢复。
	current := addWork(t, s, personal, m, "explore")
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req discoveryRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		turn := requests.Add(1)
		input := asJSON(req.Input)
		for _, keep := range []string{current.ID, note.Note, selectedID, "实验正文-selected", page.ID, pageID, search.ID, searchID, "论文 old", "https://example.org/old", "同类实验"} {
			if !strings.Contains(input, keep) {
				t.Errorf("第 %d 轮缺少 %q", turn, keep)
			}
		}
		for _, archived := range []string{"实验正文-old", "旧搜索结果中的独有内容"} {
			if strings.Contains(input, archived) {
				t.Errorf("第 %d 轮重复带入 %q", turn, archived)
			}
		}
		switch turn {
		case 1:
			fmt.Fprintf(w, `{"status":"completed","output":[{"type":"function_call","name":"read_page","call_id":"current-paper","arguments":%q}],"usage":{"input_tokens":100,"output_tokens":10}}`, asJSON(map[string]string{"url": "https://example.org/current"}))
		case 2, 3:
			if !strings.Contains(input, "实验正文-current") {
				t.Errorf("第 %d 轮丢失正在读的论文正文", turn)
			}
			if turn == 2 {
				// 在供应商读完请求、尚未返回模型响应时断开连接。
				conn, _, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				_ = conn.Close()
				return
			}
			io.WriteString(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"{\"outcome\":\"完成\"}"}]}],"usage":{"input_tokens":100,"output_tokens":10}}`)
		default:
			t.Errorf("额外模型请求 %d", turn)
			http.Error(w, "unexpected request", http.StatusBadRequest)
		}
	}))
	defer server.Close()
	cfg.setModelEndpoint(server.URL)
	engine := func() *Engine { return NewEngine(s, &HTTPModel{Config: cfg, Store: s, Client: server.Client()}, cfg) }
	if _, err := engine().memberAction(t.Context(), personal, m, current); err == nil || requests.Load() != 2 {
		t.Fatalf("未在收到本场正文后断线：第 %d 轮，%v", requests.Load(), err)
	}
	if _, err := engine().memberAction(t.Context(), personal, m, current); err != nil || requests.Load() != 3 {
		t.Fatalf("同场恢复失败：第 %d 轮，%v", requests.Load(), err)
	}
}

func TestExplorationWebReferencesKeepTheirSource(t *testing.T) {
	s, room, m := fixture(t)
	personal, err := s.personalConversation(m.ID)
	if err != nil {
		t.Fatal(err)
	}
	old := addWork(t, s, personal, m, "explore")
	current := addWork(t, s, personal, m, "explore")
	paper := ToolRun{ID: "paper", CallID: "read-paper", Name: "read_page", Arguments: json.RawMessage(`{"url":"https://example.org/paper"}`),
		MemberID: m.ID, WorkID: old.ID, Status: "succeeded", CreatedAt: now(), Result: `{"title":"原始报告","content":"分组实验相关原文"}`}
	if err := s.RecordTool(paper); err != nil {
		t.Fatal(err)
	}
	// 回读一整份旧网页也可能把全文带回工作窗口。只收起这样的副本，保留成员实际读出的小段。
	e := NewEngine(s, nil, testConfig())
	for _, length := range []int{1000, 4} {
		call := toolCall("read_tool_result", map[string]any{"id": paper.ID, "length": length})
		body, err := e.Tools.Execute(t.Context(), personal, m, old, call)
		if err != nil {
			t.Fatal(err)
		}
		ref := s.previousWebReference(t.Context(), current, call.Function.Name, body)
		if length == 4 {
			if body != ref {
				t.Fatal("局部回读被当作整份旧网页收起")
			}
			continue
		}
		var fields map[string]string
		var receipt toolReceipt
		if json.Unmarshal([]byte(body), &receipt) != nil || json.Unmarshal([]byte(ref), &fields) != nil ||
			fields["tool_run_id"] != receipt.ID || fields["source_tool_run_id"] != paper.ID || fields["title"] != "原始报告" {
			t.Fatalf("回读工具的回执和原网页必须各自可寻：%s", ref)
		}
	}

	// 给几个不同入口放进同样的旧网页。如果以后有人把处理放进共用的窗口加载器，
	// 私聊、群聊和个人委托就会误收起这份正文；从正式行动入口捕获请求可以发现这种回归。
	direct, err := s.CreateConversation(m.Name, "direct", []string{m.ID}, testConfig().ExploreInterval)
	if err != nil {
		t.Fatal(err)
	}
	pageCall := toolCall("read_page", map[string]string{"url": "https://example.org/paper"})
	history := []ChatMessage{{Role: "assistant", ToolCalls: []ToolCall{pageCall}}, {Role: "tool", ToolCallID: pageCall.ID, Content: asJSON(paper.receipt())}}
	for _, tc := range []struct {
		c    Conversation
		kind string
	}{{direct, "chat"}, {room, "chat"}, {personal, "research"}} {
		t.Run(tc.c.Kind, func(t *testing.T) {
			w := addWork(t, s, tc.c, m, tc.kind)
			if _, err := s.db.Exec(`INSERT INTO working_contexts(conversation_id,member_id,seen,messages) VALUES(?,?,0,?)`, tc.c.ID, m.ID, asJSON(history)); err != nil {
				t.Fatal(err)
			}
			captured := errors.New("已取得请求")
			engine := NewEngine(s, modelFunc(func(_ context.Context, input []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
				for _, item := range input {
					if item.ToolCallID == pageCall.ID && item.Content == history[1].Content {
						return ChatMessage{}, captured
					}
				}
				t.Fatal("旧网页原文丢失")
				return ChatMessage{}, nil
			}), testConfig())
			if _, err := engine.actLocked(t.Context(), tc.c, m, w, "继续当前行动"); !errors.Is(err, captured) {
				t.Fatalf("请求未到达模型边界：%v", err)
			}
		})
	}
}

// 让普通页面、整理同批回执、旧截图及其回读与明确选留的材料一起跨场。
// 直接核对发往模拟供应商的文字和图片，不能只看工作窗口里有没有图片字节。
func TestExplorationWebBrowserOpeningAndReread(t *testing.T) {
	s, _, m := fixture(t)
	c, err := s.personalConversation(m.ID)
	if err != nil {
		t.Fatal(err)
	}
	cfg := testConfig()
	cfg.Browser.Enabled = true
	old := addWork(t, s, c, m, "explore")
	box := NewEngine(s, nil, cfg).Tools
	var payload string
	box.browser = func(context.Context, ToolRun) (json.RawMessage, error) {
		return json.RawMessage(payload), nil
	}
	var history []ChatMessage
	record := func(name string, args any) toolReceipt {
		t.Helper()
		call := toolCall(name, args)
		body, err := box.Execute(t.Context(), c, m, old, call)
		var receipt toolReceipt
		if err != nil || json.Unmarshal([]byte(body), &receipt) != nil || receipt.Status != "succeeded" {
			t.Fatal("准备历史工具回执失败", name, err)
		}
		history = append(history, ChatMessage{Role: "assistant", ToolCalls: []ToolCall{call}},
			ChatMessage{Role: "tool", ToolCallID: call.ID, Content: body})
		return receipt
	}
	pixel := func(label string) string { return base64.StdEncoding.EncodeToString([]byte(label)) }
	shot := func(label string) toolReceipt {
		payload = asJSON(map[string]any{"title": "画廊", "url": "https://example.org/gallery",
			"screenshot": map[string]string{"mime": "image/png", "data": pixel(label)}})
		return record("browser", map[string]string{"action": "screenshot"})
	}
	kept := shot("selected-image")
	note, err := s.organizeContext(c, m, asJSON(map[string]any{"note": "对照画面", "keep_tool_run_ids": []string{kept.ID}}))
	if err != nil {
		t.Fatal(err)
	}
	history = []ChatMessage{{Role: "user", Content: organizedContextPrefix + asJSON(note)}}
	image := shot("previous-image")
	reread := record("read_tool_result", map[string]string{"id": image.ID})
	// 与整理同批到达的原图，已经交付过，和明确选留的原图是不同的来源。
	batch := shot("same-batch-image")
	last := history[len(history)-1]
	receipts := []organizedReceipt{{Name: "browser", CallID: last.ToolCallID, Result: last.Content}}
	history = append(history[:len(history)-2], ChatMessage{Role: "user", Content: organizedReceiptsPrefix + asJSON(receipts)})
	payload = `{"matches":["仅在旧匹配中出现"]}`
	record("browser", map[string]string{"action": "find", "text": "资料"})
	payload = asJSON(map[string]any{
		"activity": map[string]any{
			"title": "旧文章", "url": "https://example.org/post",
			"target": map[string]string{"name": "Like", "pressed": "false"},
			"after":  map[string]string{"pressed": "true"},
		},
		"snapshot": strings.Repeat("网页正文", 1500) + "旧文末尾",
	})
	click := record("browser", map[string]string{"action": "click", "ref": "post_e3"})
	record("read_tool_result", map[string]any{"id": click.ID, "length": 10000})
	if _, err := s.db.Exec("INSERT INTO working_contexts(conversation_id,member_id,seen,messages) VALUES('',?,0,?)", m.ID, asJSON(history)); err != nil {
		t.Fatal(err)
	}

	// 开场只带选留图片。成员主动回读后，在下一次请求和同场断点恢复时都能
	// 拿到旧文尾部和原图。读取走已保存的记录，无需重做原来的点赞或截图。
	current := addWork(t, s, c, m, "explore")
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/responses/input_tokens" {
			fmt.Fprint(w, `{"input_tokens":100}`)
			return
		}
		var req struct{ Input json.RawMessage }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		input := string(req.Input)
		turn := requests.Add(1)
		t.Logf("请求 %d，输入 %d 字节，图片 %d 张", turn, len(input), visionInputCount(req.Input))
		for _, value := range []string{click.ID, image.ID, reread.ID, batch.ID, "旧文章", "https://example.org/post", "点赞", "画廊", "source_tool_run_id", "archived", pixel("selected-image")} {
			if !strings.Contains(input, value) {
				t.Errorf("第 %d 轮缺少 %q", turn, value)
			}
		}
		if strings.Contains(input, pixel("same-batch-image")) || strings.Contains(input, "仅在旧匹配中出现") {
			t.Error("整理同批截图或旧查找结果重新进入请求")
		}
		switch turn {
		case 1:
			if visionInputCount(req.Input) != 1 || strings.Contains(input, "旧文末尾") || strings.Contains(input, pixel("previous-image")) {
				t.Error("自动带入了上场网页或未选留的截图")
			}
			fmt.Fprintf(w, `{"status":"completed","output":[
				{"type":"function_call","name":"read_tool_result","call_id":"read-photo","arguments":%q},
				{"type":"function_call","name":"read_tool_result","call_id":"read-page","arguments":%q}],
				"usage":{"input_tokens":100,"output_tokens":10}}`, asJSON(map[string]string{"id": image.ID}), asJSON(map[string]any{"id": click.ID, "length": 10000}))
		case 2, 3:
			if visionInputCount(req.Input) != 2 || !strings.Contains(input, pixel("previous-image")) || !strings.Contains(input, "旧文末尾") {
				t.Error("主动回读或同场恢复缺少原图、网页正文")
			}
			if turn == 2 {
				conn, _, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				_ = conn.Close()
				return
			}
			fmt.Fprint(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"{\"outcome\":\"完成\"}"}]}],"usage":{"input_tokens":100,"output_tokens":10}}`)
		default:
			t.Error("发生额外请求")
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	cfg.setModelEndpoint(server.URL)
	engine := func() *Engine { return NewEngine(s, &HTTPModel{Config: cfg, Store: s, Client: server.Client()}, cfg) }
	if _, err = engine().memberAction(t.Context(), c, m, current); err == nil || requests.Load() != 2 {
		t.Fatalf("未在回读后中断：%d %v", requests.Load(), err)
	}
	if _, err = engine().memberAction(t.Context(), c, m, current); err != nil || requests.Load() != 3 {
		t.Fatalf("未能从断点恢复：%d %v", requests.Load(), err)
	}
}

// 截图与结构快照可在同一次操作中返回。成员只摘读了一段时，保留这段文字，
// 旧图片不自动跟随。再开一场也不能把这段摘读误判成整页。
func TestExplorationWebBrowserExcerpts(t *testing.T) {
	s, _, m := fixture(t)
	c, err := s.personalConversation(m.ID)
	if err != nil {
		t.Fatal(err)
	}
	old := addWork(t, s, c, m, "explore")
	current := addWork(t, s, c, m, "explore")
	cfg := testConfig()
	cfg.Browser.Enabled = true
	box := NewEngine(s, nil, cfg).Tools
	const original = `{"screenshot":{"data":"AQID","mime":"image/png"},"snapshot":"前一段，选中的正文，最后一段"}`
	box.browser = func(context.Context, ToolRun) (json.RawMessage, error) {
		return json.RawMessage(original), nil
	}
	shot := toolCall("browser", map[string]any{"action": "screenshot", "snapshot": true})
	body, err := box.Execute(t.Context(), c, m, old, shot)
	var source toolReceipt
	if err != nil || json.Unmarshal([]byte(body), &source) != nil || source.Status != "succeeded" {
		t.Fatal(body, err)
	}
	// 当前工作、未交付的历史和不属于本成员的记录不能被开场整理改变。
	for _, tc := range []struct {
		work    Work
		pending bool
	}{
		{old, false}, {current, true}, {Work{ID: current.ID, MemberID: "other"}, false},
	} {
		history := []ChatMessage{{Role: "assistant", ToolCalls: []ToolCall{shot}}, {Role: "tool", ToolCallID: shot.ID, Content: body, PendingDelivery: tc.pending}}
		s.referencePreviousWebResults(t.Context(), tc.work, history)
		if history[1].Content != body {
			t.Fatal("不应改动的回执被收起", tc)
		}
	}

	// 同时检查未到文末和从中间读到文末两种摘读，字符坐标要按中文字符计算。
	for _, length := range []int{5, 1000} {
		call := toolCall("read_tool_result", map[string]any{"id": source.ID, "query": "选中的正文", "length": length})
		raw, err := box.Execute(t.Context(), c, m, old, call)
		if err != nil || len(browserImageSources(ChatMessage{Role: "tool", Content: raw})) != 1 {
			t.Fatal(raw, err)
		}
		ref := s.previousWebReference(t.Context(), current, "read_tool_result", raw)
		if !strings.Contains(ref, "选中的正文") || len(browserImageSources(ChatMessage{Role: "tool", Content: ref})) != 0 ||
			s.previousWebReference(t.Context(), current, "read_tool_result", ref) != ref {
			t.Errorf("摘读丢失或仍附带旧图 %s", ref)
		}
	}
	// 索引、按路径读取的输入参数均不是网页原文。收起回执不改工具原件。
	for _, args := range []map[string]any{{}, {"id": source.ID, "arguments_path": "/action"}} {
		raw, err := box.Execute(t.Context(), c, m, old, toolCall("read_tool_result", args))
		if err != nil || raw != s.previousWebReference(t.Context(), current, "read_tool_result", raw) {
			t.Fatal(raw, err)
		}
	}
	var saved string
	if err := s.db.QueryRow("SELECT result FROM tool_runs WHERE id=?", source.ID).Scan(&saved); err != nil || saved != original {
		t.Fatal("原始浏览器结果被改写", saved, err)
	}

	// 回读时也能拿到取消瞬间已经生成的截图。下场不再自动附图，同时保留
	// 取消原因及已完成的事实，不能因为回读成功就把它改成一次成功的工具调用。
	box.browser = func(context.Context, ToolRun) (json.RawMessage, error) {
		return json.RawMessage(`{"execution":"completed","screenshot":{"data":"AQID","mime":"image/png"}}`), context.Canceled
	}
	cancelled := toolCall("browser", map[string]string{"action": "screenshot"})
	if _, err := box.Execute(t.Context(), c, m, old, cancelled); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	var id string
	if err := s.db.QueryRow("SELECT id FROM tool_runs WHERE call_id=? AND status='cancelled'", cancelled.ID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	raw, err := box.Execute(t.Context(), c, m, old, toolCall("read_tool_result", map[string]string{"id": id}))
	if err != nil || len(browserImageSources(ChatMessage{Role: "tool", Content: raw})) != 1 {
		t.Fatal(raw, err)
	}
	ref := s.previousWebReference(t.Context(), current, "read_tool_result", raw)
	if len(browserImageSources(ChatMessage{Role: "tool", Content: ref})) != 0 || !strings.Contains(ref, id) ||
		!strings.Contains(ref, "failed_at") || !strings.Contains(ref, "context canceled") || !strings.Contains(ref, "completed") {
		t.Fatal("跨场丢失取消证据或重复附图", ref)
	}
}
