// Package market 查询公开目录。一次只请求用户或成员指定的来源，不在这里下载或执行包。
package market

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Timeout *time.Duration `yaml:"timeout"`
}

// 每个目录请求独立计时，包含读取响应正文。显式 0 跟随工作或页面的取消。
func (c Config) WithTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	timeout := 10 * time.Second
	if c.Timeout != nil {
		timeout = *c.Timeout
	}
	if timeout == 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, timeout)
}

type Query struct {
	Timeout *int              `json:"timeout_seconds,omitempty"`
	Source  string            `json:"source"`
	Query   string            `json:"query"`
	Limit   int               `json:"limit,omitempty"`
	Offset  int               `json:"offset,omitempty"`
	Cursor  string            `json:"cursor,omitempty"`
	Params  map[string]string `json:"params,omitempty"`
}

type Item struct {
	Source      string            `json:"source"`
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Description string            `json:"description"`
	URL         string            `json:"url"`
	Version     string            `json:"version,omitempty"`
	Installs    int64             `json:"installs,omitempty"`
	Stars       int64             `json:"stars,omitempty"`
	Status      string            `json:"status,omitempty"`
	Packages    []json.RawMessage `json:"packages,omitempty"`
	Remotes     []json.RawMessage `json:"remotes,omitempty"`
}

type Result struct {
	Error      string          `json:"error,omitempty"`
	Source     string          `json:"source"`
	Query      string          `json:"query"`
	RequestURL string          `json:"request_url,omitempty"`
	Status     int             `json:"status,omitempty"`
	Headers    http.Header     `json:"headers,omitempty"`
	Raw        json.RawMessage `json:"raw,omitempty"`
	Items      []Item          `json:"items"`
	NextOffset int             `json:"next_offset,omitempty"`
	NextCursor string          `json:"next_cursor,omitempty"`
	HasMore    bool            `json:"has_more"`
	Warning    string          `json:"warning,omitempty"`
}

// Search 返回展示条目及未裁剪的响应。调用失败时也交付已收到的原件，
// 让上层可以区分无匹配、限流、服务异常与工作取消。
func (c Config) Search(ctx context.Context, q Query) (Result, error) {
	if q.Timeout != nil {
		if *q.Timeout < 0 || int64(*q.Timeout) > math.MaxInt64/int64(time.Second) {
			return Result{Source: q.Source, Query: q.Query}, fmt.Errorf("timeout_seconds 超出有效范围")
		}
		c.Timeout = new(time.Duration(*q.Timeout) * time.Second)
	}
	ctx, cancel := c.WithTimeout(ctx)
	defer cancel()
	return search(ctx, http.DefaultClient, q)
}

func search(ctx context.Context, client *http.Client, q Query) (Result, error) {
	r := Result{Source: q.Source, Query: q.Query, Items: []Item{}}
	if q.Limit == 0 {
		q.Limit = 10
	}
	endpoint, err := q.endpoint()
	if err != nil {
		return r, err
	}
	r.RequestURL = endpoint
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return r, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return r, fmt.Errorf("%s 查询失败：%w", q.Source, err)
	}
	defer resp.Body.Close()
	r.Status, r.Headers = resp.StatusCode, resp.Header
	body, err := io.ReadAll(resp.Body)
	valid := json.Valid(body)
	if valid {
		r.Raw = body
	} else {
		// 代理或上游可能返回 HTML 错误页，不能直接塞进 JSON 回执。
		r.Raw, _ = json.Marshal(string(body))
	}
	if err != nil {
		return r, fmt.Errorf("%s 读取响应失败：%w", q.Source, err)
	}
	if r.Status < 200 || r.Status >= 300 {
		return r, fmt.Errorf("%s 查询失败，HTTP %s", q.Source, resp.Status)
	}
	if !valid {
		return r, fmt.Errorf("%s 返回的内容不是有效 JSON", q.Source)
	}
	if err := r.parse(q); err != nil {
		r.Items = []Item{}
		return r, fmt.Errorf("%s 响应格式异常：%w", q.Source, err)
	}
	return r, nil
}

// 对应各自官方接口的分页方式。原生参数允许附加如 sort、version、quality，
// 不能无声覆盖已经用通用字段明确指定的查询条件或分页位置。
func (q Query) endpoint() (string, error) {
	if q.Limit < 1 || q.Offset < 0 || q.Offset > math.MaxInt-q.Limit {
		return "", fmt.Errorf("limit 需为正数，offset 需为非负数且分页位置必须有效")
	}
	if q.Cursor != "" && q.Source != "mcp" {
		return "", fmt.Errorf("cursor 用于 MCP Registry，其他来源使用 offset 翻页")
	}
	var base string
	params := url.Values{}
	switch q.Source {
	case "skills.sh":
		base = "https://skills.sh/api/search"
		// 接口只返回前 N 条，offset 和 page 均不生效。多取一项判断是否能继续。
		if q.Offset+q.Limit == math.MaxInt {
			return "", fmt.Errorf("skills.sh 分页位置超出整数范围")
		}
		params.Set("q", q.Query)
		params.Set("limit", strconv.Itoa(q.Offset+q.Limit+1))
	case "mcp":
		base = "https://registry.modelcontextprotocol.io/v0.1/servers"
		if q.Offset != 0 || q.Limit > 100 {
			return "", fmt.Errorf("MCP Registry 每页最多 100 条，翻页请使用 cursor")
		}
		params.Set("search", q.Query)
		params.Set("limit", strconv.Itoa(q.Limit))
		if q.Cursor != "" {
			params.Set("cursor", q.Cursor)
		}
		if _, set := q.Params["version"]; !set {
			params.Set("version", "latest")
		}
	case "github":
		base = "https://api.github.com/search/repositories"
		if q.Limit > 100 || q.Offset >= 1000 {
			return "", fmt.Errorf("GitHub 搜索每页最多 100 条，只允许访问前 1000 条")
		}
		params.Set("q", q.Query)
		params.Set("per_page", strconv.Itoa(q.Limit))
		params.Set("page", strconv.Itoa(q.Offset/q.Limit+1))
	case "npm":
		base = "https://registry.npmjs.org/-/v1/search"
		if q.Limit > 250 {
			return "", fmt.Errorf("npm 搜索每页最多 250 条")
		}
		params.Set("text", q.Query)
		params.Set("size", strconv.Itoa(q.Limit))
		params.Set("from", strconv.Itoa(q.Offset))
	case "pypi":
		if q.Offset != 0 || strings.TrimSpace(q.Query) == "" {
			return "", fmt.Errorf("PyPI 请提供完整的包名，精确查询不支持分页")
		}
		base = "https://pypi.org/pypi/" + url.PathEscape(q.Query) + "/json"
	default:
		return "", fmt.Errorf("source 请选择 skills.sh、mcp、github、npm 或 pypi")
	}
	for key, value := range q.Params {
		if params.Has(key) || q.Source == "mcp" && key == "cursor" || q.Source == "skills.sh" && (key == "offset" || key == "page") {
			return "", fmt.Errorf("原生参数 %q 与查询或分页字段冲突，请直接使用 query、limit、offset 或 cursor", key)
		}
		params.Set(key, value)
	}
	if len(params) == 0 {
		return base, nil
	}
	return base + "?" + params.Encode(), nil
}
