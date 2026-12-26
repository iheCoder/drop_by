package dropby

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// 从实际 WebRTC 创建请求核对身份与音色，模拟控制通道返回累计用量、转写和最终回执。
// 即使人在别的场景行动，拨号也无需取得成员锁，挂断不生成聊天工作。
func TestVoiceDirect(t *testing.T) {
	s, group, m := fixture(t)
	c, err := s.CreateConversation(m.Name, "direct", []string{m.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	var sessionBodies = make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-only" {
			t.Error("没有使用配置的接入点凭据")
		}
		switch r.URL.Path {
		case "/live/sessions":
			var body struct {
				Session   json.RawMessage
				Transport struct{ Type, SDP string }
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Transport.Type != "webrtc" || body.Transport.SDP != "offer" {
				t.Error("未传递浏览器的 offer", err)
			}
			sessionBodies <- string(body.Session)
			w.WriteHeader(201)
			fmt.Fprint(w, `{"session":{"id":"live_1"},"transport":{"type":"webrtc","sdp":"answer"}}`)
		case "/live/sessions/live_1/attach":
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.CloseNow()
			for _, event := range []string{
				`{"type":"session.usage.updated","usage":{"seconds":15}}`,
				`{"type":"session.input_transcript.delta","delta":"这句是电话原话"}`,
				`{"type":"session.closed","reason":"close_requested","usage":{"seconds":22}}`,
			} {
				if err := conn.Write(t.Context(), websocket.MessageText, []byte(event)); err != nil {
					t.Error(err)
					return
				}
			}
		default:
			t.Errorf("额外请求 %s", r.URL)
		}
	}))
	defer server.Close()
	cfg := testConfig()
	cfg.Voice = voiceSettings{Provider: "live", SpeechEagerness: "low"}
	cfg.Models.Providers["live"] = modelProvider{BaseURL: server.URL, apiKey: "test-only"}
	engine := NewEngine(s, nil, cfg)
	handler := NewHandler(engine)
	unlock, err := engine.lockMember(t.Context(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if r := preferenceRequest(handler, "PATCH", "/api/members/"+m.ID, map[string]string{"voice": "tanyang"}); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	saved, err := s.Member(m.ID)
	if err != nil || saved.Voice != "tanyang" || saved.ProfileRevision != m.ProfileRevision || saved.Profile != m.Profile {
		t.Fatal("音色写入影响了角色", saved, err)
	}
	if r := preferenceRequest(handler, "POST", "/api/conversations/"+group.ID+"/voice", map[string]string{"sdp": "offer"}); r.Code != 400 {
		t.Fatal("群聊不能拨打私聊电话")
	}

	r := preferenceRequest(handler, "POST", "/api/conversations/"+c.ID+"/voice", map[string]string{"sdp": "offer"})
	if r.Code != 200 || !strings.Contains(r.Body.String(), `"sdp":"answer"`) || !strings.Contains(r.Body.String(), `"closed":true`) || strings.Contains(r.Body.String(), "test-only") {
		t.Fatal(r.Body.String())
	}
	raw := <-sessionBodies
	for _, part := range []string{m.Profile, m.Name, `"model":"gpt-live-1.2"`, `"voice":"tanyang"`, `"speech_eagerness":"low"`, `"store":false`} {
		if strings.Count(raw, part) != 1 {
			t.Fatalf("通话缺少或重复 %q: %s", part, raw)
		}
	}
	for _, part := range []string{"send_message", "outcome", "recall", "wakeup", `"input"`, `"tools"`} {
		if strings.Contains(raw, part) {
			t.Fatal("带入了文字行动或聊天历史", raw)
		}
	}

	// 无论页面版本，旧试听地址都不能再创建付费会话。正式通话是唯一一笔账。
	r = preferenceRequest(handler, "POST", "/api/members/"+m.ID+"/voice-preview", map[string]string{"sdp": "offer", "voice": "bailin"})
	if r.Code != http.StatusMethodNotAllowed && r.Code != http.StatusNotFound {
		t.Fatalf("旧试听入口仍可调用：%d", r.Code)
	}
	r = preferenceRequest(handler, "GET", "/voices/tanyang.mp3", nil)
	if r.Code != http.StatusOK || r.Header().Get("Content-Type") != "audio/mpeg" || r.Body.Len() == 0 || len(sessionBodies) != 0 {
		t.Fatal("试听应仅读取随程序发布的样音", r.Code, r.Body.Len(), len(sessionBodies))
	}
	var rows int
	if err = s.db.QueryRow("SELECT count(*) FROM work").Scan(&rows); err != nil || rows != 0 {
		t.Fatal(rows, err)
	}
	history, err := s.Messages(c.ID, 0, -1)
	if err != nil || len(history) != 1 || history[0].VoiceCall == 0 || history[0].Body != "这句是电话原话" {
		t.Fatal(history, err)
	}
	report, err := s.readUsageReport(t.Context(), time.Now().Add(-24*time.Hour), time.Now().Add(24*time.Hour), time.Now())
	if err != nil || len(report.Entries) != 1 {
		t.Fatal(report, err)
	}
	// 按秒计费的语音没有推理 token，不应混入模型漏报统计。
	total, err := costSum(t.Context(), s.db, "", nil)
	if err != nil || total.ReasoningMissing != 0 || total.EstimateCalls != 1 {
		t.Fatal(total, err)
	}
	charge := report.Entries[0]
	if charge.VoiceSeconds != 22 || charge.CostMicros != 18333 || charge.Status != "settled" || charge.Purpose != "voice" || charge.MemberID != m.ID || charge.ConversationID != c.ID || charge.ReservedMicros != 0 {
		t.Fatal(charge)
	}
}

// 只有一笔电话预留，余额不满一个计费段时也能继续。用最终秒数归还未用部分。
func TestVoiceBudget(t *testing.T) {
	s, _, _ := fixture(t)
	cfg := testConfig()
	cfg.WeeklyBudgetMicros = voiceCost(32)
	call, err := s.reserveCall(t.Context(), cfg, voiceCost(15), "OpenAI", liveModel, "voice")
	if err != nil {
		t.Fatal(err)
	}
	defer s.finishUsageCall(call, "", false)
	if err = s.sending(call); err != nil {
		t.Fatal(err)
	}
	seconds, err := s.extendVoice(cfg, call, 15)
	if err != nil || seconds != 30 {
		t.Fatal(seconds, err)
	}
	seconds, err = s.extendVoice(cfg, call, seconds)
	if err != nil || seconds != 32 {
		t.Fatal(seconds, err)
	}
	if _, err = s.extendVoice(cfg, call, seconds); err == nil {
		t.Fatal("额度已用完")
	}
	u, err := s.Usage()
	if err != nil || u.Calls != 1 || u.UnsettledMicros != voiceCost(32) || u.CostMicros != u.UnsettledMicros {
		t.Fatal(u, err)
	}
	if err = s.settleCall(call, voiceCost(31), responseUsage{VoiceSeconds: 31}, "close_requested"); err != nil {
		t.Fatal(err)
	}
	u, err = s.Usage()
	if err != nil || u.UnsettledMicros != 0 || u.CostMicros != voiceCost(31) {
		t.Fatal(u, err)
	}
}

// 关闭网页由服务端挂断。已发出的请求在控制连接断开后没有最终用量，不能将中间快照冒充结算。
func TestVoiceDisconnect(t *testing.T) {
	for _, final := range []bool{true, false} {
		t.Run(fmt.Sprint(final), func(t *testing.T) {
			s, _, _ := fixture(t)
			cfg := testConfig()
			call, err := s.reserveCall(t.Context(), cfg, voiceCost(15), "OpenAI", liveModel, "voice")
			if err != nil {
				t.Fatal(err)
			}
			if err = s.sending(call); err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := websocket.Accept(w, r, nil)
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.CloseNow()
				var cmd struct{ Type string }
				if err = wsjson.Read(t.Context(), conn, &cmd); err != nil || cmd.Type != "session.close" {
					t.Error(err, cmd)
					return
				}
				if final {
					_ = conn.Write(t.Context(), websocket.MessageText, []byte(`{"type":"session.closed","usage":{"seconds":15}}`))
				}
			}))
			defer server.Close()
			conn, _, err := websocket.Dial(t.Context(), server.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.CloseNow()
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			err = NewEngine(s, nil, cfg).watchVoice(ctx, conn, cfg, call, time.Now(), time.Second, voiceRecord{}, nil)
			s.finishUsageCall(call, failureReason(err), err != nil)
			var status string
			if scanErr := s.db.QueryRow("SELECT status FROM usage_calls WHERE id=?", call.id).Scan(&status); scanErr != nil {
				t.Fatal(scanErr)
			}
			if final && (err != nil || status != "settled") || !final && (err == nil || status != "unknown") {
				t.Fatal(status, err)
			}
		})
	}
}

func TestVoiceBrowser(t *testing.T) {
	s, c, m, v := voiceFixture(t)
	if err := s.Guard(c.ID, c.Revision, func(tx *sql.Tx) error {
		return insertArtifact(tx, Artifact{ID: "demo", ConversationID: c.ID, MemberID: m.ID, Title: "小屋", Version: 1, Content: "第一句。\n\n窗边摆了几盆薄荷。", Format: "markdown", CreatedAt: now()})
	}); err != nil {
		t.Fatal(err)
	}
	voicePart(t, s, v, "input", "我想，我想看看", 0)
	voicePart(t, s, v, "output", "看看什么？", 1200)
	if err := s.endVoice(v, 3*time.Second); err != nil {
		t.Fatal(err)
	}
	runReaderBrowser(t, NewEngine(s, nil, testConfig()), "testdata/voice-check.js")
}
