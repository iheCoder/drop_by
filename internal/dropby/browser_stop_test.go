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
	config := testConfig()
	config.Browser = cfg
	e := NewEngine(s, nil, config)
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
	e.running[c.ID] = &runningWork{id: w.ID, room: c.ID, kind: w.Kind, cancel: cancel}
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

// 同一成员的个人探索、其他群研究和本群研究，均由真实调度器登记。
// 让点击处于不可提交的状态，指令抵达后再放行，核实服务器、回执、调度终态三者一致。
func TestBrowserStopScope(t *testing.T) {
	cfg, _ := browserHost(t)
	for _, spec := range []struct{ kind, which, command string }{
		{"explore", "personal", "暂停讨论"}, {"research", "other", "暂停讨论"}, {"research", "same", "暂停讨论"},
		{"research", "same", "stop_ids"}, {"revisit", "same", "research=pause"}, {"research", "same", "移出群聊"},
		{"research", "same", "停止研究"}, {"explore", "personal", "停止研究"}, {"research", "other", "停止研究"}, {"revisit", "same", "暂停讨论"}, {"revisit", "same", "停止研究"},
	} {
		t.Run(spec.which+"-"+spec.kind+"-"+spec.command, func(t *testing.T) {
			s, c, m := fixture(t)
			var peer Member
			// 另一位成员可按真人指示停止研究。更改群成员时也要保留一个仍在群里的成员。
			if spec.command == "stop_ids" || spec.command == "research=pause" || spec.command == "移出群聊" {
				peer = Member{ID: "peer", Name: "同伴", CreatedAt: now()}
				if err := s.AddMember(peer); err != nil {
					t.Fatal(err)
				}
				room, err := s.CreateConversation("控制测试", "group", []string{m.ID, peer.ID}, time.Hour)
				if err != nil {
					t.Fatal(err)
				}
				c = room
			}
			who := c
			switch spec.which {
			case "personal":
				who = Conversation{}
			case "other":
				target, err := s.CreateConversation("other", "group", []string{m.ID}, time.Hour)
				if err != nil {
					t.Fatal(err)
				}
				who = target
			}
			hold := make(chan struct{})
			var commits atomic.Int32
			enable := sync.OnceFunc(func() { close(hold) })
			site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/commit" {
					commits.Add(1)
					return
				}
				if r.URL.Path == "/release" {
					select {
					case <-hold:
					case <-r.Context().Done():
					}
					return
				}
				w.Header().Set("Content-Type", "text/html")
				fmt.Fprint(w, `<button disabled onclick="fetch('/commit',{method:'POST'})">Send</button>
        <script>fetch('/release').then(()=>document.querySelector('button').disabled=false)</script>`)
			}))
			defer site.Close()
			defer enable()
			w := addWork(t, s, who, m, spec.kind)
			config := testConfig()
			config.Browser = cfg
			var turn int
			model := modelFunc(func(ctx context.Context, msgs []ChatMessage, defs []ToolDefinition, _ bool) (ChatMessage, error) {
				turn++
				if turn == 1 {
					return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{toolCall("browser", map[string]string{"action": "goto", "url": site.URL})}}, nil
				}
				if turn == 2 {
					ref := regexp.MustCompile(`\[ref=(\w+)\]`).FindStringSubmatch(msgs[len(msgs)-1].Content)
					if len(ref) < 2 {
						return ChatMessage{}, fmt.Errorf("缺少按钮引用")
					}
					return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{toolCall("browser", map[string]string{"action": "click", "ref": ref[1], "options": `{"timeout":8000}`})}}, nil
				}
				// 暂停讨论允许研究继续，但不能把旧稿发到已经暂停的群。
				if turn == 3 && spec.which == "same" && spec.command == "暂停讨论" {
					return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{toolCall("send_message", map[string]any{"messages": []string{"不应发布"}})}}, nil
				}
				return jsonReply(map[string]string{"outcome": "ok"}), nil
			})
			e := NewEngine(s, model, config)
			defer e.browsers.close()
			ctx, cancel := context.WithTimeout(t.Context(), 16*time.Second)
			defer func() { cancel(); enable(); e.wg.Wait() }()
			e.dispatch(ctx)
			var status string
			for i := 0; i < 400; i++ {
				if err := s.db.QueryRow(`SELECT status FROM tool_runs WHERE work_id=? AND json_extract(arguments,'$.action')='click'`, w.ID).Scan(&status); err == nil && status == "running" {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			if status != "running" {
				var workstatus, why string
				s.db.QueryRow("SELECT status,result FROM work WHERE id=?", w.ID).Scan(&workstatus, &why)
				t.Fatal("点击未开始", status, workstatus, why)
			}
			time.Sleep(150 * time.Millisecond)
			switch spec.command {
			case "移出群聊":
				if _, err := s.UpdateGroup(c, GroupEdit{Revision: c.Revision, Name: c.Name, MemberIDs: []string{peer.ID}}); err != nil {
					t.Fatal(err)
				}
			case "stop_ids", "research=pause":
				// 自然语言本身不触发快捷停止。必须等指令事务真正停下该工作。
				msg := userMessage(c, "先停下这项工作吧。")
				if err := e.Submit(msg); err != nil {
					t.Fatal(err)
				}
				args := map[string]any{"source_id": msg.ID}
				if spec.command == "stop_ids" {
					args["stop_ids"] = []string{w.ID}
				} else {
					args["research"] = "pause"
				}
				receipt, err := e.Tools.Execute(ctx, c, peer, latestChatWork(t, s, c.ID), toolCall("apply_instruction", args))
				if err != nil || !strings.Contains(receipt, "applied") {
					t.Fatal(err, receipt)
				}
			default:
				if err := e.Submit(userMessage(c, spec.command)); err != nil {
					t.Fatal(err)
				}
			}
			time.AfterFunc(300*time.Millisecond, enable)
			e.wg.Wait()
			var action, workstatus, why, execution string
			if err := s.db.QueryRow(`SELECT t.status,coalesce(json_extract(t.result,'$.browser.execution'),json_extract(t.result,'$.execution'),''),w.status,w.result FROM tool_runs t JOIN work w ON w.id=t.work_id WHERE t.work_id=? AND json_extract(t.arguments,'$.action')='click'`, w.ID).Scan(&action, &execution, &workstatus, &why); err != nil {
				t.Fatal(err)
			}
			stopped := spec.which == "same" && spec.command != "暂停讨论"
			<-hold
			time.Sleep(200 * time.Millisecond)
			if stopped {
				if commits.Load() != 0 || workstatus != "stopped" || action != "cancelled" {
					t.Errorf("停止后仍提交 %d 次，工作 %s，点击 %s", commits.Load(), workstatus, action)
				}
			} else if commits.Load() != 1 || workstatus != "done" || action != "succeeded" || execution != "completed" {
				t.Errorf("应原地完成一次，实际提交 %d 次，点击 %s %s，工作 %s (%s)", commits.Load(), action, execution, workstatus, why)
			}
			if spec.which == "same" && !stopped {
				var count int
				if err := s.db.QueryRow("SELECT count(*) FROM messages WHERE conversation_id=? AND author_id=?", c.ID, m.ID).Scan(&count); err != nil || count != 0 || turn != 4 {
					t.Error("暂停后发言或研究未能继续", count, turn, err)
				}
			}
		})
	}
}

// 调度槽位可以复用，暂停修订只能随同一工作接续。不能通过再暂停一次，
// 让运行中的旧研究越过成员设置、其他指令等造成的版本变化。
func TestRunningResearchPauseRevisions(t *testing.T) {
	s, room, m := fixture(t)
	e := NewEngine(s, nil, testConfig())
	job := addWork(t, s, room, m, "research")
	other, err := s.CreateConversation("另外一个群", "group", []string{m.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	register := func(w Work) context.Context {
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		e.running[workKey(w)] = &runningWork{id: w.ID, room: w.ConversationID, kind: w.Kind, cancel: cancel}
		return ctx
	}
	research := register(job)
	chat := register(addWork(t, s, room, Member{}, "chat"))
	elsewhere := register(addWork(t, s, other, Member{}, "chat"))
	submit := func(text string) {
		t.Helper()
		if err := e.Submit(userMessage(room, text)); err != nil {
			t.Fatal(err)
		}
	}
	submit("暂停讨论")
	submit("暂停讨论")
	if chat.Err() == nil || research.Err() != nil || elsewhere.Err() != nil {
		t.Fatal("暂停范围不正确")
	}
	stale := job
	stale.ID = "previous"
	if changed, err := e.followDiscussionPause(stale, &room); err != nil || changed {
		t.Fatal("错误的工作身份", err)
	}
	if changed, err := e.followDiscussionPause(job, &room); err != nil || !changed || !room.DiscussionPaused {
		t.Fatal("未接续连续暂停", err)
	}
	if _, err = s.db.Exec("UPDATE conversations SET revision=revision+1 WHERE id=?", room.ID); err != nil {
		t.Fatal(err)
	}
	submit("暂停讨论")
	if changed, err := e.followDiscussionPause(job, &room); err != nil || changed || !errors.Is(s.checkMembership(room, m.ID), ErrStale) {
		t.Fatal("设置变化被暂停覆盖", err)
	}
	submit("停止研究")
	if research.Err() == nil || elsewhere.Err() != nil {
		t.Fatal("研究停止范围不正确")
	}
}

// 即使暂停原话已在本次生成途中确认送达，旧格式的未发稿也不能反复重排。
// 研究本人能在读到暂停及未发稿后安静完成，明确投往其他房间的正文仍可发送。
func TestResearchPausedDuringReply(t *testing.T) {
	for _, tc := range []string{"steering", "ordinary", "other-room"} {
		t.Run(tc, func(t *testing.T) {
			s, room, m := fixture(t)
			dest, err := s.CreateConversation("另一处", "direct", []string{m.ID}, time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			cfg := testConfig()
			cfg.setSteering(tc != "ordinary")
			w := addWork(t, s, room, m, "research")
			var e *Engine
			var calls int
			e = NewEngine(s, modelFunc(func(ctx context.Context, ms []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
				calls++
				if calls > 1 {
					if !strings.Contains(asJSON(ms), "未完成发布") || !strings.Contains(asJSON(ms), "来信正文") {
						return ChatMessage{}, errors.New("未保留原稿")
					}
					return jsonReply(map[string]string{"outcome": "安静完成"}), nil
				}
				msg := userMessage(room, "暂停讨论")
				if err := e.Submit(msg); err != nil {
					return ChatMessage{}, err
				}
				if tc != "ordinary" {
					ctx.Value(steeringKey{}).(*steeringInput).Applied[msg.ID] = true
				}
				out := Outcome{Outcome: "完成", Message: "来信正文"}
				if tc == "other-room" {
					out.ConversationID = dest.ID
				}
				return jsonReply(out), nil
			}), cfg)
			e.dispatch(t.Context())
			e.wg.Wait()
			job, err := s.ReadWork(room.ID, w.ID)
			if err != nil || job.Status != "done" {
				t.Fatal(job, err)
			}
			var count int
			if err := s.db.QueryRow("SELECT count(*) FROM messages WHERE author_id=? AND conversation_id=?", m.ID, room.ID).Scan(&count); err != nil || count != 0 {
				t.Fatal(count, err)
			}
			got, err := s.Messages(dest.ID, 0, -1)
			if err != nil || (tc == "other-room" && (len(got) != 1 || calls != 1)) || (tc != "other-room" && (len(got) != 0 || calls != 2)) {
				t.Fatal(got, calls, err)
			}
		})
	}
}
