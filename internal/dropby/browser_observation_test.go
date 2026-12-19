package dropby

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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

// 用隔离扩展直连工具箱，验证真实的操作和数据库回读。各场景只启动一次浏览器。
func browserScenario(t *testing.T, handler http.HandlerFunc) (string, func(string, any) toolReceipt) {
	t.Helper()
	cfg := testConfig()
	cfg.Browser, _ = browserHost(t)
	site := httptest.NewServer(handler)
	t.Cleanup(site.Close)
	s, c, m := fixture(t)
	box := NewEngine(s, nil, cfg).Tools
	t.Cleanup(box.Close)
	w := addWork(t, s, c, m, "chat")
	return site.URL, func(name string, args any) toolReceipt {
		t.Helper()
		raw, err := box.Execute(t.Context(), c, m, w, toolCall(name, args))
		var r toolReceipt
		if err != nil || json.Unmarshal([]byte(raw), &r) != nil || r.Status != "succeeded" {
			t.Fatal(err, raw)
		}
		return r
	}
}

// 交付相同的整页无需再抄一次。明确要求全文、局部差异、局部失效
// 分别校验，尤其是已经完成的点击不得变成操作失败或回退到整页。
func TestBrowserObserveAfter(t *testing.T) {
	url, run := browserScenario(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<aside>范围外内容</aside><section aria-label="列表">甲</section>
<button onclick="document.querySelector('section').innerText='乙'">替换</button>
<button onclick="document.querySelector('section').remove()">移除</button>`)
	})
	page := run("browser", map[string]string{"action": "goto", "url": url})
	var view struct{ Snapshot string }
	if err := json.Unmarshal(page.Result, &view); err != nil {
		t.Fatal(err)
	}
	section := browserRef(t, view.Snapshot, `region "列表"`)
	same := run("browser", map[string]any{"action": "press", "key": "Shift"})
	if strings.Contains(string(same.Result), "范围外内容") || !strings.Contains(string(same.Result), page.ID) {
		t.Fatal(string(same.Result))
	}
	raw := run("read_tool_result", map[string]string{"id": same.ID, "result_path": "/archive/snapshot"})
	forced := run("browser", map[string]any{"action": "press", "key": "Shift", "snapshot": true})
	if !strings.Contains(string(raw.Result), "范围外内容") || !strings.Contains(string(forced.Result), "范围外内容") {
		t.Fatal("丢失快照")
	}
	base := run("browser", map[string]string{"action": "observe", "ref": section, "view": "text"})
	after := map[string]any{"ref": section, "view": "text", "compare_to": base.ID, "context": map[string]int{"ancestors": 1}}
	click := func(label string) string {
		ref := browserRef(t, view.Snapshot, `button "`+label+`"`)
		return string(run("browser", map[string]any{"action": "click", "ref": ref, "observe_after": after}).Result)
	}
	if body := click("替换"); !strings.Contains(body, "乙") || !strings.Contains(body, "甲") ||
		!strings.Contains(body, `"ancestors":[{"tag":"body"}]`) || strings.Contains(body, "范围外内容") {
		t.Fatal(body)
	}
	if body := click("移除"); !strings.Contains(body, "observation_error") || !strings.Contains(body, `"execution":"completed"`) || strings.Contains(body, "范围外内容") {
		t.Fatal(body)
	}
}

// 群内的快速判断和正式行动都只能携带上次已读页面的线索。
// 换题前的同一工作仍要拿到原文，整理便笺及主动选留的内容不受影响。
func TestBrowserPreviousChatWindow(t *testing.T) {
	s, c, m := fixture(t)
	old := addWork(t, s, c, m, "chat")
	next := addWork(t, s, c, m, "chat")
	next.MemberID = ""
	m.Tools = append(m.Tools, "browser")
	box := NewEngine(s, nil, testConfig()).Tools
	box.browser = func(context.Context, ToolRun) (json.RawMessage, error) {
		return json.RawMessage(asJSON(map[string]any{"title": "视频产品", "url": "https://example.org", "snapshot": strings.Repeat("旧定价全文", 7000) + "末段"})), nil
	}
	call := toolCall("browser", map[string]string{"action": "goto", "url": "https://example.org"})
	raw, err := box.Execute(t.Context(), c, m, old, call)
	var src toolReceipt
	if err != nil || json.Unmarshal([]byte(raw), &src) != nil {
		t.Fatal(err)
	}
	history := []ChatMessage{{Role: "user", Content: organizedContextPrefix + asJSON(organizedContext{Note: "更在意重试成本"})}, {Role: "assistant", ToolCalls: []ToolCall{call}}, {Role: "tool", ToolCallID: call.ID, Content: raw}}
	if _, err = s.db.Exec("INSERT INTO working_contexts(conversation_id,member_id,seen,messages) VALUES(?,?,0,?)", c.ID, m.ID, asJSON(history)); err != nil {
		t.Fatal(err)
	}
	count := 0
	e := NewEngine(s, groupTestModel(func(_ context.Context, msgs []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		count++
		input := asJSON(msgs)
		if !strings.Contains(input, "更在意重试成本") || !strings.Contains(input, src.ID) || !strings.Contains(input, "视频产品") || strings.Contains(input, "末段") != (count == 1) {
			t.Fatalf("请求 %d，长度 %d，原回执 %d", count, len(input), len(raw))
		}
		if count < 3 {
			return jsonReply(map[string]bool{"join": true}), nil
		}
		return jsonReply(Outcome{}), nil
	}), testConfig())
	for _, work := range []Work{old, next} {
		if _, err = e.groupInterest(t.Context(), c, m, work, 0, 0); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = e.actLocked(t.Context(), c, m, next, "讨论为什么要纠正自己"); err != nil || count != 3 {
		t.Fatal(err, count)
	}
}

// 管理后台同名按钮。先查所在项目，再检查按钮是否可见、禁用、被遮挡，
// 以及内层滚动容器的位置。列表重建后只报告旧引用的实时匹配数。
func TestBrowserInspectElement(t *testing.T) {
	url, run := browserScenario(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<div id="list" style="overflow:auto;height:120px">
		<div id="a"><span>项目甲</span><button disabled id="blocked">发布</button></div>
		<div id="b"><span>项目乙</span><button>发布</button></div>
		<div style="height:600px"></div></div>
		<div id="cover" style="position:fixed;inset:0 0 auto 0;height:50px"></div>
		<button onclick="document.querySelector('#a').remove()">重绘</button>`)
	})
	opened := run("browser", map[string]string{"action": "goto", "url": url})
	var page struct{ Snapshot string }
	if err := json.Unmarshal(opened.Result, &page); err != nil {
		t.Fatal(err)
	}
	rebuild := browserRef(t, page.Snapshot, `button "重绘"`)
	ctx := map[string]any{"ancestors": 2, "siblings": true}
	match := run("browser", map[string]any{"action": "find", "text": "发布", "context": ctx})
	var found struct{ Matches []string }
	if err := json.Unmarshal(match.Result, &found); err != nil || len(found.Matches) != 2 || !strings.Contains(string(match.Result), "项目乙") {
		t.Fatal(string(match.Result))
	}
	first := regexp.MustCompile(`\[ref=(\w+)\]`).FindStringSubmatch(found.Matches[0])
	if first == nil {
		t.Fatal(found.Matches)
	}
	ref := first[1]
	check := func() string {
		return string(run("browser", map[string]any{"action": "inspect", "ref": ref, "context": ctx}).Result)
	}
	body := check()
	for _, want := range []string{`"visible":true`, `"enabled":false`, `"inside_target":false`, `"id":"cover"`, `"client_height":120`, `"项目甲"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("缺 %s %s", want, body)
		}
	}
	local := run("browser", map[string]any{"action": "observe", "ref": ref, "context": ctx})
	if !strings.Contains(string(local.Result), "项目甲") || strings.Contains(string(local.Result), "项目乙") {
		t.Fatal(string(local.Result))
	}
	scroll := run("browser", map[string]any{"action": "inspect", "ref": ref, "include": []string{"scroll"}})
	if !strings.Contains(string(scroll.Result), "scroll") || strings.Contains(string(scroll.Result), "inside_target") {
		t.Fatal(string(scroll.Result))
	}
	run("browser", map[string]any{"action": "click", "ref": rebuild, "snapshot": false})
	start := time.Now()
	if body := check(); !strings.Contains(body, `"count":0`) || strings.Contains(body, "项目乙") || time.Since(start) > 5*time.Second {
		t.Fatal(body)
	}
}

// 两次登录的提示、HTTP 状态甚至旁路 503 都相同。事件必须从点击之前起算，
// 即使在成员思考期间提示消失、后来又打开另一页，也应能沿原调用找回。
func TestBrowserEventDelivery(t *testing.T) {
	var posts atomic.Int32
	url, run := browserScenario(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/metrics":
			w.WriteHeader(503)
		case "/session":
			posts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			code := "PASSWORD_INCORRECT"
			if r.URL.Query().Get("case") == "render" {
				code = "OK"
			}
			fmt.Fprintf(w, `{"code":%q,"data":{"detail":"响应细节","unused":"只留在原件"}}`, code)
		default:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<title>登录</title><button>登录</button><aside>0</aside><section aria-label="提示">准备</section>
			<script>
			document.querySelector("button").onclick=async ()=>{
				console.log("运行记录只在事件里")
				const hint=document.querySelector("section")
				hint.textContent="暂时提示"
				document.querySelector('aside').textContent="无关变化"
				const [,res]=await Promise.all([fetch('/metrics'),fetch('/session'+location.search,{method:'POST'})])
				const data=await res.json()
				hint.textContent="系统内部错误"
				if(data.code==="OK")throw new Error("renderAccount: missing profile.name")
			}
			</script>`)
		}
	})
	type item struct {
		Event, Kind, URL, State, Message string
		Status                           int
	}
	read := func(args map[string]any) ([]item, toolReceipt) {
		t.Helper()
		args["action"] = "events"
		receipt := run("browser", args)
		var page struct {
			Events   []item
			Coverage struct{ Incomplete bool }
		}
		if err := json.Unmarshal(receipt.Result, &page); err != nil || page.Coverage.Incomplete {
			t.Fatal(err, string(receipt.Result))
		}
		return page.Events, receipt
	}
	for i, tc := range []struct{ mode, code string }{{"credentials", "PASSWORD_INCORRECT"}, {"render", "OK"}} {
		opened := run("browser", map[string]string{"action": "goto", "url": url + "/?case=" + tc.mode})
		var view struct{ Snapshot, Tab string }
		if err := json.Unmarshal(opened.Result, &view); err != nil {
			t.Fatal(err)
		}
		button := browserRef(t, view.Snapshot, `button "登录"`)
		region := browserRef(t, view.Snapshot, `region "提示"`)
		click := run("browser", map[string]any{"action": "click", "ref": button, "snapshot": false})
		wait := run("browser", map[string]string{"action": "wait", "text": "系统内部错误", "options": `{"timeout":3000}`})
		for _, rec := range []toolReceipt{click, wait} {
			if strings.Contains(string(rec.Result), "运行记录只在事件里") || strings.Contains(string(rec.Result), "renderAccount") || strings.Contains(string(rec.Result), "只留在原件") {
				t.Fatal("无关信息进入常规回执")
			}
		}
		events, rec := read(map[string]any{"since": click.ID, "kind": []string{"change"}, "ref": region, "query": "暂时提示"})
		if len(events) == 0 {
			t.Fatal("缺少短暂提示", string(rec.Result))
		}
		change := run("browser", map[string]string{"action": "inspect", "event": events[0].Event})
		if !strings.Contains(string(change.Result), "暂时提示") {
			t.Fatal(string(change.Result))
		}
		batch, full := read(map[string]any{"since": click.ID, "kind": []string{"change"}, "ref": region, "detail": true})
		if len(batch) == 0 || !strings.Contains(string(full.Result), "暂时提示") || strings.Contains(string(full.Result), "无关变化") {
			t.Fatal(string(full.Result))
		}
		outside, _ := read(map[string]any{"since": click.ID, "ref": region, "query": "无关变化"})
		if len(outside) != 0 {
			t.Fatal(outside)
		}
		// 当前页面改变后，用原操作号查事件。读历史不能把下次操作送回登录页。
		other := run("browser", map[string]string{"action": "new", "url": url + "/other"})
		events, rec = read(map[string]any{"since": click.ID, "kind": []string{"network", "pageerror", "console"}, "limit": 100})
		var session string
		var metrics, log, script bool
		for _, event := range events {
			if strings.Contains(event.URL, "/session") && event.Status == 200 && event.State == "finished" {
				session = event.Event
			}
			if strings.HasSuffix(event.URL, "/metrics") && event.Status == 503 && event.State == "finished" {
				metrics = true
			}
			if event.Kind == "console" && event.Message == "运行记录只在事件里" {
				log = true
			}
			if event.Kind == "pageerror" && strings.Contains(event.Message, "renderAccount") {
				script = true
			}
		}
		if session == "" || !metrics || !log || script != (i == 1) {
			t.Fatal(string(rec.Result))
		}
		detail := run("browser", map[string]any{"action": "inspect", "event": session, "fields": []string{"code", "/data/detail", "absent"}})
		if got := string(detail.Result); !strings.Contains(got, `"code":"`+tc.code+`"`) || !strings.Contains(got, "响应细节") || strings.Contains(got, "只留在原件") || !strings.Contains(got, `"missing":["absent"]`) {
			t.Fatal(got)
		}
		original := run("read_tool_result", map[string]string{"id": detail.ID, "result_path": "/archive/body"})
		if !strings.Contains(string(original.Result), "只留在原件") || posts.Load() != int32(i+1) {
			t.Fatal(string(original.Result), posts.Load())
		}
		var selected struct{ Tab string }
		if json.Unmarshal(other.Result, &selected) != nil || selected.Tab == "" || !strings.Contains(string(run("browser", map[string]string{"action": "observe"}).Result), selected.Tab) {
			t.Fatal("查事件切换了当前标签")
		}
		// 同一时间段的分页顺序稳定，未被选中的类型不混入计数。
		part, one := read(map[string]any{"since": click.ID, "kind": []string{"network"}, "limit": 1})
		next, _ := read(map[string]any{"since": click.ID, "kind": []string{"network"}, "limit": 1, "offset": 1})
		if len(part) != 1 || len(next) != 1 || part[0].Event == next[0].Event || !strings.Contains(string(one.Result), `"has_more":true`) {
			t.Fatal(string(one.Result))
		}
		t.Logf("同一提示 → %s，脚本异常 %t，累计提交 %d", tc.code, script, posts.Load())
	}
}
