package web

import (
	"encoding/json"
	"fmt"
	"strings"

	"drop_by/internal/dropby/model"
	"drop_by/internal/dropby/tools"
)

// 老成员可能只开通搜索或读页。声明和实际执行共用原来的操作范围。
func Definition(provider string, search, fetch bool) model.ToolDefinition {
	fields := map[string]any{"refresh": map[string]any{"type": "boolean", "description": "重新获取，跳过已有缓存"}}
	var modes []string
	if search && provider == "openai" {
		modes = append(modes, "query 通过 OpenAI 搜索公开网页，可指定域名、位置、联网方式及结果类型。返回检索结果和来源，摘要不等于网页全文")
		addOpenAIFields(fields)
	} else if search {
		modes = append(modes, "query 搜索公开网页，可用 need_content 同时获取正文")
		for key, v := range map[string]any{"query": tools.Text("1 到 128 个 Unicode 字符；支持 site:、-site:、lang:、after:、before: 等搜索语法"), "count": map[string]any{"type": "integer", "minimum": 1, "maximum": 50, "description": "结果数量，省略默认 8"}, "need_content": map[string]any{"type": "boolean", "description": "是否获取正文，默认 false"}, "ori_question": map[string]any{"type": []string{"string", "null"}, "description": "原始问题，最多 128 字符"}, "localization": tools.Text("本地化搜索使用的 IP 地址")} {
			fields[key] = v
		}
	}
	if fetch {
		modes = append(modes, "url 直接阅读网页正文，urls 按顺序读取多个网页")
		fields["url"] = tools.Text("公开 HTTP(S) 地址")
		fields["urls"] = map[string]any{"type": "array", "items": map[string]string{"type": "string"}}
	}
	return tools.Define("web", strings.Join(modes, "。")+"。每次选择一种输入。", fields)
}

// Refresh 只控制本地缓存。向供应商转发其余原生字段，不重建只含已知字段的请求。
type Request struct {
	Path    string
	Body    map[string]any
	URL     string
	Refresh bool
}

func Prepare(raw string, provider string, search, fetch bool) (Request, []string, error) {
	// 联网前保留查询和地址的类型检查。其余字段从原始对象传递，
	// 不把供应商的扩展参数限制在本地结构中。
	var local struct {
		Query   string
		URLs    []string
		URL     string
		Refresh bool
	}
	if err := json.Unmarshal([]byte(raw), &local); err != nil {
		return Request{}, nil, fmt.Errorf("工具参数格式不正确")
	}
	req := Request{Path: "fetch", URL: local.URL, Refresh: local.Refresh}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&req.Body); err != nil || req.Body == nil {
		return Request{}, nil, fmt.Errorf("工具参数格式不正确")
	}
	delete(req.Body, "refresh")
	_, q := req.Body["query"]
	_, u := req.Body["url"]
	_, batch := req.Body["urls"]
	if (q && (u || batch)) || (u && batch) || (!q && !u && !batch) || (batch && len(local.URLs) == 0) {
		return Request{}, nil, fmt.Errorf("请提供 query、url 或非空 urls 中的一项")
	}
	if (q && !search) || (!q && !fetch) {
		return Request{}, nil, fmt.Errorf("当前成员没有该网页操作权限")
	}
	delete(req.Body, "urls")
	if !q && provider == "openai" {
		// 搜索和读页可能走不同账户。OpenAI 的搜索位置等参数不能交给 DeepSeek。
		for _, key := range []string{"external_web_access", "filters", "search_context_size", "return_token_budget", "search_content_types", "image_settings", "user_location", "max_tool_calls"} {
			if _, found := req.Body[key]; found {
				return Request{}, nil, fmt.Errorf("网页读取不使用 OpenAI 搜索参数 %s", key)
			}
		}
	}
	if q {
		req.Path = "search"
		if provider == "openai" {
			// DeepSeek 的默认值不能随切换带到 OpenAI。保留原请求，
			// 让接入层用实际发出的模型、工具和参数构成缓存键。
			return req, nil, nil
		}
		if _, ok := req.Body["count"]; !ok {
			req.Body["count"] = 8
		}
		if _, ok := req.Body["need_content"]; !ok {
			req.Body["need_content"] = false
		}
	}
	return req, local.URLs, nil
}
