package dropby

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func browserRef(t *testing.T, snapshot, label string) string {
	t.Helper()
	match := regexp.MustCompile(regexp.QuoteMeta(label) + ` \[ref=(\w+)\]`).FindStringSubmatch(snapshot)
	if match == nil {
		t.Fatalf("找不到 %s %s", label, snapshot)
	}
	return match[1]
}

// 模拟视频页复用两个评论节点。行数相同，只有第一条的文字和链接改变。
// 检查下一轮实际交付，随后把只返回差异的这次观察继续用作比较基准。
func TestBrowserObservationDelivery(t *testing.T) {
	cfg := testConfig()
	cfg.Browser, _ = browserHost(t)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<title>视频</title><aside>旁边的推荐</aside>
		<section aria-label="评论"><p><a href="/c71">画质好</a></p><p><a href="/c72">内容不变</a></p></section>
		<button onclick="let a=document.querySelector('a'); a.href='/c73'; a.textContent='多试几次成本高'">下一页</button>`)
	}))
	defer site.Close()
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "chat")
	var turn int
	var region, button, first, diff string
	model := modelFunc(func(_ context.Context, msgs []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		turn++
		call := func(name string, args any) (ChatMessage, error) {
			return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{toolCall(name, args)}}, nil
		}
		if turn == 1 {
			return call("browser", map[string]string{"action": "goto", "url": site.URL})
		}
		var rec toolReceipt
		if err := json.Unmarshal([]byte(msgs[len(msgs)-1].Content), &rec); err != nil || rec.Status != "succeeded" {
			t.Fatal(turn, err, msgs[len(msgs)-1].Content)
		}
		body := string(rec.Result)
		switch turn {
		case 2:
			var page struct{ Snapshot string }
			if err := json.Unmarshal(rec.Result, &page); err != nil {
				t.Fatal(err)
			}
			region = browserRef(t, page.Snapshot, `region "评论"`)
			button = browserRef(t, page.Snapshot, `button "下一页"`)
			return call("browser", map[string]string{"action": "observe", "ref": region, "view": "text,links"})
		case 3:
			if strings.Contains(body, "旁边的推荐") || strings.Contains(body, "[ref=") || !strings.Contains(body, "内容不变") || !strings.Contains(body, site.URL+"/c71") {
				t.Fatal(body)
			}
			first = rec.ID
			return call("browser", map[string]any{"action": "click", "ref": button, "snapshot": false})
		case 4:
			return call("browser", map[string]string{"action": "observe", "ref": region, "view": "text,links", "compare_to": first})
		case 5:
			if !strings.Contains(body, "/c73") || !strings.Contains(body, "/c71") || !strings.Contains(body, "多试几次成本高") || strings.Contains(body, "内容不变") || !strings.Contains(body, "archived_fields") {
				t.Fatal(body)
			}
			diff = rec.ID
			return call("browser", map[string]string{"action": "observe", "ref": region, "view": "text", "compare_to": diff, "report": "both"})
		case 6:
			if !strings.Contains(body, "内容不变") || !strings.Contains(body, `"appeared":[]`) || strings.Contains(body, "comparison_error") {
				t.Fatal(body)
			}
			return call("browser", map[string]string{"action": "observe", "view": "text", "compare_to": first})
		case 7:
			if !strings.Contains(body, "comparison_error") || strings.Contains(body, "旁边的推荐") {
				t.Fatal(body)
			}
			return call("read_tool_result", map[string]string{"id": diff, "result_path": "/archive/links/1/text"})
		default:
			if !strings.Contains(body, "内容不变") || strings.Contains(body, "多试几次成本高") {
				t.Fatal(body)
			}
			return jsonReply(Outcome{}), nil
		}
	})
	e := NewEngine(s, model, cfg)
	defer e.Tools.Close()
	if _, err := e.actLocked(t.Context(), c, m, w, "查看视频评论"); err != nil || turn != 8 {
		t.Fatal(turn, err)
	}
}
