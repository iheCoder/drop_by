package dropby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// 在成员的一次模型响应内连续填写和提交。用服务器收到的正文判断是否误发，
// 同时检查下一次模型输入，避免只修正界面展示而实际仍然发送。
func TestBrowserBatchSubmission(t *testing.T) {
	cfg, _ := browserHost(t)
	for _, tc := range []string{"readonly-click", "stale-enter", "ok", "explicit-tab", "correct-next-turn"} {
		t.Run(tc, func(t *testing.T) {
			posts := make(chan string, 8)
			site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "POST" {
					raw, _ := io.ReadAll(r.Body)
					posts <- string(raw)
					return
				}
				attr := "readonly"
				if r.URL.Path == "/ok" {
					attr = ""
				}
				w.Header().Set("Content-Type", "text/html")
				fmt.Fprintf(w, `<input id="draft" %s value="old draft"><button id="go">Send</button>
      <script>
      const send=()=>fetch('/send',{method:'POST',body:document.getElementById('draft').value})
      document.getElementById('go').onclick=send
      document.addEventListener('keydown',e=>{if(e.key==='Enter')send()})
      </script>`, attr)
			}))
			defer site.Close()
			s, c, m := fixture(t)
			config := testConfig()
			config.Browser = cfg
			w := addWork(t, s, c, m, "chat")
			var turn int
			var fill, send ToolCall
			model := modelFunc(func(ctx context.Context, msgs []ChatMessage, defs []ToolDefinition, _ bool) (ChatMessage, error) {
				turn++
				switch turn {
				case 1:
					return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{toolCall("browser", map[string]string{"action": "goto", "url": site.URL + "/" + tc})}}, nil
				case 2, 4:
					var rec toolReceipt
					var page struct{ Snapshot, Tab string }
					if json.Unmarshal([]byte(msgs[len(msgs)-1].Content), &rec) != nil || json.Unmarshal(rec.Result, &page) != nil || rec.Status != "succeeded" {
						return ChatMessage{}, fmt.Errorf("未取得页面 %s", msgs[len(msgs)-1].Content)
					}
					textbox := regexp.MustCompile(`textbox [^\n]*?\[ref=(\w+)\]`).FindStringSubmatch(page.Snapshot)
					button := regexp.MustCompile(`button [^\n]*?\[ref=(\w+)\]`).FindStringSubmatch(page.Snapshot)
					if len(textbox) < 2 || len(button) < 2 {
						return ChatMessage{}, fmt.Errorf("未取得输入框或按钮 %s", page.Snapshot)
					}
					click := map[string]string{"action": "click", "ref": button[1], "options": `{"timeout":1900}`}
					var batch []ToolCall
					if tc == "stale-enter" {
						batch = append(batch, toolCall("browser", map[string]string{"action": "reload"}))
						click = map[string]string{"action": "press", "key": "Enter"}
					}
					if tc == "explicit-tab" {
						click["tab"] = page.Tab
					}
					fill = toolCall("browser", map[string]string{"action": "fill", "text": "new draft", "ref": textbox[1], "options": `{"timeout":500}`})
					send = toolCall("browser", click)
					return ChatMessage{Role: "assistant", ToolCalls: append(batch, fill, send)}, nil
				default:
					var first, last toolReceipt
					if len(msgs) < 2 || msgs[len(msgs)-1].ToolCallID != send.ID || msgs[len(msgs)-2].ToolCallID != fill.ID ||
						json.Unmarshal([]byte(msgs[len(msgs)-2].Content), &first) != nil || json.Unmarshal([]byte(msgs[len(msgs)-1].Content), &last) != nil {
						return ChatMessage{}, errors.New("回执配对丢失")
					}
					if tc == "ok" || turn == 5 {
						if first.Status != "succeeded" || last.Status != "succeeded" {
							t.Error(first.Status, last.Status)
						}
					} else {
						if first.Status != "failed" || last.Status != "not_executed" || !strings.Contains(string(last.Result), fill.ID) {
							t.Errorf("填写 %s，发送 %s，回执 %s", first.Status, last.Status, last.Result)
						}
						// 角色读过失败后可换一个可填写的页面，下一批不再受前批阻断。
						if tc == "correct-next-turn" {
							return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{toolCall("browser", map[string]string{"action": "goto", "url": site.URL + "/ok"})}}, nil
						}
					}
					return jsonReply(map[string]string{"outcome": "完成"}), nil
				}
			})
			e := NewEngine(s, model, config)
			defer e.Tools.Close()
			if _, err := e.memberAction(t.Context(), c, m, w); err != nil {
				t.Fatal(err)
			}
			if tc == "ok" || tc == "correct-next-turn" {
				select {
				case data := <-posts:
					if data != "new draft" {
						t.Errorf("提交了 %q", data)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("未提交新正文")
				}
			}
			select {
			case data := <-posts:
				t.Fatalf("意外提交 %q", data)
			case <-time.After(250 * time.Millisecond):
			}
		})
	}
}

// 模型已经决定填写、查看工作和发送，服务在第一步后退出。重新打开数据库时，
// 失败或不确定的网页结果不能放行后续提交，同批无关的读取仍须真实执行并交付。
func TestBrowserBatchRecovery(t *testing.T) {
	for _, status := range []string{"failed", "running", "succeeded"} {
		t.Run(status, func(t *testing.T) {
			s, c, m := fixture(t)
			w := addWork(t, s, c, m, "chat")
			fill := toolCall("browser", map[string]string{"action": "fill", "text": "new"})
			read := toolCall("recall", map[string]string{"id": w.ID})
			press := toolCall("browser", map[string]string{"action": "press", "key": "Enter"})
			calls := []ToolCall{fill, read, press}
			cp := actionCheckpoint{ID: s.ids.New("msg"), WorkID: w.ID, MemberID: m.ID, Revision: c.Revision, ProfileRevision: m.ProfileRevision,
				Messages: []ChatMessage{{Role: "system"}, {Role: "assistant", ToolCalls: calls}}}
			if err := s.saveAction(cp); err != nil {
				t.Fatal(err)
			}
			// 动作成功后快照没取到，也不能当成填写失败，更不能重发原操作。
			result := map[string]string{"failed": `{"error":"readonly"}`, "succeeded": `{"execution":"completed","observation_error":"snapshot unavailable"}`}[status]
			if err := s.RecordTool(ToolRun{ID: "tool_first", MemberID: m.ID, WorkID: w.ID, ConversationID: c.ID, Name: "browser", CallID: fill.ID, Arguments: json.RawMessage(fill.Function.Arguments), Status: status, Result: result, CreatedAt: now()}); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Dir(s.path)
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			restored, err := OpenStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer restored.Close()
			receipts := map[string]toolReceipt{}
			config := testConfig()
			config.Browser.Enabled = true
			e := NewEngine(restored, modelFunc(func(_ context.Context, msgs []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
				for _, msg := range msgs {
					if msg.Role == "tool" {
						var rec toolReceipt
						if err := json.Unmarshal([]byte(msg.Content), &rec); err != nil {
							t.Fatal(err)
						}
						receipts[msg.ToolCallID] = rec
					}
				}
				return jsonReply(map[string]string{"outcome": "已核对"}), nil
			}), config)
			presses := 0
			e.Tools.browser = func(_ context.Context, run ToolRun) (json.RawMessage, error) {
				if run.CallID != press.ID {
					t.Fatal("重复填写")
				}
				presses++
				return json.RawMessage(`{"execution":"completed"}`), nil
			}
			if _, err := e.memberAction(t.Context(), c, m, w); err != nil {
				t.Fatal(err)
			}
			if len(receipts) != 3 || receipts[read.ID].Status != "succeeded" || !strings.Contains(string(receipts[read.ID].Result), w.ID) {
				t.Fatal(receipts)
			}
			if status == "succeeded" {
				if presses != 1 || receipts[press.ID].Status != "succeeded" {
					t.Fatal("丢失正常按键")
				}
				return
			}
			rec := receipts[press.ID]
			if presses != 0 || rec.Status != "not_executed" || !strings.Contains(string(rec.Result), fill.ID) {
				t.Fatal(presses, rec)
			}
			// 回读同一调用不能补发，且最近行动能区分未执行与网页完成。
			got, err := e.Tools.Execute(t.Context(), c, m, w, press)
			if err != nil || got != asJSON(rec) || presses != 0 {
				t.Fatal(got, err)
			}
			for _, detail := range []bool{true, false} {
				runs, err := restored.actionTools(c, activityKey{WorkID: w.ID, Member: m.ID}, detail)
				if err != nil || len(runs) == 0 {
					t.Fatal(err)
				}
				step := browserActivity(runs[len(runs)-1])
				if step.ID != rec.ID || step.Execution != "not_executed" || !strings.Contains(step.Outcome, "未执行") {
					t.Fatal(step)
				}
			}
		})
	}
}

// 页面已接到一次点击，Worker 回执与任务停止同时到达。重启后即便用户关闭了
// 浏览器，成员仍应收到上次动作的真实结果，尚未发生的操作不能借恢复而执行。
func TestBrowserDisabledOnResume(t *testing.T) {
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "chat")
	click := toolCall("browser", map[string]string{"action": "click", "ref": "form_e2"})
	next := toolCall("browser", map[string]string{"action": "press", "key": "Enter"})
	read := toolCall("recall", map[string]string{"id": w.ID})
	config := testConfig()
	config.Browser.Enabled = true
	before := NewEngine(s, modelFunc(func(context.Context, []ChatMessage, []ToolDefinition, bool) (ChatMessage, error) {
		return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{click, next, read}}, nil
	}), config)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	before.Tools.browser = func(_ context.Context, run ToolRun) (json.RawMessage, error) {
		if run.CallID != click.ID {
			t.Fatal("不应在停止后继续操作")
		}
		stop()
		return json.RawMessage(`{"execution":"completed","activity":{"target":{"name":"Publish"}}}`), ctx.Err()
	}
	if _, err := before.memberAction(ctx, c, m, w); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	var original string
	if err := s.db.QueryRow("SELECT id FROM tool_runs WHERE work_id=? AND call_id=?", w.ID, click.ID).Scan(&original); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(s.path)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	restored, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	config.Browser.Enabled = false
	receipts := map[string]toolReceipt{}
	after := NewEngine(restored, modelFunc(func(_ context.Context, msgs []ChatMessage, defs []ToolDefinition, _ bool) (ChatMessage, error) {
		for _, def := range defs {
			if def.Function.Name == "browser" {
				t.Fatal("恢复后浏览器仍然可用")
			}
		}
		for _, msg := range msgs {
			if msg.Role == "tool" {
				var rec toolReceipt
				if err := json.Unmarshal([]byte(msg.Content), &rec); err != nil {
					t.Fatal(err)
				}
				receipts[msg.ToolCallID] = rec
			}
		}
		return jsonReply(map[string]string{"outcome": "已查看上次记录"}), nil
	}), config)
	if _, err = after.memberAction(t.Context(), c, m, w); err != nil {
		t.Fatal(err)
	}
	previous := receipts[click.ID]
	if previous.ID != original || previous.Status != "cancelled" || !strings.Contains(string(previous.Result), "completed") || !strings.Contains(string(previous.Result), "Publish") {
		t.Fatalf("重启后丢失网页操作结果 %+v %s", previous, previous.Result)
	}
	var count int
	if err := restored.db.QueryRow("SELECT count(*) FROM tool_runs WHERE name='browser'").Scan(&count); err != nil ||
		count != 1 || receipts[next.ID].Status != "failed" || receipts[read.ID].Status != "succeeded" {
		t.Fatal(err, count, receipts)
	}
	// 同一编号换了参数也不能领走旧回执，换成新调用仍不能操作已关闭的浏览器。
	next.ID = click.ID
	if _, err := after.Tools.Execute(t.Context(), c, m, w, next); !errors.Is(err, errToolCallConflict) {
		t.Fatal("接受了不同操作的编号", err)
	}
}

func TestBrowserTimeoutReceipt(t *testing.T) {
	// 失败的浏览器工具也要把已读到的内容交给下一次思考，并能从工具原件找回。
	s, c, m := fixture(t)
	e := NewEngine(s, nil, testConfig())
	w := addWork(t, s, c, m, "chat")
	e.Tools.Config.Browser.Enabled = true
	e.Tools.browser = func(_ context.Context, _ ToolRun) (json.RawMessage, error) {
		return json.RawMessage(`{"execution":"unconfirmed","observed_page":{"tab":"p2","url":"https://example.org","title":"已出现","snapshot":"可继续阅读"}}`), errors.New("load timeout")
	}
	raw, err := e.Tools.Execute(t.Context(), c, m, w, toolCall("browser", map[string]string{"action": "goto", "url": "https://example.org"}))
	if err != nil || !strings.Contains(raw, "failed") || !strings.Contains(raw, "load timeout") || !strings.Contains(raw, "可继续阅读") {
		t.Fatal(raw, err)
	}
	var stored string
	if err := s.db.QueryRow("select result from tool_runs where name='browser'").Scan(&stored); err != nil || !strings.Contains(stored, "可继续阅读") {
		t.Fatal(err, stored)
	}
}

// 成员直接用作品回执打开预览。页面重建同名区域后，旧编号查不到区域，
// 不能像重建前一样交付“区域里没有匹配文字”，也不能退回全页命中外面的文字。
func TestBrowserScopedFindDelivery(t *testing.T) {
	cfg := testConfig()
	cfg.Browser, _ = browserHost(t)
	server := httptest.NewUnstartedServer(nil)
	defer server.Close()
	cfg.Address = server.Listener.Addr().String()
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "research")
	const html = `<p>区域外</p><section aria-label="目录">第一章</section>
		<button onclick="const old=document.querySelector('section');old.replaceWith(old.cloneNode(true))">重建目录</button>`
	var region string
	turn := 0
	model := modelFunc(func(_ context.Context, msgs []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		turn++
		call := func(name string, args any) ChatMessage {
			return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{toolCall(name, args)}}
		}
		if turn == 1 {
			return call("save_artifact", map[string]string{"title": "目录测试", "format": "html", "content": html}), nil
		}
		var rec toolReceipt
		if err := json.Unmarshal([]byte(msgs[len(msgs)-1].Content), &rec); err != nil {
			t.Fatal(err)
		}
		if turn != 5 && rec.Status != "succeeded" {
			t.Fatalf("第 %d 轮未收到成功回执 %s", turn, rec.Result)
		}
		switch turn {
		case 2:
			var saved struct {
				Preview string `json:"preview_url"`
			}
			if err := json.Unmarshal(rec.Result, &saved); err != nil || !strings.HasPrefix(saved.Preview, server.URL+"/") {
				t.Fatal(err, saved)
			}
			return call("browser", map[string]string{"action": "goto", "url": saved.Preview}), nil
		case 3:
			var page struct{ Snapshot string }
			if err := json.Unmarshal(rec.Result, &page); err != nil {
				t.Fatal(err)
			}
			ref := func(label string) string {
				match := regexp.MustCompile(label + ` \[ref=(\w+)\]`).FindStringSubmatch(page.Snapshot)
				if match == nil {
					t.Fatalf("未找到 %s %s", label, page.Snapshot)
				}
				return match[1]
			}
			region = ref(`region "目录"`)
			find := toolCall("browser", map[string]string{"action": "find", "ref": region, "text": "区域外"})
			click := toolCall("browser", map[string]any{"action": "click", "ref": ref(`button "重建目录"`), "snapshot": false})
			return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{find, click}}, nil
		case 4:
			if !strings.Contains(msgs[len(msgs)-2].Content, `"matches":[]`) {
				t.Fatal("有效区域未返回空结果")
			}
			return call("browser", map[string]string{"action": "find", "ref": region, "text": "区域外"}), nil
		case 5:
			if rec.Status != "failed" || !strings.Contains(string(rec.Result), region) ||
				!strings.Contains(string(rec.Result), `"execution":"not_executed"`) || strings.Contains(string(rec.Result), `"matches"`) {
				t.Fatalf("无效区域没有交付明确的失败 %s %s", rec.Status, rec.Result)
			}
			return call("read_tool_result", map[string]string{"id": rec.ID}), nil
		default:
			if !strings.Contains(string(rec.Result), "未执行区域内文字查找") {
				t.Fatalf("无法回读区域定位失败原因 %s", rec.Result)
			}
			return jsonReply(Outcome{}), nil
		}
	})
	e := NewEngine(s, model, cfg)
	defer e.Tools.Close()
	server.Config.Handler = NewHandler(e)
	server.Start()
	if _, err := e.actLocked(t.Context(), c, m, w, "检查目录"); err != nil || turn != 6 {
		t.Fatal(turn, err)
	}
}

// 从真实扩展到成员下一次请求，导航超时不自动重试，也不吞掉部分加载的正文。
func TestBrowserNavigationTimeoutDelivery(t *testing.T) {
	cfg, site := browserHost(t)
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "chat")
	config := testConfig()
	config.Browser = cfg
	turn := 0
	model := modelFunc(func(ctx context.Context, msgs []ChatMessage, defs []ToolDefinition, _ bool) (ChatMessage, error) {
		turn++
		if turn == 1 {
			return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{toolCall("browser", map[string]string{"action": "goto", "url": site.URL + "/slow", "options": `{"timeout":900}`})}}, nil
		}
		var receipt toolReceipt
		if err := json.Unmarshal([]byte(msgs[len(msgs)-1].Content), &receipt); err != nil {
			t.Fatal(err)
		}
		// 首次导航超时没有默认页。仍可通过原操作查到已经出现的网络请求，不补发 goto。
		if turn == 3 {
			if receipt.Status != "succeeded" || !strings.Contains(string(receipt.Result), site.URL+"/slow") || !strings.Contains(string(receipt.Result), `"kind":"network"`) {
				t.Fatalf("未找到导航期间的请求 %s", receipt.Result)
			}
			return jsonReply(Outcome{}), nil
		}
		for _, want := range []string{"observed_page", "unconfirmed", "已经可读", site.URL + "/slow", "Timeout"} {
			if receipt.Status != "failed" || !strings.Contains(string(receipt.Result), want) {
				t.Fatal("下一轮未收到超时现场", want, receipt.Status)
			}
		}
		return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{toolCall("browser", map[string]any{"action": "events", "since": receipt.ID, "kind": []string{"network"}})}}, nil
	})
	e := NewEngine(s, model, config)
	defer e.Tools.Close()
	if _, err := e.actLocked(t.Context(), c, m, w, "看看页面"); err != nil || turn != 3 {
		t.Fatal(turn, err)
	}
}
