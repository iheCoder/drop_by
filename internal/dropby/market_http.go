package dropby

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"

	"golang.org/x/net/html"

	"drop_by/internal/dropby/tools/market"
)

// 个人中心只拿卡片与翻页位置，成员的原始调用则另存完整供应商响应。
func (a *API) market(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query()
	q := market.Query{Source: p.Get("source"), Query: p.Get("query"), Cursor: p.Get("cursor")}
	for k, v := range map[string]*int{"offset": &q.Offset, "limit": &q.Limit} {
		if p.Has(k) {
			n, err := strconv.Atoi(p.Get(k))
			if err != nil || n < 0 || k == "limit" && n == 0 {
				respond(w, 400, map[string]string{"error": "请核对分页参数 " + k})
				return
			}
			*v = n
		}
	}
	result, err := a.engine.Tools.Config.Capabilities.Market.Search(r.Context(), q)
	if err != nil {
		respond(w, 502, map[string]string{"error": err.Error()})
		return
	}
	result.Raw = nil
	result.Headers = nil
	respond(w, 200, result)
}

// skills.sh 的搜索通常只返回名称与安装量。页面需要预览时再向同一来源
// 请求可见条目的公开说明，不下载仓库，也不把网页作为 HTML 注入界面。
func (a *API) marketDescription(w http.ResponseWriter, r *http.Request) {
	link := market.SkillURL(r.URL.Query().Get("id"))
	if link == "" {
		respond(w, 400, map[string]string{"error": "缺少公开技能 ID"})
		return
	}
	ctx, cancel := a.engine.Tools.Config.Capabilities.Market.WithTimeout(r.Context())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", link, nil)
	if err != nil {
		a.fail(w, err)
		return
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		respond(w, 502, map[string]string{"error": err.Error()})
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		respond(w, 502, map[string]string{"error": resp.Status})
		return
	}
	description := skillDescription(resp.Body)
	if err := ctx.Err(); err != nil {
		respond(w, 502, map[string]string{"error": err.Error()})
		return
	}
	respond(w, 200, map[string]string{"description": description})
}

func skillDescription(body io.Reader) string {
	z := html.NewTokenizer(body)
	fallback := ""
	for {
		switch z.Next() {
		case html.ErrorToken:
			return fallback
		case html.SelfClosingTagToken, html.StartTagToken:
			tag := z.Token()
			if tag.Data != "script" && tag.Data != "meta" {
				continue
			}
			attrs := map[string]string{}
			for _, a := range tag.Attr {
				attrs[a.Key] = a.Val
			}
			if tag.Data == "meta" && attrs["name"] == "description" {
				fallback = attrs["content"]
			}
			if tag.Data == "script" && attrs["type"] == "application/ld+json" && z.Next() == html.TextToken {
				var item struct {
					Type        string `json:"@type"`
					Description string
				}
				if json.Unmarshal(z.Text(), &item) == nil && item.Type == "SoftwareApplication" && item.Description != "" {
					return item.Description
				}
			}
		}
	}
}
