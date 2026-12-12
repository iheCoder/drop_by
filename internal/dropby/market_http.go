package dropby

import (
	"net/http"
	"strconv"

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
	result, err := market.Search(r.Context(), q)
	if err != nil {
		respond(w, 502, map[string]string{"error": err.Error()})
		return
	}
	result.Raw = nil
	result.Headers = nil
	respond(w, 200, result)
}
