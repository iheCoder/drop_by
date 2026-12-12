package web

import (
	"encoding/json"
	"fmt"
	"strings"

	"drop_by/internal/dropby/model"
	"drop_by/internal/dropby/tools"
)

func Search() model.ToolDefinition {
	return tools.Define("search", "搜索公开网页，返回标题、链接和摘要。", map[string]any{"query": tools.Text("1 到 128 个 Unicode 字符；支持 site:、-site:、lang:、after:、before: 等搜索语法"), "count": map[string]any{"type": "integer", "minimum": 1, "maximum": 50, "description": "结果数量，省略默认 8"}, "need_content": map[string]any{"type": "boolean", "description": "是否获取正文，默认 false"}, "ori_question": map[string]any{"type": []string{"string", "null"}, "description": "原始问题，最多 128 字符"}, "localization": tools.Text("本地化搜索使用的 IP 地址"),
		"refresh": map[string]any{"type": "boolean", "description": "重新获取，跳过已有缓存；默认 false"},
	}, "query")
}

func ReadPage() model.ToolDefinition {
	return tools.Define("read_page", "读取公开网页，返回正文或本次读取结果。", map[string]any{"url": tools.Text("公开 HTTP(S) 地址"),
		"refresh": map[string]any{"type": "boolean", "description": "重新获取，跳过已有缓存；默认 false"},
	}, "url")
}

// Refresh 只控制本地缓存。向供应商转发其余原生字段，不重建只含已知字段的请求。
type Request struct {
	Path    string
	Body    map[string]any
	URL     string
	Refresh bool
}

func Prepare(name, raw string) (Request, error) {
	// 联网前保留查询和地址的类型检查。其余字段从原始对象传递，
	// 不把供应商的扩展参数限制在本地结构中。
	var local struct {
		Query   string
		URL     string
		Refresh bool
	}
	if err := json.Unmarshal([]byte(raw), &local); err != nil {
		return Request{}, fmt.Errorf("工具参数格式不正确")
	}
	req := Request{Path: "fetch", URL: local.URL, Refresh: local.Refresh}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&req.Body); err != nil || req.Body == nil {
		return Request{}, fmt.Errorf("工具参数格式不正确")
	}
	delete(req.Body, "refresh")
	if name == "search" {
		req.Path = "search"
		if _, ok := req.Body["count"]; !ok {
			req.Body["count"] = 8
		}
		if _, ok := req.Body["need_content"]; !ok {
			req.Body["need_content"] = false
		}
	}
	return req, nil
}
