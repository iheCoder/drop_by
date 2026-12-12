package browser

import "testing"

// 网页操作中断时，执行器可能只取得页面标题。顶层没有导航结果也应保留这份证据。
func TestActivityKeepsTitleWithoutURL(t *testing.T) {
	for _, tc := range []struct{ status, raw string }{
		{"failed", `{"browser":{"activity":{"title":"评论列表"},"execution":"unconfirmed"}}`},
		{"succeeded", `{"activity":{"title":"评论列表"},"execution":"completed"}`},
	} {
		step := Activity("id", "now", tc.status, []byte(`{"action":"click"}`), tc.raw)
		if step.Page != "评论列表" || step.URL != "" {
			t.Errorf("%s 丢失页面信息 %+v", tc.status, step)
		}
	}
}
