package mcptools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func mockConfig(t *testing.T, mode string) Config {
	t.Helper()
	command, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return Config{Command: command, Args: []string{"-test.run=^TestStdioPeer$", "--", "one argument"}, Env: map[string]string{"DROPBY_MCP_TEST": mode, "GORACE": "atexit_sleep_ms=0"}}
}

// 用测试可执行文件作为独立 MCP 服务，核对真实 stdin/stdout、环境变量、
// 进程参数及游标。服务可以选择只支持旧握手，或检查新协议的每次请求元数据。
func TestStdioPeer(t *testing.T) {
	mode := os.Getenv("DROPBY_MCP_TEST")
	if mode == "" {
		return
	}
	if os.Args[len(os.Args)-1] != "one argument" {
		os.Exit(2)
	}
	in, out := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	ready := false
	for {
		var req struct {
			ID     json.RawMessage
			Method string
			Params struct {
				Meta         map[string]any `json:"_meta"`
				Cursor, Name string
				Arguments    json.RawMessage
			}
		}
		if in.Decode(&req) != nil {
			os.Exit(0)
		}
		reply := func(field string, data any) {
			if out.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, field: data}) != nil {
				os.Exit(3)
			}
		}
		switch req.Method {
		case "server/discover":
			if mode == "legacy" {
				reply("error", map[string]any{"code": -32601, "message": "method not found"})
			} else {
				reply("result", json.RawMessage(`{"resultType":"complete","supportedVersions":["2026-07-28"],"capabilities":{"tools":{}}}`))
				ready = true
			}
			continue
		case "initialize":
			reply("result", json.RawMessage(`{"protocolVersion":"2025-11-25","capabilities":{"tools":{}},"serverInfo":{"name":"test","version":"1"}}`))
			continue
		case "notifications/initialized":
			ready = true
			continue
		}
		if !ready || (mode != "legacy" && req.Params.Meta["io.modelcontextprotocol/protocolVersion"] != "2026-07-28") {
			os.Exit(4)
		}
		switch req.Method {
		case "tools/list":
			switch {
			case mode == "empty":
				reply("result", json.RawMessage(`{"tools":[]}`))
			case mode == "missing":
				reply("result", json.RawMessage(`{}`))
			case req.Params.Cursor == "" || mode == "repeat":
				reply("result", json.RawMessage(`{"tools":[{"name":"first","inputSchema":{"type":"object","x-precision":9007199254740993},"future":true}],"nextCursor":"opaque+/?="}`))
			case req.Params.Cursor == "opaque+/?=":
				reply("result", json.RawMessage(`{"tools":[{"name":"second","inputSchema":{"type":"object"},"unknown":{"ok":true}}]}`))
			default:
				os.Exit(5)
			}
		case "tools/call":
			switch req.Params.Name {
			case "echo":
				reply("result", map[string]any{
					"content":           []any{map[string]any{"type": "text", "text": strings.Repeat("长", 90000) + "尾部", "extension": true}},
					"structuredContent": req.Params.Arguments,
					"future":            json.RawMessage(`{"id":9007199254740993}`),
				})
			case "empty":
				reply("result", json.RawMessage(`{"content":[]}`))
			case "missing":
				reply("result", json.RawMessage(`{"extra":"缺少内容"}`))
			case "bad":
				reply("result", json.RawMessage(`{"content":[{"type":"text","text":"参数无效"}],"isError":true,"extra":"业务原件"}`))
			case "wait":
				if os.WriteFile(os.Getenv("DROPBY_MCP_READY"), []byte("ready"), 0600) != nil {
					os.Exit(6)
				}
				time.Sleep(time.Hour)
			case "input":
				reply("result", json.RawMessage(`{"resultType":"input_required","inputRequests":{},"requestState":"稍后"}`))
			default:
				reply("error", json.RawMessage(`{"code":-32602,"message":"no such tool","data":{"debug":9007199254740993}}`))
			}
		default:
			os.Exit(7)
		}
	}
}

func TestListAllPages(t *testing.T) {
	for _, mode := range []string{"modern", "legacy"} {
		tools, err := List(t.Context(), mockConfig(t, mode))
		if err != nil || len(tools) != 2 || !strings.Contains(string(tools[0]), `"x-precision":9007199254740993`) || !strings.Contains(string(tools[0]), `"future":true`) || !strings.Contains(string(tools[1]), `"unknown":{"ok":true}`) {
			t.Fatalf("%s 目录 %s, %v", mode, tools, err)
		}
	}
	if tools, err := List(t.Context(), mockConfig(t, "empty")); err != nil || len(tools) != 0 {
		t.Fatalf("合法空列表 %s, %v", tools, err)
	}
	for _, mode := range []string{"repeat", "missing"} {
		if tools, err := List(t.Context(), mockConfig(t, mode)); err == nil || len(tools) != 0 {
			t.Fatalf("异常分页 %s 被误认作有效目录 %s, %v", mode, tools, err)
		}
	}
}

func TestCallPreservesOriginal(t *testing.T) {
	// 直接比较子进程回传的原生参数，避免嵌套字段、大整数或数字字面量在中间层丢失。
	args := json.RawMessage(`{"n":9007199254740993,"unknown":[false,null,{"v":1.2500}],"text":"参数 空格"}`)
	for _, mode := range []string{"modern", "legacy"} {
		raw, err := Call(t.Context(), mockConfig(t, mode), "echo", args)
		var result struct {
			StructuredContent json.RawMessage
			Content           []struct {
				Text      string
				Extension bool
			}
			Future json.RawMessage
		}
		if err != nil || json.Unmarshal(raw, &result) != nil || string(result.StructuredContent) != string(args) || len(result.Content) != 1 || result.Content[0].Text != strings.Repeat("长", 90000)+"尾部" || !result.Content[0].Extension || string(result.Future) != `{"id":9007199254740993}` {
			t.Fatalf("%s 工具回执长度 %d，送到服务的参数 %s, %v", mode, len(raw), result.StructuredContent, err)
		}
	}
	if raw, err := Call(t.Context(), mockConfig(t, "modern"), "empty", nil); err != nil || string(raw) != `{"content":[]}` {
		t.Fatalf("合法空结果 %s, %v", raw, err)
	}
	for name, marker := range map[string]string{"missing": "缺少内容", "bad": "业务原件", "input": "稍后", "absent": "9007199254740993"} {
		raw, err := Call(t.Context(), mockConfig(t, "modern"), name, nil)
		if err == nil || !strings.Contains(string(raw), marker) {
			t.Fatalf("%s 未保留失败原文 %s, %v", name, raw, err)
		}
	}
}

func TestCallCancellation(t *testing.T) {
	// 等服务确定已收到调用再取消，确保对方不再读写时不会卡住等待会话结束。
	cfg := mockConfig(t, "modern")
	marker := filepath.Join(t.TempDir(), "started")
	cfg.Env["DROPBY_MCP_READY"] = marker
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := Call(ctx, cfg, "wait", nil)
		done <- err
	}()
	deadline := time.After(5 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("服务提前退出 %v", err)
		case <-deadline:
			t.Fatal("服务未收到调用")
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("取消原因为 %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("取消未结束子进程")
	}
}
