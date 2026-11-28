package dropby

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"drop_by/internal/observe"
)

// 经过真实配置、成员行动、SQLite 窗口和 Responses HTTP 编码；模拟端点
// 只控制 token 计数与模型输出。每个场景重建 Engine，避免内存状态掩盖恢复错误。
func TestWindowThresholdsAcrossMemberActions(t *testing.T) {
	s, room, member := fixture(t)
	var before, after, compacts, generations atomic.Int32
	var sent atomic.Value
	const hint = "当前工作窗口已占可用输入容量的 "
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/responses/input_tokens":
			tokens := before.Load()
			if compacts.Load() > 0 {
				tokens = after.Load()
			}
			if strings.Contains(string(raw), hint) {
				tokens += 10
			}
			fmt.Fprintf(w, `{"input_tokens":%d}`, tokens)
		case "/responses/compact":
			if strings.Contains(string(raw), hint) {
				t.Error("提醒进入了压缩材料")
			}
			n := compacts.Add(1)
			fmt.Fprintf(w, `{"output":[{"type":"compaction","encrypted_content":"compact-%d"}],"usage":{"input_tokens":9000,"output_tokens":7}}`, n)
		case "/responses":
			generations.Add(1)
			sent.Store(string(raw))
			io.WriteString(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"{}"}]}],"usage":{"input_tokens":5000,"output_tokens":5}}`)
		default:
			t.Errorf("意外请求 %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	cfg := testConfig()
	cfg.setModelEndpoint(server.URL)
	cfg.setSteering(false)
	cfg.editScenes(modelScenes[:], func(s *modelSettings) { s.ContextTokenBudget = 10400; s.setOutputLimit(400) })
	path := filepath.Join(t.TempDir(), "observe.sqlite")
	log, err := observe.OpenLog(path)
	if err != nil {
		t.Fatal(err)
	}
	go log.Serve()
	defer log.Close()
	for i, test := range []struct {
		issue                   string
		before, after           int32
		wantHint                string
		wantCompact, wantStreak int
		wantError               bool
	}{
		{"逐句核对公告", 4000, 0, "", 0, 0, false},
		{"换个话题聊晚饭", 5400, 0, "", 0, 0, false},
		{"再问一句", 5500, 0, "55.0%", 0, 0, false},
		{"再问两句", 5700, 0, "", 0, 0, false},
		{"继续逐句校对", 6000, 0, "60.0%", 0, 0, false},
		{"从系统线回落", 9000, 8400, "84.0%", 1, 0, false},
		{"下一轮再过线", 8600, 8600, "", 1, 1, false},
		{"回到系统线下就清零", 8000, 0, "", 0, 0, false},
		{"首次仍在线上", 9300, 8900, "89.0%", 1, 1, false},
		{"第二次仍在线上", 9100, 8700, "", 1, 2, false},
		{"第三次仍在线上", 9000, 8600, "", 1, 3, true},
		{"新材料压到线下可以恢复", 8900, 8400, "", 1, 0, false},
		{"低于阈值后解除", 8400, 0, "", 0, 0, false},
	} {
		// 每一轮确实有新的已读材料。旧公告在提醒线上允许一直保留。
		msg := userMessage(room, test.issue)
		if err := s.Publish(msg, room.Revision); err != nil {
			t.Fatal(err)
		}
		work := addWork(t, s, room, member, "chat")
		work.SourceID = msg.ID
		before.Store(test.before)
		after.Store(test.after)
		compacts.Store(0)
		generations.Store(0)
		sent.Store("")
		e := NewEngine(s, &HTTPModel{Config: cfg, Store: s, Client: server.Client()}, cfg)
		ctx := observe.WithTrace(t.Context(), log, fmt.Sprint(i))
		_, err := e.memberAction(ctx, room, member, work)
		if (err != nil) != test.wantError || (test.wantError && !errors.Is(err, ErrContextCapacity)) {
			t.Fatalf("%s 错误 %v", test.issue, err)
		}
		if int(compacts.Load()) != test.wantCompact || (!test.wantError && generations.Load() != 1) || (test.wantError && generations.Load() != 0) {
			t.Fatalf("%s 压缩/生成 %d/%d", test.issue, compacts.Load(), generations.Load())
		}
		raw := sent.Load().(string)
		if n := strings.Count(raw, hint); (test.wantHint == "" && n != 0) || (test.wantHint != "" && (n != 1 || !strings.Contains(raw, hint+test.wantHint+"。请判断现在使用 organize_context，能否为后续对话省下输入开销，或减少无关内容的干扰。"))) {
			t.Fatalf("%s 提醒不符", test.issue)
		}
		if test.wantHint != "" {
			var request struct{ Input []json.RawMessage }
			if err = json.Unmarshal([]byte(raw), &request); err != nil || len(request.Input) == 0 || !strings.Contains(string(request.Input[len(request.Input)-1]), hint) {
				t.Fatalf("%s 提醒不在请求尾部", test.issue)
			}
		}
		window, err := s.loadWorkingContext(room.ID, member.ID)
		if err != nil {
			t.Fatal(err)
		}
		if window.Pressure.Consecutive != test.wantStreak || strings.Contains(asJSON(window.Messages), hint) || strings.Contains(raw, "handled_history") {
			t.Fatalf("%s 状态 %v", test.issue, window.Pressure)
		}
		if test.wantError {
			cp, err := s.loadAction(work.ID, member.ID)
			if err != nil || cp.Pressure.Consecutive != test.wantStreak {
				t.Fatalf("错误断点未保存 %v %v", cp.Pressure, err)
			}
			// 原样重试只应看到同一次失败；既不能再压，也不能发起生成。
			compacts.Store(0)
			before.Store(test.after)
			_, err = e.memberAction(ctx, room, member, work)
			if !errors.Is(err, ErrContextCapacity) || compacts.Load() != 0 || generations.Load() != 0 {
				t.Fatalf("原样重试重复执行 %d %d %v", compacts.Load(), generations.Load(), err)
			}
		}
	}
	// 7 是压缩端点报告的输出量。测光须给出实际下一请求的 8,600、
	// 剩余 1,400 和连续三次，且与本次压缩关联。
	log.Sync()
	db, err := observe.OpenRead(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var count int
	err = db.QueryRow(`SELECT count(*) FROM steps s JOIN snapshots p ON p.step_id=s.id WHERE s.name='compact_capacity' AND s.parent_id<>'' AND s.status='failed' AND json_extract(p.output,'$.after_tokens')=8600 AND json_extract(p.output,'$.remaining_tokens')=1400 AND json_extract(p.output,'$.consecutive')=3`).Scan(&count)
	if err != nil || count != 1 {
		t.Fatal("测光容量", count, err)
	}
}

// 压缩已付费，后置计数请求故障。丢弃 Engine 后必须从原生返回续接，
// 在恢复时只记一次；另外一个成员的窗口不继承本人的计数。
func TestPressureResumesUncountedCompaction(t *testing.T) {
	s, room, member := fixture(t)
	work := addWork(t, s, room, member, "chat")
	if _, err := s.db.Exec("INSERT INTO working_contexts(conversation_id,member_id,seen,messages) VALUES(?,?,0,?)", room.ID, member.ID, asJSON([]ChatMessage{{Role: "user", Content: "需要核对的旧材料"}})); err != nil {
		t.Fatal(err)
	}
	var compacts, generations atomic.Int32
	var interrupt atomic.Bool
	interrupt.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/responses/input_tokens":
			if compacts.Load() > 0 && interrupt.Load() {
				http.Error(w, "count interrupted", 400)
				return
			}
			io.WriteString(w, `{"input_tokens":8800}`)
		case "/responses/compact":
			compacts.Add(1)
			io.WriteString(w, `{"output":[{"type":"compaction","encrypted_content":"resume-state"}],"usage":{"input_tokens":8000,"output_tokens":19}}`)
		case "/responses":
			raw, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(raw), "resume-state") {
				t.Error("没有复用压缩成果")
			}
			generations.Add(1)
			io.WriteString(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"{}"}]}],"usage":{"input_tokens":8800,"output_tokens":5}}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	cfg := testConfig()
	cfg.setModelEndpoint(server.URL)
	cfg.setSteering(false)
	cfg.editScenes(modelScenes[:], func(s *modelSettings) { s.ContextTokenBudget = 10400; s.setOutputLimit(400) })
	act := func() error {
		e := NewEngine(s, &HTTPModel{Config: cfg, Store: s, Client: server.Client()}, cfg)
		_, err := e.memberAction(t.Context(), room, member, work)
		return err
	}
	if err := act(); err == nil {
		t.Fatal("计数故障应保留现场")
	}
	cp, err := s.loadAction(work.ID, member.ID)
	if err != nil || cp.Pressure.PendingBefore != 8800 || cp.Pressure.Consecutive != 0 {
		t.Fatal(cp.Pressure, err)
	}
	interrupt.Store(false)
	if err := act(); err != nil {
		t.Fatal(err)
	}
	win, err := s.loadWorkingContext(room.ID, member.ID)
	if err != nil || win.Pressure.PendingBefore != 0 || win.Pressure.Consecutive != 1 || compacts.Load() != 1 || generations.Load() != 1 {
		t.Fatalf("恢复结果 %+v / %d / %d / %v", win.Pressure, compacts.Load(), generations.Load(), err)
	}
	for _, scope := range [][2]string{{room.ID, "other"}, {room.ID + "-other", member.ID}} {
		other, err := s.loadWorkingContext(scope[0], scope[1])
		if err != nil || other.Pressure != (windowPressure{}) {
			t.Fatal("窗口串线", other.Pressure, err)
		}
	}
}

// 两张已有表就地升级。旧行动的原话、已读位置与路由仍可恢复，新增计数从零开始。
func TestWindowPressureUpgradeAndConfig(t *testing.T) {
	cfg, err := decodeConfig(strings.NewReader("context_window:\n  reminder_percent: 47.5\n  reminder_growth_points: 2.5\n  compact_percent: 82\n  max_consecutive_compactions: 2\n"), func(string) string { return "" })
	if err != nil || cfg.Window != (windowPolicy{47.5, 2.5, 82, 2}) {
		t.Fatalf("配置未生效 %+v %v", cfg.Window, err)
	}
	oldCfg, err := decodeConfig(strings.NewReader("context_window: {}\n"), func(string) string { return "" })
	if err != nil || oldCfg.Window != defaultWindowPolicy() {
		t.Fatal("旧配置未继承默认值", err)
	}
	s, room, m := fixture(t)
	work := addWork(t, s, room, m, "chat")
	msg := []ChatMessage{{Role: "user", Content: "升级前的原话"}}
	if err := s.saveAction(actionCheckpoint{ID: "legacy", WorkID: work.ID, MemberID: m.ID, Seen: 7, Messages: msg, RouteOrder: []string{"original"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("INSERT INTO working_contexts(conversation_id,member_id,seen,messages) VALUES(?,?,7,?)", room.ID, m.ID, asJSON(msg)); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"working_contexts", "action_checkpoints"} {
		if _, err := s.db.Exec("ALTER TABLE " + table + " DROP COLUMN window_pressure"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.initWindowColumns(); err != nil {
		t.Fatal(err)
	}
	win, err := s.loadWorkingContext(room.ID, m.ID)
	if err != nil || win.Seen != 7 || win.Pressure != (windowPressure{}) || len(win.Messages) != 1 || win.Messages[0].Content != msg[0].Content {
		t.Fatal("旧窗口", win, err)
	}
	cp, err := s.loadAction(work.ID, m.ID)
	if err != nil || cp.Seen != 7 || cp.Pressure != (windowPressure{}) || cp.Messages[0].Content != msg[0].Content || len(cp.RouteOrder) != 1 || cp.RouteOrder[0] != "original" {
		t.Fatal("旧断点", cp, err)
	}
}

// 单份当前公告确实超过硬上限时，实际下一请求包含对应原文入口。
// 成员只取要核对的最后一句，原来的正文不会跟着这一页再次进入请求。
func TestHardLimitChatSourceReopensRequestedPage(t *testing.T) {
	s, room, m := fixture(t)
	w := addWork(t, s, room, m, "chat")
	prefix := strings.Repeat("公告", 6000)
	tail := "本公告未披露原因。"
	msg := userMessage(room, prefix+tail)
	if err := s.Publish(msg, room.Revision); err != nil {
		t.Fatal(err)
	}
	w.SourceID = msg.ID
	var turns atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		switch r.URL.Path {
		case "/responses/input_tokens":
			n := 3000
			if strings.Contains(body, prefix) {
				n = 16000
			}
			fmt.Fprintf(out, `{"input_tokens":%d}`, n)
		case "/responses":
			if strings.Contains(body, prefix) || !strings.Contains(body, msg.ID) {
				t.Error("没有按来源换出超长公告")
			}
			if turns.Add(1) == 1 {
				if !strings.Contains(body, "body_reference") {
					t.Error("缺少分段回读说明")
				}
				args := asJSON(map[string]any{"id": msg.ID, "offset": 12000, "length": 20})
				fmt.Fprintf(out, `{"status":"completed","output":[{"type":"function_call","call_id":"last_line","name":"recall","arguments":%q}],"usage":{"input_tokens":3000,"output_tokens":30}}`, args)
			} else {
				if !strings.Contains(body, tail) {
					t.Error("下一次实际请求没有回读到的原句")
				}
				io.WriteString(out, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"{}"}]}],"usage":{"input_tokens":3000,"output_tokens":3}}`)
			}
		default:
			t.Errorf("只有当前来源超限，无需原生压缩 %s", r.URL.Path)
			out.WriteHeader(404)
		}
	}))
	defer server.Close()
	cfg := testConfig()
	cfg.setSteering(false)
	cfg.setModelEndpoint(server.URL)
	cfg.editScenes(modelScenes[:], func(s *modelSettings) { s.ContextTokenBudget = 10400; s.setOutputLimit(400) })
	e := NewEngine(s, &HTTPModel{Config: cfg, Store: s, Client: server.Client()}, cfg)
	if _, err := e.memberAction(t.Context(), room, m, w); err != nil || turns.Load() != 2 {
		t.Fatal(turns.Load(), err)
	}
}
