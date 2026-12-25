package dropby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// Live WebRTC 创建时先计 15 秒，接通后这段抵扣通话时间。纯音频每分钟 0.05 美元。
// https://developers.openai.com/api/docs/guides/voice-webrtc
const liveModel = "gpt-live-1.2"
const liveInitialSeconds = 15

func voiceCost(seconds int64) int64 { return (seconds*50_000 + 30) / 60 }

// 房间决定接电话的是谁。语音只读当前人格，不读取聊天、历史通话、记忆或工具，
// 也不走 Submit，避免每句转写又触发普通回复或占住成员行动锁。
func (a *API) voiceCall(w http.ResponseWriter, r *http.Request) {
	room, err := a.engine.Store.Conversation(r.PathValue("id"))
	if err != nil || room.Kind != "direct" || len(room.MemberIDs) != 1 {
		respond(w, 400, map[string]string{"error": "请从朋友的私聊中拨打电话"})
		return
	}
	m, err := a.engine.Store.Member(room.MemberIDs[0])
	if err != nil {
		a.fail(w, err)
		return
	}
	var offer struct{ SDP string }
	if !readBody(w, r, &offer) {
		return
	}
	a.serveVoice(w, r, room.ID, m, offer.SDP)
}

// 试听使用相同的语音服务，但只送音色，不需要上传朋友资料或申请麦克风。
func (a *API) voicePreview(w http.ResponseWriter, r *http.Request) {
	var offer struct{ SDP, Voice string }
	if !readBody(w, r, &offer) {
		return
	}
	m, err := a.engine.Store.Member(r.PathValue("id"))
	if err != nil {
		a.fail(w, err)
		return
	}
	m.Voice = offer.Voice
	a.serveVoice(w, r, "", m, offer.SDP)
}

func liveSession(m Member, settings voiceSettings, preview bool) map[string]any {
	session := map[string]any{
		"model": liveModel, "store": false, "delegation": map[string]string{"type": "client"},
		"audio":            map[string]any{"output": map[string]string{"voice": firstValue(m.Voice, "bailin")}},
		"speech_eagerness": firstValue(settings.SpeechEagerness, "medium"),
	}
	if preview {
		session["input"] = []any{map[string]any{"type": "message", "role": "developer", "content": []any{map[string]string{
			"type": "input_text", "text": "这是一次音色试听。现在立即用自然的普通话说「喂，听得到吗？今天想聊点什么？」说完就停下来。",
		}}}}
	} else {
		session["instructions"] = memberPersona(m, "") + `
你正在和朋友打电话，用自己平时的口气说话，默认说中文。
Interruption policy: 对方插话时停下来听，话说到一半的停顿留给对方。
Delegation policy: Do not delegate. 这通电话只有当下的交流，不能查阅过去的聊天或执行后台任务。`
	}
	return session
}

type liveAnswer struct {
	Session   struct{ ID string }
	Transport struct{ SDP string }
}

// 这条 HTTP 流只发建连凭据和最终状态。音频、双方的实时字幕由浏览器直接通过
// WebRTC 收发。服务端自己接收供应商回执，不接受浏览器上报的用量。
func (a *API) serveVoice(w http.ResponseWriter, r *http.Request, room string, m Member, sdp string) {
	cfg, s := a.engine.Config, a.engine.Store
	name := firstValue(cfg.Voice.Provider, defaultModelProvider)
	provider := cfg.Models.Providers[name]
	if sdp == "" {
		respond(w, 400, map[string]string{"error": "没有收到通话连接信息"})
		return
	}
	if provider.apiKey == "" {
		a.fail(w, fmt.Errorf("语音接入点 %s 未配置 API 密钥", name))
		return
	}

	ctx := withUsageCall(r.Context(), usageCall{member: m.ID, room: room})
	call, err := s.reserveCall(ctx, cfg, voiceCost(liveInitialSeconds), name, liveModel, "voice")
	if err != nil {
		a.fail(w, err)
		return
	}
	defer func() {
		s.finishUsageCall(call, scrub(failureReason(err), provider.apiKey), err != nil)
		if err != nil {
			slog.Warn("语音通话未正常结束", "call_id", call.id, "member", m.ID, "room", room, "error", scrub(err.Error(), provider.apiKey))
		}
		a.engine.Hub.Publish(room)
	}()

	timeout := cfg.Voice.ConnectTimeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	client := serviceClient(&http.Client{Timeout: timeout})
	endpoint := provider.BaseURL + "/live/sessions"
	body := map[string]any{"session": liveSession(m, cfg.Voice, room == ""), "transport": map[string]string{"type": "webrtc", "sdp": sdp}}
	var answer liveAnswer
	if ctx.Err() != nil {
		return
	}
	if err = s.sending(call); err != nil {
		a.fail(w, err)
		return
	}
	// 创建可能已经计费，即使浏览器在等待应答时挂断也接收会话 ID 以便收尾。失败不重拨。
	err = requestJSON(context.WithoutCancel(ctx), client, endpoint, provider.apiKey, []byte(asJSON(body)), &answer)
	if err != nil {
		if releaseErr := (&HTTPModel{Store: s}).releaseUnsent(call, err); releaseErr != nil {
			err = errors.Join(err, releaseErr)
		}
		a.fail(w, err)
		return
	}
	if answer.Session.ID == "" || answer.Transport.SDP == "" {
		err = errors.New("语音服务未返回有效连接")
		a.fail(w, err)
		return
	}

	created := time.Now()
	w.Header().Set("Content-Type", "application/x-ndjson")
	stream := json.NewEncoder(w)
	_ = stream.Encode(map[string]any{"sdp": answer.Transport.SDP, "connect_ms": timeout.Milliseconds()})
	_ = http.NewResponseController(w).Flush()

	// 即便用户在接通过程中挂断，也要尝试结束已经创建的会话、取回最终秒数。
	dial, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	conn, _, err := websocket.Dial(dial, endpoint+"/"+url.PathEscape(answer.Session.ID)+"/attach", &websocket.DialOptions{
		HTTPClient: serviceClient(&http.Client{}), HTTPHeader: http.Header{"Authorization": {"Bearer " + provider.apiKey}},
	})
	if err != nil {
		_ = stream.Encode(map[string]string{"error": "通话控制连接失败，请重新拨打"})
		return
	}
	defer conn.CloseNow()
	err = s.watchVoice(ctx, conn, cfg, call, created, timeout)
	if err != nil {
		_ = stream.Encode(map[string]string{"error": scrub(err.Error(), provider.apiKey)})
		return
	}
	_ = stream.Encode(map[string]bool{"closed": true})
}

type liveEvent struct {
	Type   string
	Usage  struct{ Seconds *int64 }
	Reason string
}

// 旁路也会收到音频副本和转写。只消费结束回执，不记录音频、字幕和重复的累计用量。
func (s *Store) watchVoice(ctx context.Context, conn *websocket.Conn, cfg Config, call usageReservation, created time.Time, timeout time.Duration) error {
	conn.SetReadLimit(-1)
	finished := make(chan liveEvent, 1)
	failed := make(chan error, 1)
	go func() {
		for {
			var event liveEvent
			if err := wsjson.Read(context.Background(), conn, &event); err != nil {
				failed <- err
				return
			}
			if event.Type == "session.closed" {
				finished <- event
				return
			}
		}
	}()

	// 借助独立计时器在已预留的时长结束前补额度。通话持续多久由用户和可用余额决定。
	reserved := int64(liveInitialSeconds)
	next := func() time.Duration { return time.Until(created.Add(time.Duration(reserved-1) * time.Second)) }
	renew := time.NewTimer(next())
	defer renew.Stop()
	disconnected := ctx.Done()
	var deadline <-chan struct{}
	var stopErr error
	for {
		select {
		case event := <-finished:
			seconds := event.Usage.Seconds
			if seconds == nil || *seconds < 0 {
				return errors.New("通话已结束，未收到最终用量")
			}
			err := s.settleCall(call, voiceCost(*seconds), responseUsage{VoiceSeconds: *seconds}, event.Reason)
			return errors.Join(stopErr, err)
		case err := <-failed:
			return fmt.Errorf("通话连接中断，最终用量待核实：%w", err)
		case <-deadline:
			return errors.New("通话已断开，未收到结束回执")
		case <-disconnected:
		case <-renew.C:
			reserved, stopErr = s.extendVoice(cfg, call, reserved)
			if stopErr == nil {
				renew.Reset(next())
				continue
			}
		}
		// 正常挂断由浏览器的数据通道发送 close。关闭网页、断网、额度不足则由服务端收尾。
		renew.Stop()
		disconnected = nil
		grace, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		if err := wsjson.Write(grace, conn, map[string]string{"type": "session.close"}); err != nil {
			return fmt.Errorf("未能确认挂断：%w", err)
		}
		deadline = grace.Done()
	}
}

// 每次续费只增加当前通话的预留。通话次数和开始日期保持不变，最终按一份回执结算。
func (s *Store) extendVoice(cfg Config, call usageReservation, reserved int64) (int64, error) {
	day, err := time.ParseInLocation(usageDate, call.day, time.Local)
	if err != nil {
		return reserved, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return reserved, err
	}
	defer tx.Rollback()
	_, remaining, err := weeklyBalance(tx, cfg, day)
	if err != nil {
		return reserved, err
	}

	// 按累计秒数算差额，避免每次舍入带来的误差。余额不足整段时仍可使用剩余秒数。
	next := reserved + liveInitialSeconds
	for next > reserved && voiceCost(next)-voiceCost(reserved) > remaining {
		next--
	}
	if next == reserved {
		return reserved, errors.New("本周剩余额度不足，通话已结束")
	}
	extra := voiceCost(next) - voiceCost(reserved)
	if _, err = tx.Exec(`UPDATE usage SET cost_micros=cost_micros+?,unsettled_micros=unsettled_micros+? WHERE day=?`, extra, extra, call.day); err != nil {
		return reserved, err
	}
	if _, err = tx.Exec(`UPDATE usage_calls SET reserved_micros=reserved_micros+? WHERE id=?`, extra, call.id); err != nil {
		return reserved, err
	}
	return next, tx.Commit()
}
