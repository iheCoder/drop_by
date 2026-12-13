package openai

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"

	"drop_by/internal/dropby/model"
	"drop_by/internal/dropby/upstream"
)

const Protocol = "openai_responses"

// Client 绑定到场景选中的接入点。原生参数只在本包解释。
type Client struct {
	HTTP                             *http.Client
	Provider, BaseURL, APIKey, Model string
	Options                          map[string]any
	Price                            Price
	MaxOutputTokens                  int
	CacheBreakpoints                 bool
	AllowLegacyHistory               bool
	ToolDiscovery                    bool
	WebSearch                        map[string]any // nil 表示本次请求不挂托管搜索。
	cache                            *cacheRequest
}

// 高推理工具链需携带供应商返回的推理项目，不能只把工具结果拼成聊天文本。
// store=false + 加密推理项目让服务不依赖供应商保存会话；原始推理不显示给用户。
func (m *Client) Build(messages []model.ChatMessage, cacheEnd int, defs []model.ToolDefinition, jsonOutput bool, schema *model.OutputSchema) ([]byte, error) {
	if !m.ToolDiscovery {
		defs = model.LocalTools(messages, defs)
	}
	messages = m.responsesHistory(messages, &cacheEnd)
	tools := m.layoutTools(messages, defs)
	input := []any{}
	shortEnd := -1
	for i, msg := range messages {
		if msg.IsToolDeclaration() {
			if additions := tools.additions[i]; len(additions) > 0 {
				input = append(input, map[string]any{"type": "additional_tools", "role": "developer", "tools": additions})
			}
			if len(msg.ResponseItems) == 0 {
				continue
			}
		}
		if len(msg.ResponseItems) > 0 {
			for _, item := range msg.ResponseItems {
				replay, err := tools.replayItem(item, m.ToolDiscovery, i)
				if err != nil {
					return nil, err
				}
				if replay != nil {
					input = append(input, replay)
				}
			}
			continue
		}
		if i == cacheEnd {
			shortEnd = len(input)
		}
		var content any = msg.Content
		if (msg.Role == "user" || msg.Role == "tool") && len(msg.Images) > 0 {
			parts := []map[string]any{{"type": "input_text", "text": msg.Content}}
			for _, im := range msg.Images {
				parts = append(parts, map[string]any{"type": "input_text", "text": im.Label},
					map[string]any{"type": "input_image", "image_url": "data:" + im.MIME + ";base64," + base64.StdEncoding.EncodeToString(im.Data)})
			}
			content = parts
		}
		if msg.Role == "tool" {
			input = append(input, map[string]any{"type": "function_call_output", "call_id": msg.ToolCallID, "output": content})
			continue
		}
		input = append(input, map[string]any{"role": msg.Role, "content": content})
	}
	// 复制要组合的映射，避免并发调用改动启动时加载的原生参数。
	body := map[string]any{"model": m.Model, "max_output_tokens": m.MaxOutputTokens, "store": false, "include": []any{"reasoning.encrypted_content"}}
	maps.Copy(body, m.Options)
	if include, ok := m.Options["include"].([]any); ok && !slices.Contains(include, "reasoning.encrypted_content") {
		body["include"] = append(slices.Clone(include), "reasoning.encrypted_content")
	}
	if m.WebSearch != nil {
		tools.top = append(tools.top, WebSearchTool(body, m.WebSearch))
	}
	if len(tools.top) > 0 {
		body["tools"] = tools.top
	}
	// Responses 明确拒绝 web_search 与 json_object 同用。挂原生搜索的
	// 行动仍由原有系统消息约定结束 JSON，保留场景里其余 text 设置。
	if jsonOutput && (m.WebSearch == nil || schema != nil) {
		format := map[string]any{"type": "json_object"}
		if schema != nil {
			format = map[string]any{"type": "json_schema", "name": schema.Name, "schema": schema.Schema, "strict": true}
		}
		text := map[string]any{"format": format}
		if native, ok := m.Options["text"].(map[string]any); ok {
			maps.Copy(text, native)
		}
		body["text"] = text
	}

	longEnd := -1
	if cache := m.cache; cache != nil {
		var err error
		longEnd, err = cache.longBoundary(body, input, shortEnd)
		if err != nil {
			return nil, err
		}
		if cache.next.source == m.Source() && cache.next.responseID != "" {
			options := map[string]any{"comparison_response_id": cache.next.responseID}
			if native, ok := m.Options["prompt_cache_options"].(map[string]any); ok {
				maps.Copy(options, native)
			}
			body["prompt_cache_options"] = options
		}
	}
	// 默认缓存仍可覆盖同一轮续接。长线与短线重合时，一个 12 小时标记即可。
	if m.CacheBreakpoints && shortEnd >= 0 && shortEnd != longEnd {
		markResponseCache(input[shortEnd], "")
	}
	if longEnd >= 0 {
		markResponseCache(input[longEnd], "12h")
	}
	body["input"] = input
	return json.Marshal(body)
}

func markResponseCache(raw any, ttl string) {
	item := raw.(map[string]any)
	field := "content"
	if item["type"] == "function_call_output" {
		field = "output"
	}
	marker := map[string]string{"mode": "explicit"}
	if ttl != "" {
		marker["ttl"] = ttl
	}
	if parts, ok := item[field].([]map[string]any); ok {
		parts[0]["prompt_cache_breakpoint"] = marker
		return
	}
	item[field] = []map[string]any{{"type": "input_text", "text": item[field], "prompt_cache_breakpoint": marker}}
}
func (m *Client) Generate(ctx context.Context, payload []byte) (model.Result, error) {
	var out responseEnvelope
	var raw string
	if err := upstream.PostJSON(ctx, m.HTTP, m.BaseURL+"/responses", m.APIKey, payload, &out, &raw); err != nil {
		result := model.Result{Raw: raw}
		m.applyEnvelopeUsage(&result, out, m.cache)
		return result, upstream.WithExecutionEvidence(err, len(out.Output) > 0)
	}
	result, err := m.decodeResponse(out)
	result.Raw = raw
	return result, err
}

type responseError struct{ Code, Type, Message string }

type responseEnvelope struct {
	Error             responseError     `json:"error"`
	ID                string            `json:"id"`
	Status            string            `json:"status"`
	Output            []json.RawMessage `json:"output"`
	Usage             json.RawMessage   `json:"usage"`
	CacheDiagnostic   json.RawMessage   `json:"prompt_cache_diagnostics"`
	IncompleteDetails struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
}

func (m *Client) decodeResponse(out responseEnvelope) (model.Result, error) {
	result := model.Result{ID: out.ID, CacheDiagnostic: out.CacheDiagnostic}
	m.applyEnvelopeUsage(&result, out, m.cache)
	if out.Status == "failed" {
		failure := upstream.Rejection(0, out.Error.Code, out.Error.Type, out.Error.Message, 0)
		return result, upstream.WithExecutionEvidence(failure, len(out.Output) > 0)
	}
	msg := model.ChatMessage{Role: "assistant", ResponseItems: out.Output, NativeSource: m.Source(), OutputTokens: result.Usage.OutputTokens}
	finalText, unphasedText := "", ""
	hasFinal := false
	for _, rawItem := range out.Output {
		// 不同项目里的同名字段可以有不同格式。例如托管搜索用对象表示 arguments，
		// 只有本地函数调用才需要把它读成字符串。其他原生项目仍在 ResponseItems 里完整回放。
		var header struct{ Type string }
		if err := json.Unmarshal(rawItem, &header); err != nil {
			result.DecodeError = fmt.Errorf("模型输出项目解析失败：%w", err)
			return result, nil
		}
		var err error
		switch header.Type {
		case "message":
			var item struct {
				Phase   string
				Content []struct{ Type, Text string }
			}
			if err = json.Unmarshal(rawItem, &item); err != nil {
				break
			}
			// 新模型可能同时返回 commentary 与 final_answer。中间说明不是
			// 业务 JSON，不能拼接成最终答案；原始项目仍完整保留用于下一轮续接。
			if item.Phase == "final_answer" {
				hasFinal = true
			}
			for _, part := range item.Content {
				if part.Type == "output_text" {
					if item.Phase == "final_answer" {
						finalText += part.Text
					} else if item.Phase == "" {
						unphasedText += part.Text
					}
				}
			}
		case "function_call":
			var item struct {
				CallID          string `json:"call_id"`
				Name, Arguments string
			}
			if err = json.Unmarshal(rawItem, &item); err != nil {
				break
			}
			call := model.ToolCall{ID: item.CallID, Type: "function"}
			call.Function.Name = item.Name
			call.NativeWebSearch = item.Name == "web" && m.WebSearch != nil
			call.Function.Arguments = item.Arguments
			msg.ToolCalls = append(msg.ToolCalls, call)
		case "tool_search_output":
			// 托管搜索已在服务端完成，不能交给本地执行。原始项目完整保存，
			// 另记实际展开的函数名，独立压缩或成员整理后据此恢复。
			var item struct{ Tools []json.RawMessage }
			if err = json.Unmarshal(rawItem, &item); err != nil {
				break
			}
			_, _, err = selectFunctions(item.Tools, "", func(_, name string) bool {
				if !slices.Contains(msg.LoadedTools, name) {
					msg.LoadedTools = append(msg.LoadedTools, name)
				}
				return true
			})
			if err != nil {
				result.DecodeError = err
				return result, nil
			}
		}
		if err != nil {
			result.DecodeError = fmt.Errorf("模型输出项目解析失败（%s）：%w", header.Type, err)
			return result, nil
		}
	}
	// 原生 function_call_output 必须带回真实的 call_id。整批核对后才交给业务，
	// 避免前一个动作已经发布、后一个才发现无法区分；原始回包和已产生的用量照常记录。
	if err := model.ValidateToolCallIDs(msg.ToolCalls); err != nil {
		result.DecodeError = err
		return result, nil
	}
	msg.Content = unphasedText
	if hasFinal {
		msg.Content = finalText
	}
	result.Message = msg
	result.Incomplete = out.Status == "incomplete"
	if result.Incomplete {
		result.IncompleteReason = out.IncompleteDetails.Reason
	}
	return result, nil
}

func (m *Client) applyEnvelopeUsage(result *model.Result, out responseEnvelope, cache *cacheRequest) {
	// 即使后续消息解析失败，已经执行过的网页动作也要保留。
	result.Message.ResponseItems = out.Output
	m.applyTokenUsage(result, out.Usage, cache)
	if !result.HasUsage {
		return
	}
	// 只按本次生成的新动作结算。压缩可能原样带回旧的搜索项，只计 token。
	calls, err := WebCalls(out.Output)
	if err != nil {
		result.CostError = err
		result.HasUsage = false
		return
	}
	for _, call := range calls {
		switch call.Action.Type {
		case "search":
			if call.Status != "completed" {
				result.CostError = fmt.Errorf("OpenAI 搜索状态为 %q，费用待核实", call.Status)
				break
			}
			result.Usage.WebSearchCalls++
			result.CostMicros += WebSearchMicros
		case "open_page", "find_in_page":
		default:
			result.CostError = fmt.Errorf("OpenAI 返回无法计价的搜索动作 %q", call.Action.Type)
		}
	}
	result.HasUsage = result.CostError == nil
}

func (m *Client) applyTokenUsage(result *model.Result, raw json.RawMessage, cache *cacheRequest) {
	var counts struct {
		Input  *int `json:"input_tokens"`
		Output *int `json:"output_tokens"`
	}
	var usage responseUsage
	if json.Unmarshal(raw, &counts) != nil || counts.Input == nil || counts.Output == nil || json.Unmarshal(raw, &usage) != nil {
		return
	}
	longCacheRequested := cache != nil && cache.longWrite
	m.Price.applyUsage(result, usage, longCacheRequested)
	result.HasUsage = result.CostError == nil
	if cache != nil {
		cache.writeDetails = usage.InputDetails.WriteDetails
	}
}
