package market

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

// 测试只接管网络往返。URL、查询条件、上下文、原始回执和分页都走正常实现。
type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func localClient(t *testing.T, wantURL string, status int, body string) *http.Client {
	t.Helper()
	return &http.Client{Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || req.URL.String() != wantURL || req.Header.Get("Accept") != "application/json" {
			t.Fatalf("请求 %s %s，预期 GET %s", req.Method, req.URL, wantURL)
		}
		return &http.Response{StatusCode: status, Status: fmt.Sprintf("%d %s", status, http.StatusText(status)),
			Header: http.Header{"X-Future": {"metadata"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
}

func TestSourcePagination(t *testing.T) {
	cases := []struct {
		q                            Query
		url, body, id, name, version string
		offset                       int
		more                         bool
	}{
		// skills.sh 只接受前 N 项，取足此前的偏移、请求窗口和判断下一页的一项。
		{Query{Source: "skills.sh", Query: "react tools", Limit: 1, Offset: 1, Params: map[string]string{"owner": "team"}},
			"https://skills.sh/api/search?limit=3&owner=team&q=react+tools",
			`{"skills":[{"id":"skip"},{"source":"team/repo","skillId":"my-slug","name":"shown-name","installs":80},{"id":"next"}]}`, "team/repo/my-slug", "shown-name", "", 2, true},
		// GitHub 改变页长后，准确从位置 4 衔接，不重发本页第一条。
		{Query{Source: "github", Query: "agent in:name", Limit: 3, Offset: 4, Params: map[string]string{"sort": "stars"}},
			"https://api.github.com/search/repositories?page=2&per_page=3&q=agent+in%3Aname&sort=stars",
			`{"total_count":9,"incomplete_results":true,"items":[{"full_name":"skip"},{"name":"a","full_name":"org/a","html_url":"https://github.com/org/a","stargazers_count":90},{"full_name":"org/b"}]}`, "org/a", "a", "", 6, true},
		{Query{Source: "npm", Query: "@org/example", Limit: 250, Offset: 300, Params: map[string]string{"quality": "0.1"}},
			"https://registry.npmjs.org/-/v1/search?from=300&quality=0.1&size=250&text=%40org%2Fexample",
			`{"total":301,"objects":[{"package":{"name":"@org/example","version":"7","links":{"npm":"https://www.npmjs.com/package/@org/example"}}}]}`, "@org/example", "@org/example", "7", 301, false},
		{Query{Source: "pypi", Query: "httpx"}, "https://pypi.org/pypi/httpx/json",
			`{"info":{"name":"httpx","version":"1.2","summary":"client","project_url":"https://pypi.org/project/httpx/"}}`, "httpx", "httpx", "1.2", 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.q.Source, func(t *testing.T) {
			r, err := search(t.Context(), localClient(t, tc.url, 200, tc.body), tc.q)
			if err != nil || len(r.Items) == 0 || string(r.Raw) != tc.body || r.Headers.Get("X-Future") != "metadata" || r.NextOffset != tc.offset || r.HasMore != tc.more || r.RequestURL != tc.url {
				t.Fatalf("回执不完整 %+v %v", r, err)
			}
			it := r.Items[0]
			if it.Source != tc.q.Source || it.ID != tc.id || it.Name != tc.name || it.Version != tc.version || it.URL == "" {
				t.Fatalf("展示信息有误 %+v", it)
			}
			if tc.q.Source == "github" && (r.Warning == "" || it.Stars != 90) {
				t.Fatalf("未保留 GitHub 搜索不完整提示或 stars %+v", r)
			}
		})
	}
}

func TestMCPRegistry(t *testing.T) {
	// 下一页必须保持过滤条件，原样传回游标。软件包和远端服务分开展示，
	// 包中尚未认识的字段、大数和文档尾部亦可直接回读。
	q := Query{Source: "mcp", Query: "filesystem", Limit: 2, Cursor: "a/b+c?=", Params: map[string]string{"version": "1.0"}}
	url := "https://registry.modelcontextprotocol.io/v0.1/servers?cursor=a%2Fb%2Bc%3F%3D&limit=2&search=filesystem&version=1.0"
	pkg := `{"transport":{"type":"stdio"},"index":9007199254740993,"future":"` + strings.Repeat("原始说明", 10000) + `尾部"}`
	body := `{"servers":[{"server":{"name":"example.com/test","version":"1.0","packages":[` + pkg + `]},"_meta":{"io.modelcontextprotocol.registry/official":{"status":"deprecated"}}},{"server":{"name":"example.com/remote","version":"1.0","remotes":[{"type":"streamable-http","url":"https://example.com/mcp"}]}}],"metadata":{"nextCursor":"next/+"}}`
	r, err := search(t.Context(), localClient(t, url, 200, body), q)
	if err != nil || !r.HasMore || r.NextCursor != "next/+" || r.NextOffset != 0 || string(r.Raw) != body || len(r.Items) != 2 {
		t.Fatalf("分页失败 %v %q", err, r.NextCursor)
	}
	s := r.Items[0]
	if s.Status != "deprecated" || len(s.Packages) != 1 || string(s.Packages[0]) != pkg || len(r.Items[1].Remotes) != 1 || !strings.Contains(s.URL, "example.com%2Ftest/versions/1.0") {
		t.Fatalf("服务详情缺失 %q", s.URL)
	}
}

func TestMarketErrorsAndEmpty(t *testing.T) {
	q := Query{Source: "mcp", Query: "missing"}
	url := "https://registry.modelcontextprotocol.io/v0.1/servers?limit=10&search=missing&version=latest"
	for _, tc := range []struct {
		status int
		body   string
		failed bool
	}{
		{200, `{"servers":[]}`, false},
		{200, `{"servers":null}`, true},
		{200, `{"servers":[{"server":{}}]}`, true},
		{429, `{"message":"rate limited","x":9007199254740993}`, true},
		{502, "upstream unavailable", true},
		{200, "broken", true},
	} {
		r, err := search(t.Context(), localClient(t, url, tc.status, tc.body), q)
		if (err != nil) != tc.failed || len(r.Items) != 0 || r.Status != tc.status || !json.Valid(r.Raw) || !strings.Contains(string(r.Raw), tc.body) {
			t.Fatalf("异常请求与空结果未区分 %+v %v", r, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client := &http.Client{Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
		cancel()
		return nil, req.Context().Err()
	})}
	if _, err := search(ctx, client, q); !errors.Is(err, context.Canceled) {
		t.Fatalf("取消错误丢失 %v", err)
	}
}

func TestMarketParameters(t *testing.T) {
	// 不把超出官方分页范围的显式值悄悄缩短，也不忽略冲突参数。
	for _, q := range []Query{
		{Source: "unknown", Limit: 1},
		{Source: "skills.sh", Limit: 1, Offset: -1},
		{Source: "github", Limit: 101},
		{Source: "github", Limit: 1, Offset: 1000},
		{Source: "github", Limit: 1, Params: map[string]string{"q": "other"}},
		{Source: "npm", Limit: 251},
		{Source: "npm", Limit: 1, Cursor: "opaque"},
		{Source: "mcp", Limit: 1, Offset: 2},
		{Source: "pypi", Limit: 1, Offset: 1},
	} {
		if _, err := q.endpoint(); err == nil {
			t.Errorf("意外接受 %+v", q)
		}
	}
}
