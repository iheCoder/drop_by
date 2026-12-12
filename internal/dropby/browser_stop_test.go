package dropby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// 页面在 Go 收到停止后才允许点击。用独立的服务端计数检测浏览器有没有偷偷继续提交。
func TestBrowserStopPendingClick(t *testing.T) {
	cfg, _ := browserHost(t)
	var commits atomic.Int32
	release := make(chan struct{})
	var unlock sync.Once
	enable := func() { unlock.Do(func() { close(release) }) }
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/commit":
			commits.Add(1)
		case "/release":
			select {
			case <-release:
			case <-r.Context().Done():
			}
		default:
			w.Header().Set("Content-Type", "text/html;charset=utf-8")
			fmt.Fprint(w, `<button disabled onclick="fetch('/commit',{method:'POST'})">Send</button>
 <script>fetch('/release').then(()=>document.querySelector('button').disabled=false)</script>`)
		}
	}))
	defer site.Close()
	defer enable()
	s, c, m := fixture(t)
	m.Tools = append(m.Tools, "browser")
	e := NewEngine(s, nil, testConfig())
	e.connectBrowser(cfg)
	defer e.browsers.close()
	w := addWork(t, s, c, m, "chat")
	if ok, err := s.Claim(w.ID); !ok || err != nil {
		t.Fatal(err)
	}
	got, err := e.Tools.Execute(t.Context(), c, m, w, toolCall("browser", map[string]string{"action": "goto", "url": site.URL}))
	ref := regexp.MustCompile(`\[ref=(\w+)\]`).FindStringSubmatch(got)
	if err != nil || len(ref) < 2 {
		t.Fatal(got, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	e.running[c.ID] = cancel
	call := toolCall("browser", map[string]any{"action": "click", "ref": ref[1], "options": `{"timeout":7000}`})
	done := make(chan error, 1)
	go func() { _, err := e.Tools.Execute(ctx, c, m, w, call); done <- err }()
	time.Sleep(450 * time.Millisecond)
	var status, raw string
	if err := s.db.QueryRow("SELECT status FROM tool_runs WHERE call_id=?", call.ID).Scan(&status); err != nil || status != "running" {
		t.Fatal(status, err)
	}
	if err := e.Submit(userMessage(c, "暂停讨论")); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() == nil {
		t.Fatal("未触发停止")
	}
	time.AfterFunc(500*time.Millisecond, enable)
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	<-release
	time.Sleep(500 * time.Millisecond)
	if err := s.db.QueryRow("SELECT status,result FROM tool_runs WHERE call_id=?", call.ID).Scan(&status, &raw); err != nil {
		t.Fatal(err)
	}
	if commits.Load() != 0 || status != "cancelled" || !strings.Contains(raw, `"execution":"unconfirmed"`) || !strings.Contains(raw, "Send") {
		t.Fatalf("停止后提交 %d 次，记录 %s %s", commits.Load(), status, raw)
	}
	// 确实保留并重新接管了原来的页面。此时按钮已经可用，旧点击也没有在后台恢复执行。
	newWork := addWork(t, s, Conversation{}, m, "explore")
	run := func(args map[string]string) string {
		got, err := e.Tools.Execute(t.Context(), Conversation{Kind: "personal"}, m, newWork, toolCall("browser", args))
		if err != nil || !strings.Contains(got, `"status":"succeeded"`) {
			t.Fatal(err, got)
		}
		return got
	}
	tabs := run(map[string]string{"action": "tabs"})
	var rec toolReceipt
	var list struct{ Tabs []struct{ Tab, URL string } }
	if json.Unmarshal([]byte(tabs), &rec) != nil || json.Unmarshal(rec.Result, &list) != nil {
		t.Fatal(tabs)
	}
	for _, page := range list.Tabs {
		if page.URL != site.URL+"/" {
			continue
		}
		view := run(map[string]string{"action": "observe", "tab": page.Tab})
		if strings.Contains(view, "[disabled]") || !strings.Contains(view, "Send") || commits.Load() != 0 {
			t.Fatal(view, commits.Load())
		}
		return
	}
	t.Fatal("未恢复原标签页")
}

// 已经完成的工具可能恰逢工作被停止。列表、详情和同一调用的重放都要保留执行阶段。
func TestBrowserStopEvidence(t *testing.T) {
	s, c, m := fixture(t)
	m.Tools = append(m.Tools, "browser")
	box := NewEngine(s, nil, testConfig()).Tools
	w := addWork(t, s, c, m, "chat")
	for _, tc := range []struct{ execution, outcome string }{
		{"not_executed", "未执行"}, {"completed", "浏览器已完成操作"}, {"unconfirmed", "无法确认操作是否生效"},
	} {
		calls := 0
		box.browser = func(context.Context, ToolRun) (json.RawMessage, error) {
			calls++
			return json.RawMessage(asJSON(map[string]string{"execution": tc.execution})), context.Canceled
		}
		call := toolCall("browser", map[string]string{"action": "press", "key": "Enter"})
		if _, err := box.Execute(t.Context(), c, m, w, call); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		got, err := box.Execute(t.Context(), c, m, w, call)
		if err != nil || calls != 1 || !strings.Contains(got, tc.execution) {
			t.Fatal(got, err)
		}
		for _, detail := range []bool{false, true} {
			runs, err := s.actionTools(c, activityKey{WorkID: w.ID, Member: m.ID}, detail)
			if err != nil || len(runs) == 0 {
				t.Fatal(err)
			}
			step := browserActivity(runs[len(runs)-1])
			if step.Outcome != tc.outcome || step.Status != "cancelled" {
				t.Fatal(step)
			}
		}
	}
}

// 服务意外崩溃时没有机会处理 Context。新服务不能在页面上补点一次。
func TestBrowserCrashDuringClick(t *testing.T) {
	s, c, m := fixture(t)
	dir := filepath.Dir(s.path)
	w := addWork(t, s, c, m, "chat")
	run := ToolRun{ID: "tool_interrupted", WorkID: w.ID, MemberID: m.ID, Name: "browser", CallID: "call_test", Arguments: json.RawMessage(`{"action":"click","ref":"e5"}`), Status: "running", CreatedAt: now()}
	if err := s.RecordTool(run); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if err = reopened.recordedToolRun(&run); err != nil || run.Status != "unconfirmed" || !strings.Contains(run.Result, "结果未确认") {
		t.Fatal(err, run)
	}
}

// 试运行只检查按钮能否点击。中途中断和检查完恰好停止都不能显示为点击。
func TestBrowserTrialOnStop(t *testing.T) {
	for _, status := range []string{"failed", "cancelled"} {
		step := browserActivity(ToolRun{Status: status, Arguments: json.RawMessage(`{"action":"click"}`), Result: `{"browser":{"activity":{"trial":true},"execution":"unconfirmed"}}`})
		if step.Label != "检查可操作性" || step.Outcome == "" {
			t.Fatal(step)
		}
	}
}
