package openai

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"drop_by/internal/dropby/model"
)

// 走与普通生成、WebSocket 和计数相同的请求构造。初始声明、后加入的能力
// 以及同名新参数须在原来的位置重现，连重启后的本地 JSON 回放也应相同。
func TestToolChangesKeepPrefixAndReplayPosition(t *testing.T) {
	client := &Client{Model: "gpt-6.1-terra", ToolDiscovery: true}
	base := model.ToolDefinition{Function: model.ToolFunction{Name: "baseline", Parameters: map[string]any{"type": "object"}}}
	schema := map[string]any{"type": "object", "required": []string{"old_id"}}
	added := model.ToolDefinition{Function: model.ToolFunction{Name: "new_ability", Parameters: schema}}
	history := []model.ChatMessage{{Role: "user", Content: "first question"}}
	type inputItem struct {
		Type  string
		Tools []json.RawMessage
	}
	type request struct {
		Tools json.RawMessage
		Input []inputItem
	}
	build := func(defs ...model.ToolDefinition) request {
		t.Helper()
		var err error
		history, err = client.PrepareToolHistory(history, defs)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := client.Build(history, -1, defs, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		var req request
		if err = json.Unmarshal(raw, &req); err != nil {
			t.Fatal(err)
		}
		return req
	}
	initial := build(base)
	history = append(history, model.ChatMessage{Role: "user", Content: "second question"})
	second := build(base, added)
	if !bytes.Equal(initial.Tools, second.Tools) || len(second.Input) != 3 || second.Input[2].Type != "additional_tools" ||
		!bytes.Contains(second.Input[2].Tools[0], []byte("old_id")) {
		t.Fatalf("新能力没有只追加在原输入之后: %+v", second)
	}
	// 原地更新调用方持有的 map。之前发送的声明必须仍用旧参数。
	schema["required"] = []string{"new_id"}
	history = append(history, model.ChatMessage{Role: "user", Content: "third question"})
	third := build(base, added)
	if !bytes.Equal(initial.Tools, third.Tools) || len(third.Input) != 5 ||
		!bytes.Contains(third.Input[2].Tools[0], []byte("old_id")) || !bytes.Contains(third.Input[4].Tools[0], []byte("new_id")) {
		t.Fatalf("同名声明没有保存两个版本的位置: %+v", third)
	}
	saved, err := json.Marshal(history)
	if err != nil || json.Unmarshal(saved, &history) != nil {
		t.Fatal("断点无法回读", err)
	}
	before := len(history)
	replayed := build(base, added)
	replayJSON, _ := json.Marshal(replayed)
	originalJSON, _ := json.Marshal(third)
	if len(history) != before || !bytes.Equal(replayJSON, originalJSON) {
		t.Fatal("重启重复展开或改变了实际请求")
	}
	withdrawn := build(base)
	regranted := build(base, added)
	if len(withdrawn.Input) != 3 || len(regranted.Input) != 4 || regranted.Input[3].Type != "additional_tools" {
		t.Fatal("已撤回的能力仍在旧位置暴露", withdrawn.Input, regranted.Input)
	}
}

// 暂停研究后，旧的托管搜索结果里可能同时有“取消”和现已停用的“预约”。
// 仅在新请求中筛选可见定义，历史调用、绑定的回执和服务商扩展须原样可回读。
func TestReplayedDiscoveryHonorsCurrentTools(t *testing.T) {
	client := &Client{Model: "gpt-6.1-terra", ToolDiscovery: true}
	raw := json.RawMessage(`{"type":"tool_search_output","id":"ts1","execution":"server","provider_extra":{"v":1},"tools":[{"type":"namespace","name":"future_work","group_extra":true,"tools":[{"type":"function","name":"cancel_work","extra":"preserve"},{"type":"function","name":"schedule_followup"},{"type":"provider_metadata","name":{"v":1},"tools":{"native":true}}]}]}`)
	search := json.RawMessage(`{"type":"tool_search_call","execution":"server","arguments":{"paths":["future_work"]},"tools":{"trace":"hosted"}}`)
	items := []json.RawMessage{
		search, raw,
		json.RawMessage(`{"type":"function_call","call_id":"c1","namespace":"future_work","name":"cancel_work","arguments":"{\"id\":\"later\"}"}`),
		json.RawMessage(`{"type":"message","content":[{"type":"output_text","text":"取消这次安排"}]}`),
	}
	response, err := client.decodeResponse(responseEnvelope{Output: items})
	if err != nil || response.DecodeError != nil || !slices.Equal(response.Message.LoadedTools, []string{"cancel_work", "schedule_followup"}) || len(response.Message.ToolCalls) != 1 {
		t.Fatal("搜索和实际调用没有分清", response, err)
	}
	call := response.Message.ToolCalls[0]
	if call.ID != "c1" || call.Function.Name != "cancel_work" || call.Function.Arguments != `{"id":"later"}` || response.Message.Content != "取消这次安排" {
		t.Fatal("同一回复里的函数参数或消息丢失", response.Message)
	}
	history := []model.ChatMessage{response.Message, {Role: "tool", ToolCallID: "c1", Content: "mock-receipt"}}
	defs := []model.ToolDefinition{{Function: model.ToolFunction{Name: "cancel_work"}, Discovery: &model.ToolGroup{Name: "future_work", Description: "取消安排"}}}
	check := func() string {
		t.Helper()
		wire, err := client.Build(history, -1, defs, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		return string(wire)
	}
	wire := check()
	for _, wanted := range []string{string(search), "provider_extra", "group_extra", "preserve", `"tools":{"native":true}`, "mock-receipt", `"call_id":"c1"`} {
		if !strings.Contains(wire, wanted) {
			t.Fatal("回放丢失原生扩展或调用事实", wanted)
		}
	}
	if strings.Contains(wire, "schedule_followup") || !bytes.Equal(history[0].ResponseItems[1], raw) || !bytes.Contains(raw, []byte("schedule_followup")) {
		t.Fatal("停用工具仍可发现，或原始搜索记录已被改写")
	}
	client.ToolDiscovery = false
	wire = check()
	if strings.Contains(wire, "tool_search") || strings.Contains(wire, `"namespace"`) || !strings.Contains(wire, "mock-receipt") {
		t.Fatal("关闭原生发现后未按普通函数协议续接", wire)
	}
}

// 对象参数可以出现在托管搜索里。若真正要执行的函数也返回对象，仍应报告解析失败，
// 保留已经产生的用量，避免把同一回复的一部分误交给本地执行。
func TestFunctionCallWithNonStringArgumentsFails(t *testing.T) {
	client := &Client{}
	response, err := client.decodeResponse(responseEnvelope{
		Output: []json.RawMessage{
			json.RawMessage(`{"type":"function_call","name":"send_message","call_id":"valid","arguments":"{}"}`),
			json.RawMessage(`{"type":"function_call","name":"chat_card","call_id":"invalid","arguments":{"option":1}}`),
		},
		Usage: json.RawMessage(`{"input_tokens":100,"output_tokens":20}`),
	})
	if err != nil || response.DecodeError == nil || !strings.Contains(response.DecodeError.Error(), "arguments") || len(response.Message.ToolCalls) != 0 {
		t.Fatal("错误的函数调用应阻止这批工具执行", response, err)
	}
	if !response.HasUsage || response.Usage.InputTokens != 100 || response.Usage.OutputTokens != 20 {
		t.Fatal("解析错误丢失了模型返回的用量", response.Usage)
	}
}

// 两个延迟函数一起升级，只有已经展开的那个需要现在看到新参数。其他函数
// 仍通过托管目录发现；暂停再开放时，也不可靠早先的搜索结果跳过新授予。
func TestChangedDeferredSchemaOnlyReopensDiscoveredFunction(t *testing.T) {
	client := &Client{Model: "gpt-6.1-terra", ToolDiscovery: true}
	group := &model.ToolGroup{Name: "forms", Description: "表单"}
	defs := []model.ToolDefinition{
		{Function: model.ToolFunction{Name: "card", Description: "old card"}, Discovery: group},
		{Function: model.ToolFunction{Name: "poll", Description: "old poll"}, Discovery: group},
	}
	history, err := client.PrepareToolHistory(nil, defs)
	if err != nil {
		t.Fatal(err)
	}
	result, err := client.decodeResponse(responseEnvelope{Output: []json.RawMessage{json.RawMessage(`{"type":"tool_search_output","tools":[{"type":"namespace","name":"forms","tools":[{"type":"function","name":"card","description":"old card"}]}]}`)}})
	if err != nil || result.DecodeError != nil {
		t.Fatal(err, result.DecodeError)
	}
	history = append(history, result.Message)
	defs[0].Function.Description = "new card"
	defs[1].Function.Description = "new poll"
	build := func(allowed []model.ToolDefinition) string {
		t.Helper()
		var err error
		history, err = client.PrepareToolHistory(history, allowed)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := client.Build(history, -1, allowed, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		var req struct{ Input json.RawMessage }
		if err = json.Unmarshal(raw, &req); err != nil {
			t.Fatal(err)
		}
		return string(req.Input)
	}
	input := build(defs)
	if strings.Count(input, "additional_tools") != 1 || !strings.Contains(input, "old card") ||
		!strings.Contains(input, "new card") || strings.Contains(input, "new poll") || input != build(defs) {
		t.Fatal("已发现函数未按位置升级，或未使用的能力被提前展开", input)
	}
	if withdrawn := build(nil); strings.Contains(withdrawn, "old card") || strings.Contains(withdrawn, "additional_tools") {
		t.Fatal("工具全撤回后旧发现仍可调用", withdrawn)
	}
	if regranted := build(defs); strings.Contains(regranted, "old card") || strings.Contains(regranted, "additional_tools") {
		t.Fatal("重新开放的目录复活了旧声明", regranted)
	}
}
