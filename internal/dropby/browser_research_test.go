package dropby

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// 甲只取一个网络字段，乙能通过原件中的关键词找到这次观察。检索结果里没有
// 附带响应正文，乙按来源号取正文时不需要甲的浏览器仍在线，也不触发第二次提交。
func TestBrowserSharedEventArchive(t *testing.T) {
	s, _, a := fixture(t)
	b := Member{ID: "member_lin", Name: "林", Tools: defaultMemberTools(), CreatedAt: now()}
	if err := s.AddMember(b); err != nil {
		t.Fatal(err)
	}
	c, err := s.CreateConversation("同群回看", "group", []string{a.ID, b.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	w := addWork(t, s, c, Member{}, "chat")
	box := NewEngine(s, nil, testConfig()).Tools
	defer box.Close()
	a.Tools = append(a.Tools, "browser")
	const body = `{"code":"OK","info":"原始诊断记录"}`
	calls := 0
	box.browser = func(_ context.Context, run ToolRun) (json.RawMessage, error) {
		calls++
		return json.RawMessage(asJSON(map[string]any{
			"kind": "network", "fields": map[string]string{"code": "OK"}, "archive": map[string]string{"body": body},
		})), nil
	}
	run := func(member Member, tool string, args any) toolReceipt {
		t.Helper()
		raw, err := box.Execute(t.Context(), c, member, w, toolCall(tool, args))
		var rec toolReceipt
		if err != nil || json.Unmarshal([]byte(raw), &rec) != nil || rec.Status != "succeeded" {
			t.Fatal(raw, err)
		}
		return rec
	}
	original := run(a, "browser", map[string]any{"action": "inspect", "event": "evt", "fields": []string{"code"}})
	index := run(b, "external_recall", map[string]any{"keyword": "原始诊断", "length": 4})
	if !strings.Contains(string(index.Result), original.ID) || strings.Contains(string(index.Result), "原始诊断记录") ||
		strings.Contains(string(original.Result), "原始诊断记录") {
		t.Fatal(string(original.Result), string(index.Result))
	}
	page := run(b, "external_recall", map[string]string{"id": original.ID, "path": "/result/archive/body"})
	var read struct {
		Owner   string `json:"member_id"`
		Source  string `json:"tool_run_id"`
		Created string `json:"created_at"`
		Content string
	}
	if err := json.Unmarshal(page.Result, &read); err != nil || read.Owner != a.ID || read.Source != original.ID ||
		read.Created == "" || read.Content != body || calls != 1 {
		t.Fatal(err, calls, string(page.Result))
	}
}

// 一名成员阅读多页，主动写下早期发现和未解问题。整理同批新读的最后一页
// 必须当场交付。换题、换成员后不携带阅读过程，仍能从索引沿原件找回页尾。
// 用真实扩展、本地网页和模拟 Responses 端点，不连接真实账号或付费模型。
func TestBrowserResearchHandoff(t *testing.T) {
	cfg := testConfig()
	cfg.Browser, _ = browserHost(t)
	cfg.editScenes([]modelScene{sceneQuickDecision}, func(s *modelSettings) { s.Model = "gpt-6-luna" })
	s, _, a := fixture(t)
	b := Member{ID: "member_lin", Name: "林", Profile: "喜欢读不同体验。", Tools: defaultMemberTools(), CreatedAt: now()}
	if err := s.AddMember(b); err != nil {
		t.Fatal(err)
	}
	c, err := s.CreateConversation("多页调研", "group", []string{a.ID, b.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	const pages = 20
	const question = "比较完成一条视频的成本"
	const note = "单价低但重试多，接着查退款条件"
	const follow = "刚才为什么修改观点"
	var visits atomic.Int32
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/plan/") {
			w.WriteHeader(204)
			return
		}
		visits.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<title>方案%s</title><p>%s</p><footer>尾注%s</footer>`, r.URL.Path, strings.Repeat("价格材料", 500), r.URL.Path)
	}))
	defer site.Close()
	var turn atomic.Int32
	var source, selected string
	// 一次性核对首次交付、整理前后、跨工作和主动回读的完整 HTTP 请求。
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/responses/input_tokens" {
			fmt.Fprint(w, `{"input_tokens":1000}`)
			return
		}
		var request struct {
			Model string
			Input json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		n := int(turn.Add(1))
		text := string(request.Input)
		check := func(want string, seen bool) {
			if strings.Contains(text, want) != seen {
				t.Errorf("第 %d 次请求，%s 出现应为 %t", n, want, seen)
			}
		}
		send := func(id string) string {
			return asJSON(map[string]string{"type": "function_call", "name": "browser", "call_id": "page" + id, "arguments": asJSON(map[string]any{
				"action": "goto", "url": site.URL + "/plan/" + id, "observe_after": map[string]string{"view": "text"},
			})})
		}
		call := func(name string, args any) string {
			return asJSON(map[string]string{"type": "function_call", "name": name, "call_id": fmt.Sprintf("request%d", n), "arguments": asJSON(args)})
		}
		out := `{"type":"message","content":[{"type":"output_text","text":"{\"outcome\":\"完成\"}"}]}`
		switch {
		case n <= pages:
			check(question, true)
			if n > 1 {
				check(fmt.Sprintf("尾注/plan/%02d", n-1), true)
			}
			if n == pages {
				t.Logf("连续阅读 %d 页后，实际请求 input %d 字节", n-1, len(text))
				rows, err := s.db.Query("SELECT id FROM tool_runs WHERE name='browser' ORDER BY rowid")
				if err != nil {
					t.Error(err)
					return
				}
				for rows.Next() {
					var id string
					if err := rows.Scan(&id); err != nil {
						t.Error(err)
					}
					if source == "" {
						source = id
					}
					selected = id
				}
				rows.Close()
				out = call("organize_context", map[string]any{"note": note, "keep_tool_run_ids": []string{selected}}) + "," + send("20")
			} else {
				out = send(fmt.Sprintf("%02d", n))
			}
		case n == pages+1:
			check(note, true)
			check(question, true)
			check("尾注/plan/01", false)
			check("尾注/plan/19", true)
			check("尾注/plan/20", true)
			t.Logf("整理并读取最后一页后，实际请求 input %d 字节", len(text))
		case n == pages+2 || n == pages+3:
			check(follow, true)
			check(note, true)
			check("尾注/plan/19", true)
			check("尾注/plan/20", false)
			check("archived", true)
			if n == pages+2 {
				if request.Model != "gpt-6-luna" {
					t.Error("没有走快速判断")
				}
				out = `{"type":"message","content":[{"type":"output_text","text":"{\"join\":true}"}]}`
			}
		case n == pages+4:
			check("价格材料", false)
			check(note, false)
			out = call("external_recall", map[string]string{"keyword": "方案/plan/01"})
		case n == pages+5:
			check(source, true)
			check("尾注/plan/01", false)
			out = call("external_recall", map[string]any{"id": source, "path": "/result/text", "offset": 2000})
		case n == pages+6:
			check("尾注/plan/01", true)
			check(a.ID, true)
			check("尾注/plan/20", false)
		default:
			t.Errorf("意外请求 %d", n)
			w.WriteHeader(400)
			return
		}
		fmt.Fprintf(w, `{"status":"completed","output":[%s],"usage":{"input_tokens":100,"output_tokens":20}}`, out)
	}))
	defer api.Close()
	cfg.setModelEndpoint(api.URL)
	engine := func() *Engine { return NewEngine(s, &HTTPModel{Config: cfg, Store: s, Client: api.Client()}, cfg) }
	first := engine()
	work := addWork(t, s, c, Member{}, "chat")
	original := userMessage(c, question)
	if err = s.Publish(original, c.Revision); err != nil {
		t.Fatal(err)
	}
	work.SourceID, work.Instruction = original.ID, original.Body
	_, err = first.memberAction(t.Context(), c, a, work)
	first.Tools.Close()
	if err != nil || turn.Load() != pages+1 {
		t.Fatal(turn.Load(), err)
	}
	// 重建引擎并换话题。成员乙复用甲的原件，全程无需建立乙的浏览器连接。
	after := engine()
	defer after.Tools.Close()
	next := addWork(t, s, c, Member{}, "chat")
	fresh := userMessage(c, follow)
	if err = s.Publish(fresh, c.Revision); err != nil {
		t.Fatal(err)
	}
	next.SourceID, next.Instruction = fresh.ID, fresh.Body
	if ok, err := after.groupInterest(t.Context(), c, a, next, 1, 2); err != nil || !ok {
		t.Fatal(ok, err)
	}
	for _, member := range []Member{a, b} {
		if _, err := after.memberAction(t.Context(), c, member, next); err != nil {
			t.Fatal(err)
		}
	}
	var owner, tail string
	if err := s.db.QueryRow(`SELECT json_extract(result,'$.member_id'),json_extract(result,'$.content') FROM tool_runs
		WHERE name='external_recall' AND member_id=? AND json_extract(arguments,'$.id')=?`, b.ID, source).Scan(&owner, &tail); err != nil || owner != a.ID || !strings.Contains(tail, "尾注/plan/01") {
		t.Fatal("原件来源或尾注不符", err, owner, tail)
	}
	if visits.Load() != pages || turn.Load() != pages+6 || after.Tools.sessions.Worker(b.ID) != nil {
		t.Fatalf("访问 %d，请求 %d", visits.Load(), turn.Load())
	}
}
