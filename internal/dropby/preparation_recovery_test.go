package dropby

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"drop_by/internal/dropby/model"
	"drop_by/internal/dropby/upstream"
	"drop_by/internal/observe"
)

// 两个间隔独立取值，旧配置不填聊天间隔也能得到三分钟的默认值。
func TestChatRetryIntervalConfiguration(t *testing.T) {
	for _, tc := range []struct {
		yaml, env     string
		chat, explore time.Duration
	}{
		{"{}", "", 3 * time.Minute, 30 * time.Minute},
		{"explore_interval: 40m", "45s", 45 * time.Second, 40 * time.Minute},
		{"chat_retry_interval: 2m", "45s", 2 * time.Minute, 30 * time.Minute},
	} {
		cfg, err := decodeConfig(strings.NewReader(tc.yaml), func(k string) string {
			if k == "DROPBY_CHAT_RETRY_INTERVAL" {
				return tc.env
			}
			return ""
		})
		if err != nil || cfg.ChatRetryInterval != tc.chat || cfg.ExploreInterval != tc.explore {
			t.Fatalf("配置 %q: chat=%s explore=%s err=%v", tc.yaml, cfg.ChatRetryInterval, cfg.ExploreInterval, err)
		}
	}
}

// 计数端点已经收到请求时断开连接，不能确定计数是否执行，但正式生成肯定没有发送。
// 后台下一次应领取同一工作，保留断点，只产生一次生成和一笔账。
func TestResumeAfterCountDisconnect(t *testing.T) {
	for _, kind := range []string{"explore", "chat"} {
		t.Run(kind, func(t *testing.T) { testCountDisconnect(t, kind) })
	}
}

func testCountDisconnect(t *testing.T, kind string) {
	s, _, m := fixture(t)
	var w Work
	var err error
	sceneName := sceneExploration
	if kind == "chat" {
		// 从真人消息创建工作，覆盖没有指定 member_id 的普通私聊。
		sceneName = sceneChat
		c, err := s.CreateConversation(m.Name, "direct", []string{m.ID}, 0)
		if err != nil {
			t.Fatal(err)
		}
		msg := userMessage(c, "断网前已经看过的资料"+strings.Repeat("。", 1800))
		if err = s.AddUserMessage(msg, time.Hour); err != nil {
			t.Fatal(err)
		}
		if err = s.db.QueryRow("SELECT id FROM work WHERE source_id=?", msg.ID).Scan(&w.ID); err != nil {
			t.Fatal(err)
		}
	} else {
		c, err := s.personalConversation(m.ID)
		if err != nil {
			t.Fatal(err)
		}
		w = addWork(t, s, c, m, "explore")
	}
	var down atomic.Bool
	down.Store(true)
	var counts, generations atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/responses/input_tokens" {
			counts.Add(1)
			if down.Load() {
				time.Sleep(20 * time.Millisecond)
				conn, _, err := out.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				conn.Close()
				return
			}
			fmt.Fprint(out, `{"input_tokens":100}`)
			return
		}
		if r.URL.Path != "/responses" {
			http.NotFound(out, r)
			return
		}
		generations.Add(1)
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), "断网前已经看过的资料") {
			t.Error("恢复后丢失原断点")
		}
		fmt.Fprint(out, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"{}"}]}],"usage":{"input_tokens":100,"output_tokens":6}}`)
	}))
	defer server.Close()
	cfg := testConfig()
	// 用非默认间隔验证调度器确实读取了各自配置。
	cfg.ChatRetryInterval = 90 * time.Second
	cfg.ExploreInterval = 17 * time.Minute
	cfg.setModelEndpoint(server.URL)
	scene := cfg.Models.Scenes[sceneName]
	scene.ContextTokenBudget = 1500
	cfg.Models.Scenes[sceneName] = scene
	if kind == "explore" {
		if err = s.saveAction(actionCheckpoint{ID: newID("msg"), WorkID: w.ID, MemberID: m.ID, Messages: []ChatMessage{{Role: "system", Content: "个人探索"}, {Role: "user", Content: "断网前已经看过的资料" + strings.Repeat("。", 1800)}}}); err != nil {
			t.Fatal(err)
		}
	}
	cfg.setSteering(false)
	path := filepath.Join(t.TempDir(), "observe.sqlite")
	log, err := observe.OpenLog(path)
	if err != nil {
		t.Fatal(err)
	}
	go log.Serve()
	e := NewEngine(s, &HTTPModel{Config: cfg, Store: s, Client: server.Client()}, cfg)
	e.Observe = log
	t.Cleanup(func() {
		if e.Observe != nil {
			log.Close()
		}
	})
	state := func() (string, int) {
		t.Helper()
		var status string
		var bills int
		if err := s.db.QueryRow("SELECT status,(SELECT count(*) FROM usage_calls) FROM work WHERE id=?", w.ID).Scan(&status, &bills); err != nil {
			t.Fatal(err)
		}
		return status, bills
	}
	before := time.Now()
	e.dispatch(t.Context())
	e.wg.Wait()
	if status, bills := state(); status != "pending" || bills != 0 || generations.Load() != 0 || counts.Load() == 0 {
		t.Fatalf("断线后 status=%s bills=%d count=%d gen=%d", status, bills, counts.Load(), generations.Load())
	}
	// 直接核对数据库中原工作的到期时间，再提前到期模拟调度，避免测试真的等待数分钟。
	wait := cfg.ExploreInterval
	if kind == "chat" {
		wait = cfg.ChatRetryInterval
	}
	var due int64
	if err = s.db.QueryRow("SELECT due_at FROM work WHERE id=?", w.ID).Scan(&due); err != nil {
		t.Fatal(err)
	}
	if due < before.Add(wait).UnixMilli() || due > time.Now().Add(wait).UnixMilli() {
		t.Fatalf("%s 断线后预计等待 %s，实际到期 %v", kind, wait, time.UnixMilli(due))
	}
	if _, err = s.loadAction(w.ID, m.ID); err != nil {
		t.Fatal("等待期间丢了断点", err)
	}
	down.Store(false)
	if _, err = s.db.Exec("UPDATE work SET due_at=0 WHERE id=?", w.ID); err != nil {
		t.Fatal(err)
	}
	e.dispatch(t.Context())
	e.wg.Wait()
	if status, bills := state(); status != "done" || bills != 1 || generations.Load() != 1 {
		t.Fatalf("恢复后 status=%s bills=%d gen=%d", status, bills, generations.Load())
	}
	log.Close()
	e.Observe = nil
	db, err := observe.OpenRead(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var start, end, detail string
	if err = db.QueryRow("SELECT started_at,ended_at,cast(output as text) FROM steps JOIN snapshots ON step_id=id WHERE name='input_tokens' AND status='failed' LIMIT 1").Scan(&start, &end, &detail); err != nil {
		t.Fatal(err)
	}
	// 断开时系统可能返回 EOF 或 TCP reset，测光需要保留实际原因和端点。
	if !strings.Contains(detail, server.Listener.Addr().String()) || !strings.Contains(detail, "已写出请求") || (!strings.Contains(detail, "EOF") && !strings.Contains(detail, "reset")) {
		t.Fatalf("计数连接记录不完整: %s", detail)
	}
	beg, _ := time.Parse(time.RFC3339Nano, start)
	fin, _ := time.Parse(time.RFC3339Nano, end)
	if fin.Sub(beg) < 20*time.Millisecond {
		t.Fatalf("计数耗时漏掉了网络等待: %s 至 %s", start, end)
	}
}

func TestPreparationDisconnectBoundaries(t *testing.T) {
	for _, w := range []Work{{Kind: "explore"}, {Kind: "chat", ConversationID: "room"}} {
		for _, tc := range []struct {
			err   error
			retry bool
		}{
			{requestEnded(upstream.BeforeGeneration(fmt.Errorf("握手失败: %w", io.EOF))), true},
			{requestEnded(io.EOF), false}, // 正式生成已经发出，回执未知。
			{upstream.BeforeGeneration(context.Canceled), false},
			{upstream.BeforeGeneration(&requestFailure{Status: 401}), false},
			{upstream.BeforeGeneration(errors.New("无效的输入计数")), false},
		} {
			if got := resumeNetworkWork(w, tc.err); got != tc.retry {
				t.Fatalf("%s %v: 恢复=%v", w.Kind, tc.err, got)
			}
		}
	}
}

// 握手与发送 response.create 之间的边界决定能否恢复。让实际 WebSocket
// 客户端三次都在握手等待后断线，核对各自耗时以及没有生成账单。
func TestWebSocketPreparationRetriesKeepTiming(t *testing.T) {
	s, _, _ := fixture(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(20 * time.Millisecond)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		conn.Close()
	}))
	defer server.Close()
	cfg := testConfig()
	cfg.setModelEndpoint(server.URL)
	httpModel := &HTTPModel{Config: cfg, Store: s, Client: server.Client()}
	m, err := httpModel.newModelCall(cfg.Models.route(sceneExploration))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "observe.sqlite")
	log, err := observe.OpenLog(path)
	if err != nil {
		t.Fatal(err)
	}
	go log.Serve()
	run := log.BeginRun(observe.Run{WorkID: "handshake-test"})
	ctx := observe.WithTrace(t.Context(), log, run)
	_, err = m.backend.(model.SteeringSession).Steer(ctx, []byte("{}"), 0, &model.SteeringInput{}, nil, m.steeringHooks(ctx))
	log.Close()
	if !resumeNetworkWork(Work{Kind: "explore"}, requestEnded(err)) || !resumeNetworkWork(Work{Kind: "chat"}, requestEnded(err)) {
		t.Fatalf("握手断网后不能恢复原工作: %v", err)
	}
	var calls int
	if err = s.db.QueryRow("SELECT count(*) FROM usage_calls").Scan(&calls); err != nil || calls != 0 {
		t.Fatalf("握手期间产生了生成账单: %d %v", calls, err)
	}
	db, err := observe.OpenRead(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	steps, err := observe.ListSteps(db, run)
	if err != nil {
		t.Fatal(err)
	}
	previous := ""
	attempts := 0
	for _, step := range steps {
		if step.Name != "websocket" {
			continue
		}
		attempts++
		begin, _ := time.Parse(time.RFC3339Nano, step.StartedAt)
		end, _ := time.Parse(time.RFC3339Nano, step.EndedAt)
		if step.RetryOf != previous || step.Attempt != attempts || step.Status != "failed" || end.Sub(begin) < 20*time.Millisecond {
			t.Fatalf("握手尝试或耗时有误: %+v", step)
		}
		var detail string
		if err := db.QueryRow("SELECT cast(output as text) FROM snapshots WHERE step_id=?", step.ID).Scan(&detail); err != nil || !strings.Contains(detail, "原因=EOF") {
			t.Fatalf("握手错误未保留: %s %v", detail, err)
		}
		previous = step.ID
	}
	if attempts != 3 {
		t.Fatalf("握手次数 %d", attempts)
	}
}
