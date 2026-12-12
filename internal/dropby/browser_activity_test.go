package dropby

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
)

// 一次自主浏览即使没发消息也要出现在本人私聊。列表省去大快照，详情按顺序展示每次操作。
func TestBrowserActivityFeed(t *testing.T) {
	s, group, m := fixture(t)
	room, err := s.CreateConversation("浏览记录", "direct", []string{m.ID}, 0)
	if err != nil {
		t.Fatal(err)
	}
	work := addWork(t, s, Conversation{}, m, "explore")
	engine := NewEngine(s, nil, testConfig())
	m.Tools = append(m.Tools, "browser")
	// 成员意图和网页实际状态可能相反。依次模拟点赞、取消、网站未反馈、操作超时。
	receipts := []string{
		`{"tab":"p1","title":"视频标题","url":"https://example.org/watch?v=1","snapshot":"仅在详情出现"}`,
		`{"activity":{"url":"https://example.org/watch?v=1","tab":"p1","title":"视频标题","target":{"author":"频道主人","name":"Like this video along with 24 other people","pressed":"false"},"after":{"pressed":"true"}}}`,
		`{"activity":{"url":"https://example.org/watch?v=1","title":"视频标题","target":{"name":"取消点赞","pressed":"true"},"after":{"pressed":"false"}}}`,
		`{"activity":{"url":"https://example.org/watch?v=1","title":"视频标题","target":{"name":"点赞","pressed":"false"},"after":{"pressed":"false"}}}`,
		`{"activity":{"url":"https://example.org/watch?v=2","title":"另一个视频","target":{"name":"点赞"}}}`,
	}
	engine.Tools.browser = func(_ context.Context, _ ToolRun) (json.RawMessage, error) {
		result := json.RawMessage(receipts[0])
		receipts = receipts[1:]
		if len(receipts) == 0 {
			return result, errors.New("操作超时")
		}
		return result, nil
	}
	for i := 0; i < 5; i++ {
		args := map[string]any{"action": "click", "ref": "e6", "description": "希望给视频点赞"}
		if i == 0 {
			args = map[string]any{"action": "goto", "url": "https://example.org/"}
		}
		if _, err := engine.Tools.Execute(t.Context(), Conversation{Kind: "personal"}, m, work, toolCall("browser", args)); err != nil {
			t.Fatal(err)
		}
	}
	h := NewHandler(engine)
	path := "/api/conversations/" + room.ID + "/activity"
	page := preferenceRequest(h, http.MethodGet, path, nil)
	var list struct{ Entries []activityEntry }
	if page.Code != 200 || json.Unmarshal(page.Body.Bytes(), &list) != nil || len(list.Entries) != 1 ||
		strings.Contains(page.Body.String(), "仅在详情出现") || !strings.Contains(page.Body.String(), "取消点赞") {
		t.Fatal(page.Body.String())
	}
	response := preferenceRequest(h, http.MethodGet, path+"/"+work.ID+"?member="+m.ID, nil)
	var d activityDetail
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &d) != nil || len(d.Browser) != 5 ||
		asJSON(d.Facts) != asJSON(list.Entries[0].Facts) || !strings.Contains(d.Tools[0].Result, "仅在详情出现") {
		t.Fatal(response.Body.String())
	}
	for i, label := range []string{"打开网页", "点赞", "取消点赞", "点击", "点击"} {
		if d.Browser[i].Label != label || d.Browser[i].ID != d.Tools[i].ID {
			t.Fatal(d.Browser)
		}
	}
	if d.Browser[1].Page != "频道主人 · 视频标题" || d.Browser[2].Description != "希望给视频点赞" ||
		d.Browser[3].Outcome != "未确认状态变化" || d.Browser[4].Status != "failed" || d.Browser[4].Page != "另一个视频" ||
		!strings.Contains(d.Tools[4].Result, "操作超时") {
		t.Fatal(d.Browser)
	}
	other := preferenceRequest(h, http.MethodGet, "/api/conversations/"+group.ID+"/activity/"+work.ID+"?member="+m.ID, nil)
	if other.Code != 404 {
		t.Fatal("群聊读到了个人浏览记录", other.Body.String())
	}
}

// 只有页面证据能改变操作的显示名称。工具的试运行、失去目标和普通开关不能记成点赞。
func TestBrowserActivityEvidence(t *testing.T) {
	for _, tc := range []struct{ scene, label, outcome string }{
		{`{"trial":true,"target":{"name":"点赞","pressed":"false"}}`, "检查可操作性", ""},
		{`{"target":{"name":"点赞","pressed":"false"}}`, "点击", "未确认状态变化"},
		{`{"target":{"name":"Dislike","pressed":"false"},"after":{"pressed":"true"}}`, "点击", "按钮已选中"},
		{`{"target":{"name":"发表评论"}}`, "点击", ""},
	} {
		step := browserActivity(ToolRun{
			Status: "succeeded", Arguments: json.RawMessage(`{"action":"click","description":"点赞成功"}`),
			Result: `{"activity":` + tc.scene + `}`,
		})
		if step.Label != tc.label || step.Outcome != tc.outcome {
			t.Fatal(step)
		}
	}
	// 导航导致原按钮消失时仍能追溯原页面和真实落地地址。
	step := browserActivity(ToolRun{
		Status: "succeeded", Arguments: json.RawMessage(`{"action":"click","ref":"e3"}`),
		Result: `{"url":"https://example.org/watch","activity":{"url":"https://example.org/","title":"首页","target":{"name":"视频"}}}`,
	})
	if step.Page != "首页" || step.Target != "视频" || step.Destination != "https://example.org/watch" {
		t.Fatal(step)
	}
}

// 仅在显式指定时运行。通过真实扩展、工具执行和回执落库核对页面状态，不调用收费模型或日常账号。
func TestBrowserActivityChrome(t *testing.T) {
	if os.Getenv("DROPBY_BROWSER_ACTIVITY_TEST") == "" {
		t.Skip("需要本地 Chrome for Testing 和 Playwright 扩展")
	}
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html;charset=utf-8")
		w.Write([]byte(`<!doctype html><title>画面的节奏</title>
		<article><h2>夜色中的车站</h2><a rel="author" href="/author">光影社</a>
		<button aria-label="点赞" aria-pressed="false" onclick="this.setAttribute('aria-pressed',this.getAttribute('aria-pressed')==='true'?'false':'true')">♡</button>
		<button aria-label="喜欢" aria-pressed="false">☆</button>
		<button aria-label="Like" aria-pressed="false" onclick="const other=this.cloneNode(true);other.setAttribute('aria-pressed','true');this.replaceWith(other)">♥</button>
		<button disabled>发表评论</button></article>
		<ytd-watch-metadata>
			<div id="owner"><div id="channel-name"><a href="/channel">摄影频道</a></div></div>
			<button aria-label="like this video along with 12 other people" aria-pressed="false" onclick="this.setAttribute('aria-pressed','true')">♡</button>
		</ytd-watch-metadata>
		<ytd-comment-view-model>
			<a id="author-text" href="/viewer">路过的人</a>
			<button aria-label="Like this comment" aria-pressed="false" onclick="this.setAttribute('aria-pressed','true')">♡</button>
		</ytd-comment-view-model>`))
	}))
	defer site.Close()
	s, c, m := fixture(t)
	m.Tools = append(m.Tools, "browser")
	box := NewEngine(s, nil, testConfig()).Tools
	experimentalBrowser(t, "public", box)
	work := addWork(t, s, c, m, "chat")
	run := func(args map[string]any) ToolRun {
		t.Helper()
		raw, err := box.Execute(t.Context(), c, m, work, toolCall("browser", args))
		var receipt toolReceipt
		if err != nil || json.Unmarshal([]byte(raw), &receipt) != nil {
			t.Fatal(err, raw)
		}
		var result string
		if err = s.db.QueryRow("SELECT result FROM tool_runs WHERE id=?", receipt.ID).Scan(&result); err != nil {
			t.Fatal(err)
		}
		return ToolRun{ID: receipt.ID, Status: receipt.Status, Arguments: json.RawMessage(asJSON(args)), Result: result}
	}
	page := run(map[string]any{"action": "goto", "url": site.URL})
	var content struct{ Snapshot string }
	if err := json.Unmarshal([]byte(page.Result), &content); err != nil {
		t.Fatal(err)
	}
	// 一页中有帖子、视频和评论，作者各不相同。每个操作都应归到实际所在区域。
	const post = "光影社 · 夜色中的车站 · 画面的节奏"
	for _, tc := range []struct{ name, label, status, page string }{
		{"点赞", "点赞", "succeeded", post}, {"点赞", "取消点赞", "succeeded", post},
		{"喜欢", "点击", "succeeded", post}, {"Like", "点击", "succeeded", post}, {"发表评论", "点击", "failed", post},
		{"like this video along with 12 other people", "点赞", "succeeded", "摄影频道 · 画面的节奏"},
		{"Like this comment", "点赞", "succeeded", "路过的人 · 评论 · 画面的节奏"},
	} {
		ref := regexp.MustCompile(`button "` + tc.name + `"[^\n]*?\[ref=(\w+)\]`).FindStringSubmatch(content.Snapshot)
		if len(ref) != 2 {
			t.Fatal(content.Snapshot)
		}
		step := run(map[string]any{"action": "click", "ref": ref[1], "options": `{"timeout":600}`, "snapshot": false})
		got := browserActivity(step)
		if got.Label != tc.label || got.Status != tc.status || got.Target != tc.name || got.Page != tc.page || got.URL != site.URL+"/" {
			t.Fatal(got, step.Result)
		}
		if (tc.name == "Like" || tc.name == "喜欢") && got.Outcome != "未确认状态变化" {
			t.Fatal(got, step.Result)
		}
	}
}

// 同一成员可以保存探索去处理私聊，再回来继续输入。工作 B 的首次 goto 不能导航走 A 的页面。
func TestBrowserWorkSelection(t *testing.T) {
	if os.Getenv("DROPBY_BROWSER_ACTIVITY_TEST") == "" {
		t.Skip("需要 Chrome for Testing 和扩展")
	}
	s, c, m := fixture(t)
	m.Tools = append(m.Tools, "browser")
	box := NewEngine(s, nil, testConfig()).Tools
	site := experimentalBrowser(t, "local", box)
	a, b := addWork(t, s, c, m, "chat"), addWork(t, s, c, m, "chat")
	run := func(work Work, args map[string]string) string {
		t.Helper()
		got, err := box.Execute(t.Context(), c, m, work, toolCall("browser", args))
		if err != nil || !strings.Contains(got, `"status":"succeeded"`) {
			t.Fatal(got, err)
		}
		var rec toolReceipt
		if err = json.Unmarshal([]byte(got), &rec); err != nil {
			t.Fatal(err)
		}
		var data struct{ Snapshot string }
		if err = json.Unmarshal(rec.Result, &data); err != nil {
			t.Fatal(err)
		}
		return data.Snapshot
	}
	for _, w := range []Work{a, b} {
		snap := run(w, map[string]string{"action": "goto", "url": site.URL})
		ref := regexp.MustCompile(`textbox [^\n]*?\[ref=(\w+)\]`).FindStringSubmatch(snap)
		if len(ref) != 2 {
			t.Fatal(snap)
		}
		run(w, map[string]string{"action": "fill", "text": w.ID, "ref": ref[1]})
	}
	for _, w := range []Work{a, b} {
		if snap := run(w, map[string]string{"action": "observe"}); !strings.Contains(snap, w.ID) {
			t.Fatal("工作恢复到了错误页面", w.ID, snap)
		}
	}
}
