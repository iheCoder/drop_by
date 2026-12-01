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

// 计数端点已经收到请求时断开连接，不能确定计数是否执行，但正式生成肯定没有发送。
// 后台下一次应领取同一工作，保留断点，只产生一次生成和一笔账。
func TestResumeExplorationAfterCountDisconnect(t *testing.T) {
	s, _, m := fixture(t)
	c, err := s.personalConversation(m.ID)
	if err != nil {
		t.Fatal(err)
	}
	w := addWork(t, s, c, m, "explore")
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
	cfg.setModelEndpoint(server.URL)
	scene := cfg.Models.Scenes[sceneExploration]
	scene.ContextTokenBudget = 1500
	cfg.Models.Scenes[sceneExploration] = scene
	if err = s.saveAction(actionCheckpoint{ID: newID("msg"), WorkID: w.ID, MemberID: m.ID, Messages: []ChatMessage{{Role: "system", Content: "个人探索"}, {Role: "user", Content: "断网前已经看过的资料" + strings.Repeat("。", 1800)}}}); err != nil {
		t.Fatal(err)
	}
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
	e.dispatch(t.Context())
	e.wg.Wait()
	if status, bills := state(); status != "pending" || bills != 0 || generations.Load() != 0 || counts.Load() == 0 {
		t.Fatalf("断线后 status=%s bills=%d count=%d gen=%d", status, bills, counts.Load(), generations.Load())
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
	var start, end string
	if err = db.QueryRow("SELECT started_at,ended_at FROM steps WHERE name='input_tokens' AND status='failed' LIMIT 1").Scan(&start, &end); err != nil {
		t.Fatal(err)
	}
	beg, _ := time.Parse(time.RFC3339Nano, start)
	fin, _ := time.Parse(time.RFC3339Nano, end)
	if fin.Sub(beg) < 20*time.Millisecond {
		t.Fatalf("计数耗时漏掉了网络等待: %s 至 %s", start, end)
	}
}

func TestPreparationDisconnectBoundaries(t *testing.T) {
	w := Work{Kind: "explore"}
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
			t.Fatalf("%v: 恢复=%v", tc.err, got)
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
	if !resumeNetworkWork(Work{Kind: "explore"}, requestEnded(err)) {
		t.Fatalf("握手断网后不能恢复同一探索: %v", err)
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
		previous = step.ID
	}
	if attempts != 3 {
		t.Fatalf("握手次数 %d", attempts)
	}
}
