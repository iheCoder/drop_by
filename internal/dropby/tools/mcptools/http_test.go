package mcptools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// 直接接收 SDK 实际发出的 HTTP 请求。旧服务不支持 discover，要求后续请求沿用
// 自己选定的版本与会话 ID。新服务则检查请求正文和协议头中的版本一致。
func mockRemote(t *testing.T, legacy bool, started chan struct{}) Config {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" || r.Header.Get("Authorization") != "Bearer test" || r.Header.Get("X-Service") != "mock" {
			t.Errorf("请求没有使用该服务的地址和配置头")
		}
		if r.Method == http.MethodDelete {
			if !legacy || r.Header.Get("Mcp-Session-Id") != "session-A" || r.Header.Get("Mcp-Protocol-Version") != "2025-06-18" {
				t.Errorf("关闭会话的协议头有误")
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method != http.MethodPost {
			t.Errorf("意外的请求 %s", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			ID     json.RawMessage
			Method string
			Params struct {
				Cursor, Name string
				Arguments    json.RawMessage
				Meta         map[string]any `json:"_meta"`
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		write := func(field, raw string) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"%s":%s}`, req.ID, field, raw)
		}
		switch req.Method {
		case "server/discover":
			if legacy {
				write("error", `{"code":-32601,"message":"method not found"}`)
			} else {
				write("result", `{"resultType":"complete","supportedVersions":["2026-07-28"],"capabilities":{"tools":{}}}`)
			}
			return
		case "initialize":
			if !legacy {
				t.Error("新版协商成功后又发起了旧握手")
			}
			w.Header().Set("Mcp-Session-Id", "session-A")
			write("result", `{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"mock","version":"1"}}`)
			return
		case "notifications/cancelled":
			w.WriteHeader(http.StatusAccepted)
			return
		}
		version := r.Header.Get("Mcp-Protocol-Version")
		if legacy {
			if version != "2025-06-18" || r.Header.Get("Mcp-Session-Id") != "session-A" {
				t.Errorf("%s 未保留服务选定的版本和会话 ID，版本 %q", req.Method, version)
			}
		} else if version != "2026-07-28" || req.Params.Meta["io.modelcontextprotocol/protocolVersion"] != version || r.Header.Get("Mcp-Method") != req.Method {
			t.Errorf("%s 新版协议头与正文不一致", req.Method)
		}
		switch req.Method {
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			switch req.Params.Cursor {
			case "":
				write("result", `{"tools":[{"name":"first","inputSchema":{"type":"object"},"extension":9007199254740993}],"nextCursor":"opaque+/="}`)
			case "opaque+/=":
				write("result", `{"tools":[{"name":"second","inputSchema":{"type":"object"}}]}`)
			default:
				t.Errorf("分页游标改变 %q", req.Params.Cursor)
				w.WriteHeader(http.StatusBadRequest)
			}
		case "tools/call":
			switch req.Params.Name {
			case "echo":
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(w, ": keep-alive\n\nevent: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"content\":[],\"structuredContent\":%s,\"extension\":9007199254740993}}\n\n", req.ID, req.Params.Arguments)
			case "failure":
				write("result", `{"isError":true,"content":[{"type":"text","text":"缺少参数"}],"extra":9007199254740993}`)
			case "http_error":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusTooManyRequests)
				fmt.Fprint(w, `{"message":"rate limited","extra":9007199254740993}`)
			case "wait":
				w.Header().Set("Content-Type", "text/event-stream")
				w.(http.Flusher).Flush()
				close(started)
				select {
				case <-r.Context().Done():
				case <-time.After(5 * time.Second):
					t.Error("取消没有关闭远端响应流")
				}
			}
		default:
			t.Errorf("未预期的方法 %s", req.Method)
		}
	}))
	t.Cleanup(server.Close)
	return Config{RemoteURL: server.URL + "/mcp", Headers: map[string]string{"Authorization": "Bearer test", "X-Service": "mock"}}
}

func TestRemoteListAndCall(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		cfg := mockRemote(t, legacy, nil)
		tools, err := List(t.Context(), cfg)
		if err != nil || len(tools) != 2 || !strings.Contains(string(tools[0]), "9007199254740993") || !strings.Contains(string(tools[1]), "second") {
			t.Fatalf("legacy=%v 分页 %s, %v", legacy, tools, err)
		}
		args := json.RawMessage(`{"n":9007199254740993,"x":[null,false,1.2500]}`)
		raw, err := Call(t.Context(), cfg, "echo", args)
		if err != nil || !strings.Contains(string(raw), string(args)) || !strings.Contains(string(raw), `"extension":9007199254740993`) {
			t.Fatalf("legacy=%v SSE 回执 %s, %v", legacy, raw, err)
		}
	}
}

func TestRemoteErrorsAndCancel(t *testing.T) {
	started := make(chan struct{})
	cfg := mockRemote(t, false, started)
	for _, name := range []string{"failure", "http_error"} {
		raw, err := Call(t.Context(), cfg, name, nil)
		if err == nil || !strings.Contains(string(raw), "9007199254740993") {
			t.Fatalf("%s 丢失服务原件 %s, %v", name, raw, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := Call(ctx, cfg, "wait", nil)
		done <- err
	}()
	select {
	case <-started:
		cancel()
	case err := <-done:
		t.Fatalf("服务未收到调用 %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("服务未收到调用")
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("取消原因丢失 %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("取消后仍等待远端响应")
	}
}
