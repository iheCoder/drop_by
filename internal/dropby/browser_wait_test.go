package dropby

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"drop_by/internal/dropby/tools/browser"
)

// 已有原生等待和新条件均不得发生模型请求。用同一行替换文字，
// 验证点击到等待之间已经发生的变化仍能通过旧观察找回来。
func TestBrowserWaitConditions(t *testing.T) {
	url, run := browserScenario(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<section aria-label="评论">原有评论</section>
        <input aria-label="回复" readonly><input type="checkbox" aria-label="选中">
        <button disabled onclick="document.title='误操作'">提交</button>
        <button onclick="document.querySelector('section').textContent='新的评论'; setTimeout(()=>{
        document.querySelector('input').readOnly=false;document.querySelector('button').disabled=false;
        document.querySelector('[type=checkbox]').checked=true},150)">加载</button>`)
	})
	var page struct{ Snapshot string }
	if err := json.Unmarshal(run("browser", map[string]string{"action": "goto", "url": url}).Result, &page); err != nil {
		t.Fatal(err)
	}
	ref := func(label string) string { return browserRef(t, page.Snapshot, label) }
	region := ref(`region "评论"`)
	base := run("browser", map[string]string{"action": "observe", "view": "text", "ref": region})
	wait := func(target, state string) {
		t.Helper()
		r := run("browser", map[string]any{"action": "wait", "ref": ref(target), "state": state, "timeout": 2000, "snapshot": false})
		if strings.Contains(string(r.Result), "误操作") {
			t.Fatal(string(r.Result))
		}
	}
	wait(`button "提交" [disabled]`, "disabled")
	wait(`checkbox "选中"`, "unchecked")
	run("browser", map[string]any{"action": "click", "ref": ref(`button "加载"`), "snapshot": false})
	for _, change := range []string{"added", "updated"} {
		result := run("browser", map[string]any{"action": "wait", "ref": region, "change": change, "compare_to": base.ID, "timeout": 1200})
		if !strings.Contains(string(result.Result), "新的评论") || strings.Contains(string(result.Result), "snapshot") {
			t.Fatal(string(result.Result))
		}
	}
	// 小回执仍须保留完整原件，结束后另做的观察用自己的比较起点。
	after := run("browser", map[string]string{"action": "observe", "view": "text", "ref": region})
	small := run("browser", map[string]any{"action": "wait", "change": "updated", "ref": region, "compare_to": base.ID, "limit": 12,
		"observe_after": map[string]string{"ref": region, "view": "text", "compare_to": after.ID}})
	if body := string(small.Result); !strings.Contains(body, `"truncated":true`) || !strings.Contains(body, `"appeared":[]`) || strings.Contains(body, "新的评论") {
		t.Fatal(body)
	}
	raw := run("read_tool_result", map[string]string{"id": small.ID, "result_path": "/archive/wait_batches/0/changes/text/appeared/0/value"})
	if !strings.Contains(string(raw.Result), "新的评论") {
		t.Fatal(string(raw.Result))
	}
	wait(`button "提交" [disabled]`, "clickable")
	wait(`button "提交" [disabled]`, "enabled")
	wait(`checkbox "选中"`, "checked")
	wait(`textbox "回复"`, "editable")
	started := time.Now()
	stable := run("browser", map[string]any{"action": "wait", "change": "stable", "ref": region, "stable_ms": 150, "timeout": 2000})
	if time.Since(started) < 140*time.Millisecond || !strings.Contains(string(stable.Result), "unchanged_ms") {
		t.Fatal(string(stable.Result))
	}
}

// 成员观察评论后点下一页。第一条回复出现时先让模型说继续等，
// 判断在途时浏览器已经收到第二条回复。只交付最后触发的变化，旧批次可回读。
func TestBrowserWaitDecision(t *testing.T) {
	cfg := testConfig()
	cfg.Browser, _ = browserHost(t)
	s, c, m := fixture(t)
	work := addWork(t, s, c, m, "chat")
	var requests atomic.Int32
	release := make(chan struct{})
	changed := make(chan struct{})
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/next":
			select {
			case <-release:
				fmt.Fprint(w, "成片无法导出 XML")
			case <-r.Context().Done():
			}
		case "/done":
			close(changed)
		default:
			fmt.Fprint(w, `<aside>无关推荐</aside><section aria-label="评论"><h3>剪辑体验</h3><p>第一条</p></section>
            <button onclick="const p=document.querySelector('p');p.textContent='只是闲聊';
            fetch('/next').then(r=>r.text()).then(t=>{p.textContent=t; fetch('/done')})">翻页</button>`)
		}
	}))
	defer site.Close()
	const interest = "看看有什么会影响团队接单"
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/responses/input_tokens" {
			fmt.Fprint(w, `{"input_tokens":100}`)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		n := requests.Add(1)
		if !strings.Contains(body, "gpt-6-luna") || !strings.Contains(body, interest) || !strings.Contains(body, "剪辑体验") || strings.Contains(body, m.Profile) || strings.Contains(body, "无关推荐") || strings.Contains(body, "蓝色自行车") || strings.Contains(body, "function_call_output") {
			t.Error(body)
		}
		if n == 1 {
			if !strings.Contains(body, "只是闲聊") || strings.Contains(body, "XML") {
				t.Error(body)
			}
			close(release)
			select {
			case <-changed:
			case <-time.After(3 * time.Second):
				t.Error("模型判断期间没有收到第二批变化")
			}
		} else if !strings.Contains(body, "XML") {
			t.Error(body)
		}
		answer := asJSON(map[string]bool{"wake": n == 2})
		if n > 2 {
			answer = "{}"
		}
		fmt.Fprintf(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":%q}]}],"usage":{"input_tokens":100,"output_tokens":10}}`, answer)
	}))
	defer api.Close()
	provider := cfg.Models.Providers["OpenAI"]
	provider.BaseURL = api.URL
	cfg.Models.Providers["OpenAI"] = provider
	model := cfg.Models.Scenes[sceneQuickDecision]
	model.Model = "gpt-6-luna"
	cfg.Models.Scenes[sceneQuickDecision] = model
	box := NewEngine(s, &HTTPModel{Config: cfg, Store: s, Client: api.Client()}, cfg).Tools
	defer box.Close()
	run := func(call ToolCall, status string) toolReceipt {
		t.Helper()
		raw, err := box.Execute(t.Context(), c, m, work, call)
		var rr toolReceipt
		if err != nil || json.Unmarshal([]byte(raw), &rr) != nil || rr.Status != status {
			t.Fatal(err, raw)
		}
		return rr
	}
	var page struct{ Snapshot string }
	first := run(toolCall("browser", map[string]string{"action": "goto", "url": site.URL}), "succeeded")
	if err := json.Unmarshal(first.Result, &page); err != nil {
		t.Fatal(err)
	}
	region := browserRef(t, page.Snapshot, `region "评论"`)
	base := run(toolCall("browser", map[string]string{"action": "observe", "view": "text", "ref": region}), "succeeded")
	run(toolCall("browser", map[string]any{"action": "click", "ref": browserRef(t, page.Snapshot, `button "翻页"`), "snapshot": false}), "succeeded")
	args := map[string]any{"action": "wait", "ref": region, "compare_to": base.ID, "interest": interest, "interval_ms": 40, "timeout": 6000}
	call := toolCall("browser", args)
	wake := run(call, "succeeded")
	body := string(wake.Result)
	if !strings.Contains(body, `"decisions":2`) || !strings.Contains(body, "XML") || strings.Contains(body, "第一条") || strings.Contains(body, "无关推荐") {
		t.Fatal(body)
	}
	raw := run(toolCall("read_tool_result", map[string]string{"id": wake.ID, "result_path": "/archive/wait_batches/0"}), "succeeded")
	var content struct{ Content string }
	if json.Unmarshal(raw.Result, &content) != nil || !strings.Contains(content.Content, "第一条") || !strings.Contains(content.Content, `"wake":false`) {
		t.Fatal(string(raw.Result))
	}
	again := run(call, "succeeded")
	if again.ID != wake.ID || requests.Load() != 2 {
		t.Fatal("重复判断", requests.Load())
	}
	var billed int
	if err := s.db.QueryRow(`SELECT count(*) FROM usage_calls WHERE status='settled' AND purpose='browser_wait' AND member_id=? AND work_id=? AND model='gpt-6-luna' AND cost_micros=15`, m.ID, work.ID).Scan(&billed); err != nil || billed != 2 {
		t.Fatal(err, billed)
	}
	// 页面没变化，等待到期不应收费。无效判断也不能伪装为唤醒或污染下一次操作。
	quiet := run(toolCall("browser", map[string]any{"action": "wait", "interest": interest, "ref": region, "timeout": 150}), "failed")
	if requests.Load() != 2 || !strings.Contains(string(quiet.Result), "尚未确认") {
		t.Fatal(string(quiet.Result))
	}
	bad := run(toolCall("browser", args), "failed")
	if !strings.Contains(string(bad.Result), "缺少 wake") || !strings.Contains(string(bad.Result), "last_change") {
		t.Fatal(string(bad.Result))
	}
	run(toolCall("browser", map[string]any{"action": "wait", "text": "XML", "timeout": 1200}), "succeeded")
}

// 不启动浏览器也要检查实际声明和失败语义，防止以后悄悄退回整个成员的工作窗口。
func TestBrowserWaitPrompt(t *testing.T) {
	d := browser.Definition().Function
	if !strings.Contains(d.Description, "wait 可以等你指定的条件，也可以替你留意网页，值得你回来看看时再叫你。") || !strings.Contains(asJSON(d.Parameters), "你现在在做什么，想留意什么？") {
		t.Fatal(d.Description)
	}
	model := groupTestModel(func(ctx context.Context, msgs []ChatMessage, defs []ToolDefinition, jsonMode bool) (ChatMessage, error) {
		if sceneFromContext(ctx) != sceneQuickDecision || len(msgs) != 2 || len(defs) != 0 || !jsonMode || !strings.HasPrefix(msgs[0].Content, "结合成员当前关心的事情和网页发生的变化，现在值得让成员回来看看吗？") {
			t.Fatal(msgs, defs)
		}
		return jsonReply(map[string]bool{"wake": false}), nil
	})
	u := toolUse{box: &Toolbox{Model: model}}
	if wake, err := u.judgeBrowserWait(t.Context(), "留意交付", json.RawMessage(`{"appeared":"等会儿"}`)); err != nil || wake {
		t.Fatal(err, wake)
	}
}
