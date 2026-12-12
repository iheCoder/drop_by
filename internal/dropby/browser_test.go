package dropby

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"drop_by/internal/dropby/model/gemini"
	"drop_by/internal/dropby/model/openai"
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
	box.browser = func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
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
	read, err := execute(toolCall("read_tool_result", map[string]any{"id": receipt.ID, "query": "原文尾部"}))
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
	box.browser = func(_ context.Context, _ json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(asJSON(map[string]any{"tab": "p2", "screenshot": map[string]any{"mime": "image/png", "data": data}})), nil
	}
	call := toolCall("browser", map[string]any{"action": "screenshot"})
	result, err := box.Execute(t.Context(), c, m, w, call)
	var receipt toolReceipt
	if err != nil || json.Unmarshal([]byte(result), &receipt) != nil || receipt.ID == "" {
		t.Fatal(result, err)
	}
	for _, request := range []ToolCall{call, toolCall("read_tool_result", map[string]any{"id": receipt.ID})} {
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
	index, err := box.Execute(t.Context(), c, m, w, toolCall("read_tool_result", map[string]any{}))
	if err != nil || strings.Contains(index, encoded) {
		t.Fatal("索引混入二进制", err)
	}
}
