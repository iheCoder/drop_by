package dropby

import (
	"context"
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
