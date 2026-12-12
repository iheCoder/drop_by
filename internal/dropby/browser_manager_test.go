package dropby

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// 原始浏览器由独立进程持有，和用户运行 Chrome 时一样，关闭服务不会销毁 Profile。
// 测试不继承日常配对值，两个成员只能连接这份临时 Chrome。
func browserHost(t *testing.T) (browserConfig, browserFixture) {
	t.Helper()
	if os.Getenv("DROPBY_BROWSER_ACTIVITY_TEST") == "" {
		t.Skip("需要 Chrome for Testing 和扩展")
	}
	t.Setenv("DROPBY_BROWSER_TOKEN", "")
	t.Setenv("PLAYWRIGHT_MCP_EXTENSION_TOKEN", "")
	path := filepath.Join(t.TempDir(), "pairing")
	cmd := exec.Command("node", "tools/browser/test/host.mjs", path)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		in.Close()
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
	})
	var host struct{ Endpoint, Home, Answer string }
	if err = json.NewDecoder(out).Decode(&host); err != nil {
		t.Fatal(err)
	}
	return browserConfig{Enabled: true, Worker: "tools/browser/main.mjs", TokenFile: path, Endpoint: host.Endpoint, ShutdownGrace: 3 * time.Second}, browserFixture{URL: host.Home, Answer: host.Answer}
}

// 两位成员参与同一个群工作。只有两台浏览器连接同时抵达才放行，验证真实并发，
// 随后从每个成员的实际模型输入中读取页面引用，填写不同的草稿。
func TestBrowserMembersConcurrent(t *testing.T) {
	cfg, fixtureSite := browserHost(t)
	site := fixtureSite.URL
	s, _, a := fixture(t)
	a.ID, a.Name = "member_alpha", "甲"
	b := a
	b.ID, b.Name = "member_bravo", "乙"
	for _, member := range []Member{a, b} {
		if err := s.AddMember(member); err != nil {
			t.Fatal(err)
		}
	}
	room, err := s.CreateConversation("并发浏览", "group", []string{a.ID, b.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	w := addWork(t, s, room, Member{}, "chat")
	var visits atomic.Int32
	both := make(chan struct{})
	barrier := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if visits.Add(1) == 2 {
			close(both)
		}
		select {
		case <-both:
			http.Redirect(rw, r, site+r.URL.Path, http.StatusFound)
		case <-r.Context().Done():
		case <-time.After(15 * time.Second):
			t.Error("两位成员未能同时抵达")
			rw.WriteHeader(503)
		}
	}))
	defer barrier.Close()
	var finished atomic.Int32
	model := modelFunc(func(ctx context.Context, messages []ChatMessage, defs []ToolDefinition, _ bool) (ChatMessage, error) {
		member := ctx.Value(usageCallKey{}).(usageCall).member
		last := messages[len(messages)-1]
		args := map[string]string{"action": "goto", "url": barrier.URL + "/" + member}
		if last.Role == "tool" {
			var rec toolReceipt
			var page struct{ Snapshot, URL string }
			if json.Unmarshal([]byte(last.Content), &rec) != nil || json.Unmarshal(rec.Result, &page) != nil || page.URL != site+"/"+member || !strings.Contains(page.Snapshot, "已登录") {
				return ChatMessage{}, fmt.Errorf("成员 %s 收到了错误的页面或登录状态 %s", member, last.Content)
			}
			if strings.Contains(page.Snapshot, member) {
				finished.Add(1)
				return jsonReply(map[string]string{"outcome": "已填写"}), nil
			}
			// 确认 Go 传给 Worker 的是真实工作身份，模型只收到刚刚新建的页面。
			if !strings.Contains(last.Content, `"source":"this_work"`) || strings.Contains(last.Content, `"tabs":`) {
				return ChatMessage{}, fmt.Errorf("缺少新建页归属或意外返回全组页面 %s", last.Content)
			}
			ref := regexp.MustCompile(`textbox [^\n]*?\[ref=(\w+)\]`).FindStringSubmatch(page.Snapshot)
			if len(ref) < 2 {
				return ChatMessage{}, fmt.Errorf("找不到输入框")
			}
			args = map[string]string{"action": "fill", "text": member, "ref": ref[1]}
		}
		return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{toolCall("browser", args)}}, nil
	})
	config := testConfig()
	config.Browser = cfg
	e := NewEngine(s, model, config)
	defer e.browsers.close()
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	errs := make(chan error, 2)
	for _, m := range []Member{a, b} {
		go func() { _, err := e.memberAction(ctx, room, m, w); errs <- err }()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	if finished.Load() != 2 || visits.Load() != 2 {
		t.Fatalf("抵达 %d 完成 %d", visits.Load(), finished.Load())
	}
	// 一位成员的连接退出后，另一位继续使用原来的操作页。重连后只能认领本人的网页。
	wa, _ := e.browsers.workers.Load(a.ID)
	wa.(*browserWorker).close()
	check := func(member Member, action string) {
		t.Helper()
		result, err := e.Tools.Execute(t.Context(), room, member, w, toolCall("browser", map[string]string{"action": action}))
		var rec toolReceipt
		var page struct{ Snapshot string }
		if err != nil || json.Unmarshal([]byte(result), &rec) != nil || rec.Status != "succeeded" || json.Unmarshal(rec.Result, &page) != nil {
			t.Fatal(err, result)
		}
		if action == "observe" && !strings.Contains(page.Snapshot, member.ID) {
			t.Fatal("丢失了独立草稿", result)
		}
		other := a.ID
		if member.ID == a.ID {
			other = b.ID
		}
		if !strings.Contains(result, site+"/"+member.ID) || strings.Contains(result, site+"/"+other) {
			t.Fatal(err, result)
		}
	}
	check(b, "observe")
	check(a, "tabs")
	// 服务关闭时收回全部管道，另一个 Engine 在原数据目录下恢复同一组。
	e.browsers.close()
	e = NewEngine(s, model, config)
	defer e.browsers.close()
	check(a, "tabs")
	check(b, "tabs")
}

// 研究成员可以在自己的事务中把同一工作排回 pending。此时调度收尾仍然传入 done，
// 只有数据库实际工作终结后才释放默认页。多成员工作需同时清理各自的引用。
func TestBrowserResearchContinuation(t *testing.T) {
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "research")
	e := NewEngine(s, modelFunc(func(context.Context, []ChatMessage, []ToolDefinition, bool) (ChatMessage, error) {
		return jsonReply(map[string]any{"outcome": "继续看原文", "unfinished": true}), nil
	}), testConfig())
	e.connectBrowser(browserConfig{})
	a, b := &browserWorker{}, &browserWorker{}
	for id, worker := range map[string]*browserWorker{m.ID: a, "peer": b} {
		worker.current.Store(w.ID, "original")
		e.browsers.workers.Store(id, worker)
	}
	if ok, err := s.Claim(w.ID); !ok || err != nil {
		t.Fatal(err)
	}
	if _, err := e.memberAction(t.Context(), c, m, w); err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(w, "done", "", time.Time{}); err != nil {
		t.Fatal(err)
	}
	e.browsers.finish(w.ID)
	for _, worker := range []*browserWorker{a, b} {
		if got, _ := worker.current.Load(w.ID); got != "original" {
			t.Fatal("未完成的研究丢失操作页")
		}
	}
	if _, err := s.db.Exec("UPDATE work SET status='stopped' WHERE id=?", w.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(w, "pending", "", time.Time{}); err != nil {
		t.Fatal(err)
	}
	e.browsers.finish(w.ID)
	for _, worker := range []*browserWorker{a, b} {
		if _, ok := worker.current.Load(w.ID); ok {
			t.Fatal("已停止的研究未释放操作页引用")
		}
	}
}
