package openai

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
)

// https://developers.openai.com/api/docs/guides/tools-web-search
// 一个托管 search 动作可以包含多条查询。打开网页和页内查找是另两种
// 动作，不再各收一次搜索费。搜索内容 token 已随模型 usage 一起计价。
const WebSearchMicros int64 = 10_000

type WebCall struct {
	ID, Status string
	Action     struct {
		Type, Query, URL, Pattern string
		Queries                   []string
		Sources                   []json.RawMessage
	}
	Results []json.RawMessage
	Raw     json.RawMessage `json:"-"`
}

// 只解读与搜索相关的项，其他原生输出中可能也有不同类型的同名字段。
// 原件随回执保留，便于查看实际查询、来源和供应商新增的字段。
func WebCalls(items []json.RawMessage) ([]WebCall, error) {
	var calls []WebCall
	for _, raw := range items {
		if !bytes.Contains(raw, []byte(`"web_search_call"`)) {
			continue
		}
		var header struct{ Type string }
		if json.Unmarshal(raw, &header) != nil || header.Type != "web_search_call" {
			continue
		}
		call := WebCall{Raw: raw}
		if err := json.Unmarshal(raw, &call); err != nil {
			return nil, fmt.Errorf("OpenAI 网页搜索回执结构异常：%w", err)
		}
		calls = append(calls, call)
	}
	return calls, nil
}

// 不覆盖接入点原有的 include。网页来源和结果片段不是同一份数据，
// 前者也包含模型参考但未在回答中引用的地址。
func WebSearchTool(body, options map[string]any) map[string]any {
	include, _ := body["include"].([]any)
	include = slices.Clone(include)
	for _, key := range []string{"web_search_call.action.sources", "web_search_call.results"} {
		if !slices.Contains(include, any(key)) {
			include = append(include, key)
		}
	}
	body["include"] = include
	tool := map[string]any{"type": "web_search"}
	maps.Copy(tool, options)
	return tool
}

// WebReserve 只负责费用预留，不给模型注入额外的工具上限。
// 有 max_tool_calls 按请求值预留，否则按一次搜索估算，最终按实际动作结算。
func WebReserve(maxCalls any) (int64, error) {
	if maxCalls == nil {
		return WebSearchMicros, nil
	}
	var n int64
	if err := json.Unmarshal([]byte(asJSON(maxCalls)), &n); err != nil || n < 1 || n > math.MaxInt64/WebSearchMicros {
		return 0, fmt.Errorf("max_tool_calls 需要可计费的正整数")
	}
	return n * WebSearchMicros, nil
}
