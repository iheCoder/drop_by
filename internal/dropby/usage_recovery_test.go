package dropby

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"drop_by/internal/observe"

	"modernc.org/sqlite"
)

// 从测光使用的业务接口核对同一份账本，不从观测文案猜金额。
func meterForTest(t *testing.T, s *Store, cfg Config) costScope {
	t.Helper()
	rec := httptest.NewRecorder()
	NewHandler(NewEngine(s, nil, cfg)).ServeHTTP(rec, httptest.NewRequest("GET", "http://localhost/api/usage/scope?period=all", nil))
	var report costScope
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &report) != nil {
		t.Fatal(rec.Code, rec.Body.String())
	}
	return report
}

func TestSettlementSupplierResponses(t *testing.T) {
	// 所有请求经过 Responses 适配器。假供应商统计真正到达的 POST；
	// 即使返回错误，能够独立解读的用量也优先于错误状态。
	for _, tc := range []struct {
		name          string
		status        int
		body, reason  string
		estimate      int64
		unknown, free bool
	}{
		{"quota", 429, `{"error":{"code":"insufficient_quota","message":"账户余额不足"}}`, "余额不足", 0, false, true},
		{"400_without_usage", 400, `{"error":{"message":"request failed"}}`, "400", 0, false, true},
		{"400_partial_output_without_usage", 400, `{"error":{"message":"request failed"},"output":[{"type":"message"}]}`, "400", 0, false, true},
		{"400_with_usage", 400, `{"error":{"message":"request failed"},"usage":{"input_tokens":100000,"output_tokens":40000}}`, "400", 300000, false, false},
		{"400_partial_usage", 400, `{"error":{"message":"request failed"},"usage":{"input_tokens":100000}}`, "400", 0, true, false},
		{"503", 503, `{"error":{"message":"upstream unavailable"}}`, "503", 0, true, false},
		{"permission", 403, `{"error":{"message":"forbidden"}}`, "403", 0, true, false},
		{"ambiguous_429", 429, `{"error":{"message":"try again"}}`, "429", 0, true, false},
		{"truncated", 200, `{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"usage":{"input_tokens":100000,"output_tokens":40000}}`, "max_output_tokens", 300000, false, false},
		{"decode_failed", 200, `{"status":"completed","output":[3],"usage":{"input_tokens":100000,"output_tokens":40000}}`, "unmarshal", 300000, false, false},
		{"error_with_usage", 503, `{"error":{"message":"unavailable"},"usage":{"input_tokens":100000,"output_tokens":40000}}`, "503", 300000, false, false},
		{"timeout", 0, "", "超时", 0, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _ := fixture(t)
			var posts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body)
				posts.Add(1)
				if tc.name == "timeout" {
					<-r.Context().Done()
					return
				}
				if tc.status == 429 {
					w.Header().Set("Retry-After", "1")
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			cfg := testConfig()
			cfg.setModelEndpoint(srv.URL)
			client := srv.Client()
			if tc.name == "timeout" {
				client.Timeout = 100 * time.Millisecond
			}
			m := HTTPModel{Config: cfg, Store: s, Client: client}
			_, err := m.Complete(t.Context(), []ChatMessage{{Role: "user", Content: "验收"}}, nil, false)
			if err == nil || recoverableNetwork(err) || posts.Load() != 1 {
				t.Fatalf("不应恢复本次请求: %v，收到 %d 次", err, posts.Load())
			}
			report := meterForTest(t, s, cfg)
			if len(report.Issues) != 1 {
				t.Fatalf("测光缺少逐笔原因: %+v", report)
			}
			issue := report.Issues[0]
			d := report.Direct
			total, e := s.Usage()
			if e != nil || !strings.Contains(issue.Reason, tc.reason) || d.EstimateMicros != tc.estimate || d.RunningCalls != 0 ||
				(d.UnverifiedCalls == 1) != tc.unknown || (d.ReleasedCalls == 1) != tc.free || (d.EstimateCalls == 1) != (tc.estimate > 0) ||
				total.UnsettledMicros != d.UnverifiedMicros || total.CostMicros != tc.estimate+d.UnverifiedMicros {
				t.Fatalf("测光或总账不符: %+v %+v %+v", issue, d, total)
			}
			t.Logf("收到 %d 次；%s；按用量 %d 微美元，未知占用 %d，原因 %s", posts.Load(), issue.Status, d.EstimateMicros, d.UnverifiedMicros, issue.Reason)
		})
	}
}

func TestRequestTimeoutConfiguration(t *testing.T) {
	for _, tc := range []struct {
		yaml, env string
		want      time.Duration
	}{
		{"{}", "", 5 * time.Minute}, {"{}", "80s", 80 * time.Second}, {"model_request_timeout: 9m", "80s", 9 * time.Minute},
	} {
		cfg, err := decodeConfig(strings.NewReader(tc.yaml), func(k string) string {
			if k == "DROPBY_MODEL_REQUEST_TIMEOUT" {
				return tc.env
			}
			return ""
		})
		if err != nil || cfg.ModelRequestTimeout != tc.want {
			t.Fatal(cfg.ModelRequestTimeout, err)
		}
	}
}

// 子进程实际打开数据库并走 HTTPModel。用 SQLite 临时触发器让进程直接退出，
// 区分发送标记之前、供应商已收到、可信用量已持久化但汇总事务尚未提交三个窗口。
func TestSettlementCrashWorker(t *testing.T) {
	dir := os.Getenv("DROPBY_SETTLEMENT_TEST_DIR")
	if dir == "" {
		t.Skip("仅在隔离子进程中运行")
	}
	sqlite.MustRegisterScalarFunction("crash_here", 0, func(*sqlite.FunctionContext, []driver.Value) (driver.Value, error) { os.Exit(73); return nil, nil })
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := testConfig()
	cfg.setModelEndpoint(os.Getenv("DROPBY_SETTLEMENT_TEST_URL"))
	ctx := t.Context()
	phase := os.Getenv("DROPBY_SETTLEMENT_TEST_PHASE")
	if phase == "after" || phase == "after_unknown" {
		// 真正中断一项已被调度器领取的工作，重启不能再把它排队。
		tx, e := s.db.Begin()
		if e != nil {
			t.Fatal(e)
		}
		if e = insertWork(tx, Work{ID: "crash-work", Kind: "research", Instruction: "验收", Status: "running", CreatedAt: now()}); e != nil {
			t.Fatal(e)
		}
		if e = tx.Commit(); e != nil {
			t.Fatal(e)
		}
		ctx = context.WithValue(ctx, executingWorkKey{}, "crash-work")
	}
	switch os.Getenv("DROPBY_SETTLEMENT_TEST_PHASE") {
	case "before":
		_, err = s.db.Exec(`CREATE TEMP TRIGGER crash_before_send BEFORE UPDATE OF send_phase ON usage_calls BEGIN SELECT crash_here(); END`)
	case "receipt":
		_, err = s.db.Exec(`CREATE TEMP TRIGGER crash_with_receipt BEFORE UPDATE ON usage WHEN NEW.unsettled_micros < OLD.unsettled_micros BEGIN SELECT crash_here(); END`)
	}
	if err != nil {
		t.Fatal(err)
	}
	m := HTTPModel{Config: cfg, Store: s, Client: &http.Client{Timeout: 10 * time.Second}}
	if os.Getenv("DROPBY_SETTLEMENT_TEST_PHASE") == "gap" {
		// 账本刚标成可能已发，连第一次拨号都还没进行。
		m.Client.Transport = &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) { os.Exit(73); return nil, nil }}
	}
	_, err = m.Complete(ctx, []ChatMessage{{Role: "user", Content: "崩溃验收"}}, nil, false)
	if phase == "after_unknown" && err != nil {
		os.Exit(73)
	}
	t.Fatalf("未命中预期断点: %v", err)
}

func TestSettlementProcessRestart(t *testing.T) {
	for _, phase := range []string{"before", "gap", "after", "after_unknown", "receipt"} {
		t.Run(phase, func(t *testing.T) {
			dir := t.TempDir()
			var posts atomic.Int32
			arrived := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body)
				if posts.Add(1) == 1 {
					close(arrived)
				}
				if phase == "after_unknown" {
					w.WriteHeader(503)
					return
				}
				if phase == "after" {
					<-r.Context().Done()
					return
				}
				fmt.Fprint(w, `{"status":"completed","usage":{"input_tokens":100000,"output_tokens":40000}}`)
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSettlementCrashWorker$")
			child.Stdout = os.Stdout
			child.Stderr = os.Stderr
			child.Env = append(os.Environ(), "DROPBY_SETTLEMENT_TEST_DIR="+dir, "DROPBY_SETTLEMENT_TEST_URL="+server.URL, "DROPBY_SETTLEMENT_TEST_PHASE="+phase)
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			if phase == "after" {
				select {
				case <-arrived:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				if err := child.Process.Kill(); err != nil {
					t.Fatal(err)
				}
			}
			var stopped *exec.ExitError
			if err := child.Wait(); !errors.As(err, &stopped) || (phase != "after" && stopped.ExitCode() != 73) {
				t.Fatalf("子进程没有按预期停下: %v", err)
			}
			// 重启两遍，包括第二次的预算和请求数，防止重复退款或补发。
			for n := 1; n <= 2; n++ {
				s, err := OpenStore(dir)
				if err != nil {
					t.Fatal(err)
				}
				d := meterForTest(t, s, testConfig()).Direct
				usage, err := s.Usage()
				if phase == "after" || phase == "after_unknown" {
					work, e := s.ReadWork("", "crash-work")
					if e != nil || work.Status != "failed" {
						t.Fatal("旧工作被重新排队", work, e)
					}
					due, e := s.DueWorks()
					if e != nil || len(due) != 0 {
						t.Fatal(due, e)
					}
				}
				s.Close()
				if err != nil || d.RunningCalls != 0 || usage.Calls != 1 || usage.CostMicros != d.EstimateMicros+d.UnverifiedMicros {
					t.Fatal(d, usage, err)
				}
				switch phase {
				case "before":
					if d.NotSentCalls != 1 || posts.Load() != 0 || usage.CostMicros != 0 {
						t.Fatal(d, usage, posts.Load())
					}
				case "gap":
					if d.UnverifiedCalls != 1 || posts.Load() != 0 || usage.CostMicros == 0 || d.EstimateCalls != 0 {
						t.Fatal(d, usage)
					}
				case "after", "after_unknown":
					if d.UnverifiedCalls != 1 || posts.Load() != 1 || usage.CostMicros == 0 || d.EstimateCalls != 0 {
						t.Fatal(d, usage)
					}
				case "receipt":
					if d.EstimateMicros != 300000 || posts.Load() != 1 || usage.UnsettledMicros != 0 || usage.InputTokens != 100000 {
						t.Fatal(d, usage)
					}
				}
				t.Logf("重启 %d 次；供应商收到 %d；按用量 %d，未知占用 %d 微美元", n, posts.Load(), d.EstimateMicros, d.UnverifiedMicros)
			}
		})
	}
}

func TestSettlementSweepLeavesSlowCallAlone(t *testing.T) {
	s, _, _ := fixture(t)
	received, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(received)
		<-release
		fmt.Fprint(w, `{"status":"completed","usage":{"input_tokens":100000,"output_tokens":40000},"output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}`)
	}))
	defer srv.Close()
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	cfg := testConfig()
	cfg.setModelEndpoint(srv.URL)
	m := HTTPModel{Config: cfg, Store: s, Client: srv.Client()}
	done := make(chan error, 1)
	go func() {
		_, err := m.Complete(t.Context(), []ChatMessage{{Role: "user", Content: "慢响应"}}, nil, false)
		done <- err
	}()
	select {
	case <-received:
	case <-time.After(3 * time.Second):
		t.Fatal("未收到请求")
	}
	// 真实连接保持打开，仅把账本时间推回一小时；另一笔模拟处理者已离开。
	minuteAgo := time.Now().Add(-time.Minute)
	if _, err := s.db.Exec(`UPDATE usage_calls SET started_at=?`, minuteAgo.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if err := s.scanUsage(time.Now().Add(-5 * time.Minute)); err != nil {
		t.Fatal(err)
	}
	if direct := meterForTest(t, s, cfg).Direct; direct.RunningCalls != 1 || direct.EstimateCalls != 0 {
		t.Fatal(direct)
	}
	ago := time.Now().Add(-time.Hour - time.Minute)
	if _, err := s.db.Exec(`UPDATE usage_calls SET started_at=?`, ago.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	orphan, err := s.reserveBudget(t.Context(), cfg, 1000, ago, &usageCall{purpose: "model"})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.sending(orphan); err != nil {
		t.Fatal(err)
	}
	// 运行正常 Engine 调度循环，让它自行找到漏账；不启动成员行动。
	cfg.Models = modelConfig{}
	cfg.ModelRequestTimeout = 5 * time.Minute
	ctx, cancel := context.WithCancel(t.Context())
	exit := make(chan struct{})
	go func() { NewEngine(s, nil, cfg).Run(ctx); close(exit) }()
	defer func() { cancel(); <-exit }()
	stop := time.Now().Add(3 * time.Second)
	for {
		d := meterForTest(t, s, cfg).Direct
		if d.RunningCalls == 1 && d.UnverifiedCalls == 1 && d.EstimateCalls == 0 {
			break
		}
		if time.Now().After(stop) {
			t.Fatal(d)
		}
		time.Sleep(10 * time.Millisecond)
	}
	unblock()
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	d := meterForTest(t, s, cfg).Direct
	if d.RunningCalls != 0 || d.UnverifiedMicros != 1000 || d.EstimateMicros != 300000 {
		t.Fatal(d)
	}
	t.Logf("相同账龄：漏账暂占 %d 微美元；活请求等到响应后按用量 %d 微美元", d.UnverifiedMicros, d.EstimateMicros)
}

// 故意让拨号始终失败，核对每一笔独立预留是否释放，以及调度器是否仍会重新排队。
func TestSettlementRetryStopsAtExistingLimit(t *testing.T) {
	s, _, _ := fixture(t)
	cfg := testConfig()
	var attempts atomic.Int32
	client := &http.Client{Transport: &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
		attempts.Add(1)
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	}}}
	m := HTTPModel{Config: cfg, Store: s, Client: client}
	_, err := m.Complete(t.Context(), []ChatMessage{{Role: "user", Content: "验收"}}, nil, false)
	d := meterForTest(t, s, cfg).Direct
	if err == nil || recoverableNetwork(err) || attempts.Load() != 3 || d.NotSentCalls != 3 || d.RunningCalls+d.EstimateCalls+d.UnverifiedCalls != 0 {
		t.Fatal(err, attempts.Load(), d)
	}
	t.Logf("总共拨号 %d 次；释放 %d 笔；按用量和未知占用均为零", attempts.Load(), d.NotSentCalls)
}

func TestSettlementLateReceiptKeepsOriginalBudget(t *testing.T) {
	s, _, _ := fixture(t)
	cfg := testConfig()
	week, _ := budgetWeek(time.Now())
	at := week.Add(-time.Minute)
	ctx := context.WithValue(t.Context(), autonomyKey{}, "previous-week")
	r, err := s.reserveBudget(ctx, cfg, 1000000, at, &usageCall{purpose: "research", root: "previous-week"})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.sending(r); err != nil {
		t.Fatal(err)
	}
	s.finishUsageCall(r, "等待服务响应超时", true)
	// 确认请求编号后才提供回执；让扫描和重复回执同时到达。
	receipt := usageReceipt{Cost: 300000, Tokens: responseUsage{InputTokens: 100000, OutputTokens: 40000}}
	start := make(chan struct{})
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		go func(scan bool) {
			<-start
			if scan {
				errs <- s.scanUsage(time.Now())
			} else {
				errs <- s.recordReceipt(r, receipt, "")
			}
		}(i%2 == 0)
	}
	close(start)
	for range 4 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	var cost, autonomous, unknown, input, output int
	if err = s.db.QueryRow(`SELECT cost_micros,autonomous_cost_micros,unsettled_micros,input_tokens,output_tokens FROM usage WHERE day=?`, r.day).Scan(&cost, &autonomous, &unknown, &input, &output); err != nil {
		t.Fatal(err)
	}
	current, err := s.Usage()
	if err != nil || cost != 300000 || autonomous != cost || unknown != 0 || input != 100000 || output != 40000 || current.CostMicros != 0 {
		t.Fatal(cost, autonomous, unknown, input, output, current, err)
	}
	t.Logf("原周自主账 $1 转为 $0.30，本周 %d 微美元；输入输出仅入账一次", current.CostMicros)
}

func TestSettlementMeterBrowser(t *testing.T) {
	var chrome string
	for _, name := range []string{"chromium", "google-chrome", "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"} {
		if path, err := exec.LookPath(name); err == nil {
			chrome = path
			break
		}
	}
	if chrome == "" {
		t.Skip("未安装 Chromium 或 Chrome")
	}
	s, room, _ := fixture(t)
	cfg := testConfig()
	// 真实适配器、真实业务接口和测光代理，只替换收费供应商。
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(503)
		fmt.Fprint(w, `{"error":{"message":"temporarily unavailable"}}`)
	}))
	defer server.Close()
	cfg.setModelEndpoint(server.URL)
	m := HTTPModel{Config: cfg, Store: s, Client: server.Client()}
	_, err := m.Complete(withUsageCall(t.Context(), usageCall{room: room.ID}), []ChatMessage{{Role: "user", Content: "验收"}}, nil, false)
	if err == nil {
		t.Fatal("503 未返回错误")
	}
	chat := httptest.NewServer(NewHandler(NewEngine(s, nil, cfg)))
	defer chat.Close()
	t.Setenv("OBSERVE_CHAT", chat.URL)
	path := filepath.Join(t.TempDir(), "observe.sqlite")
	log, err := observe.OpenLog(path)
	if err != nil {
		t.Fatal(err)
	}
	go log.Serve()
	defer log.Close()
	t.Setenv("OBSERVE_DB", path)
	meter := httptest.NewServer(observe.NewHandler())
	defer meter.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	body, err := exec.CommandContext(ctx, chrome, "--headless", "--disable-background-networking", "--user-data-dir="+t.TempDir(), "--virtual-time-budget=5000", "--dump-dom", meter.URL).Output()
	for _, label := range []string{"按用量估算", "用量未知，暂占", "服务请求失败：HTTP 503 temporarily unavailable"} {
		if err != nil || !strings.Contains(string(body), label) {
			t.Fatalf("测光页面缺少 %q：%v，DOM %s", label, err, body)
		}
	}
}

func TestSettlementTemporaryRateLimitWaits(t *testing.T) {
	s, _, _ := fixture(t)
	cfg := testConfig()
	arrivals := make(chan time.Time, 2)
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrivals <- time.Now()
		if posts.Add(1) == 1 {
			// 2 秒长于第一次默认退避；核对程序确实尊重假供应商的等待时间。
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(429)
			fmt.Fprint(w, `{"error":{"code":"rate_limit_exceeded","message":"short-term rate limit"}}`)
			return
		}
		fmt.Fprint(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":10,"output_tokens":2}}`)
	}))
	defer srv.Close()
	cfg.setModelEndpoint(srv.URL)
	m := HTTPModel{Config: cfg, Store: s, Client: srv.Client()}
	_, err := m.Complete(t.Context(), []ChatMessage{{Role: "user", Content: "限流验收"}}, nil, false)
	if err != nil || posts.Load() != 2 {
		t.Fatal(err, posts.Load())
	}
	first, second := <-arrivals, <-arrivals
	d := meterForTest(t, s, cfg).Direct
	if second.Sub(first) < 2*time.Second || d.ReleasedCalls != 1 || d.EstimateCalls != 1 || d.UnverifiedCalls != 0 || d.EstimateMicros != 20 {
		t.Fatal(second.Sub(first), d)
	}
	t.Logf("供应商指定 2 秒，实测 %v；首笔释放，第二笔 %d 微美元", second.Sub(first), d.EstimateMicros)
}
