package mcptools

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// 短会话只接收当前 POST 的 JSON 或 SSE 响应，不另开常驻的 GET 订阅。
// SDK 继续负责新版请求元信息、旧版会话 ID 和会话关闭。
func (c Config) remote(wire *capture) mcp.Transport {
	return &mcp.StreamableClientTransport{
		Endpoint:             c.RemoteURL,
		HTTPClient:           &http.Client{Transport: &remoteTransport{headers: c.Headers, wire: wire}},
		DisableStandaloneSSE: true,
		MaxEventSize:         -1,
	}
}

type remoteTransport struct {
	headers map[string]string
	wire    *capture
}

func (t *remoteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	t.wire.mu.Lock()
	legacy := t.wire.legacyVersion
	t.wire.mu.Unlock()
	if legacy != "" && req.Header.Get("MCP-Protocol-Version") == "" {
		req.Header.Set("MCP-Protocol-Version", legacy)
	}
	for key, value := range t.headers {
		req.Header.Set(key, value)
	}
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil || resp.StatusCode < 400 || req.Method != http.MethodPost {
		return resp, err
	}

	// HTTP 失败可能没有 JSON-RPC 响应，SDK 会将错误正文缩成状态文字。
	// 保留收到的原件，再把相同字节交回 SDK，避免影响旧版协商或错误判定。
	data, readErr := io.ReadAll(resp.Body)
	resp.Body.Close()
	var body any = json.RawMessage(data)
	if !json.Valid(data) {
		body = string(data)
	}
	raw, _ := json.Marshal(map[string]any{"http_status": resp.StatusCode, "body": body})
	t.wire.mu.Lock()
	t.wire.raw = raw
	t.wire.mu.Unlock()
	if readErr != nil {
		return nil, readErr
	}
	resp.Body = io.NopCloser(bytes.NewReader(data))
	return resp, nil
}
