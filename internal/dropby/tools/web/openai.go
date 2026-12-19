package web

import (
	"encoding/json"
	"fmt"
	"maps"

	"drop_by/internal/dropby/model/openai"
	"drop_by/internal/dropby/tools"
)

// 成员主动交给独立搜索模型的只有 query 和它选择的网页选项。
// count 和 need_content 是 DeepSeek 的能力，OpenAI 并不保证固定条数或完整正文。
func addOpenAIFields(fields map[string]any) {
	fields["query"] = tools.Text("交给 OpenAI 网页搜索的查询内容")
	fields["external_web_access"] = map[string]any{"type": "boolean", "description": "允许实时访问网络，false 只用索引和缓存"}
	fields["filters"] = map[string]any{"type": []string{"object", "null"}, "properties": map[string]any{
		"allowed_domains": map[string]any{"type": []string{"array", "null"}, "items": tools.Text("域名，不包含协议")},
	}}
	fields["search_context_size"] = map[string]any{"type": "string", "enum": []string{"low", "medium", "high"}}
	fields["return_token_budget"] = map[string]any{"type": "string", "enum": []string{"default", "unlimited"}}
	fields["search_content_types"] = map[string]any{"type": "array", "items": map[string]any{"type": "string", "enum": []string{"text", "image"}}}
	fields["image_settings"] = map[string]any{"type": "object", "properties": map[string]any{
		"caption":     map[string]any{"type": []string{"boolean", "null"}},
		"max_results": map[string]any{"type": []string{"integer", "null"}, "minimum": 1},
	}}
	location := map[string]any{"type": map[string]any{"type": "string", "enum": []string{"approximate"}}}
	for _, key := range []string{"country", "region", "city", "timezone"} {
		location[key] = map[string]any{"type": []string{"string", "null"}}
	}
	fields["user_location"] = map[string]any{"type": []string{"object", "null"}, "properties": location}
	fields["max_tool_calls"] = map[string]any{"type": "integer", "description": "本次独立搜索请求允许的托管工具调用次数"}
}

// 独立搜索只带一个托管工具。参数随每次请求复制，不能把某个成员的
// 域名、位置或联网方式写回配置，影响下次搜索或另一个房间的缓存。
func OpenAIRequest(input map[string]any, name string, options, defaults map[string]any) (map[string]any, error) {
	body := map[string]any{"model": name, "input": input["query"], "store": false, "tool_choice": "required"}
	maps.Copy(body, options)
	tool := openai.WebSearchTool(body, defaults)
	for key, value := range input {
		switch key {
		case "query":
		case "max_tool_calls":
			body[key] = value
		case "type", "count", "need_content", "ori_question", "localization":
			return nil, fmt.Errorf("OpenAI 网页搜索不支持参数 %s，请按当前 web 声明选择参数", key)
		default:
			tool[key] = value
		}
	}
	body["tools"] = []any{tool}
	return body, nil
}

// 搜索原件保存在工具记录，供 external_recall 完整回读。
// 常规工具回执只去掉重复的原包，搜索结果、查询和来源均直接交付。
func OpenAIReceipt(raw string) string {
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &fields) != nil || string(fields["provider"]) != `"openai"` || fields["response"] == nil {
		return raw
	}
	delete(fields, "response")
	fields["originals"], _ = json.Marshal("完整供应商响应已保存。用 external_recall 按此 ID 读取，path 填 /result/response。")
	b, _ := json.Marshal(fields)
	return string(b)
}

// 保留真实的查询与结果，不把另一个模型生成的概括充当网页正文。
// 部分接入点只返回 sources 或引用，仍然给成员可用的原始链接。
func OpenAIResults(items []json.RawMessage) (map[string]any, error) {
	calls, err := openai.WebCalls(items)
	if err != nil {
		return nil, err
	}
	var searched bool
	var actions, sources, citations []json.RawMessage
	results := []json.RawMessage{}
	for _, call := range calls {
		if call.Status != "completed" {
			return nil, fmt.Errorf("OpenAI 网页动作 %s 未完成，状态为 %q", call.Action.Type, call.Status)
		}
		searched = searched || call.Action.Type == "search"
		var action struct{ Action json.RawMessage }
		if err := json.Unmarshal(call.Raw, &action); err != nil {
			return nil, err
		}
		actions = append(actions, action.Action)
		results = append(results, call.Results...)
		sources = append(sources, call.Action.Sources...)
	}
	if !searched {
		return nil, fmt.Errorf("OpenAI 未返回已执行的网页搜索")
	}
	for _, item := range items {
		var message struct {
			Type    string
			Content []struct{ Annotations []json.RawMessage }
		}
		if json.Unmarshal(item, &message) != nil || message.Type != "message" {
			continue
		}
		for _, part := range message.Content {
			for _, ann := range part.Annotations {
				var ref struct{ Type, URL string }
				if json.Unmarshal(ann, &ref) == nil && ref.Type == "url_citation" && ref.URL != "" {
					citations = append(citations, ann)
				}
			}
		}
	}
	if len(results) == 0 {
		results = append(results, sources...)
		if len(results) == 0 {
			results = append(results, citations...)
		}
	}
	return map[string]any{"provider": "openai", "results": results, "actions": actions, "citations": citations}, nil
}
