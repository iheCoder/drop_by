package dropby

import (
	"context"
	"database/sql"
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

func (v voiceSettings) connectTimeout() time.Duration {
	if v.ConnectTimeout > 0 {
		return v.ConnectTimeout
	}
	return 30 * time.Second
}

func voiceCost(seconds int64) int64 { return (seconds*50_000 + 30) / 60 }

// 只读私聊现场，不启动普通文字行动。语音与成员队列独立，只有实际委托才排队。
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

func liveSession(m Member, settings voiceSettings) map[string]any {
	session := map[string]any{
		"model": liveModel, "store": false, "delegation": map[string]string{"type": "client"},
		"audio":            map[string]any{"output": map[string]string{"voice": firstValue(m.Voice, "bailin")}},
		"speech_eagerness": firstValue(settings.SpeechEagerness, "medium"),
	}
	session["instructions"] = memberPersona(m, "") + `
你正在和朋友打电话，用自己平时的口气说话，默认说中文。
Interruption policy: 对方插话时停下来听，话说到一半的停顿留给对方。
Delegation policy: 需要查阅过往、读领域画像、记住或订正事情、查资料、创作、发消息或安排任务时，委托后台的自己处理。可以继续聊，按实际回执告知结果。`
	return session
}

type liveAnswer struct {
	Session   struct{ ID string }
	Transport struct{ SDP string }
}

// 这条 HTTP 流发建连凭据、本通电话公开的作品入口和最终状态。音频、双方的实时字幕由浏览器直接通过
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

	history, err := s.voiceHistory(room, m)
	if err != nil {
		a.fail(w, err)
		return
	}
	session := liveSession(m, cfg.Voice)
	if len(history) > 0 {
		session["input"] = history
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

	timeout := cfg.Voice.connectTimeout()
	client := serviceClient(&http.Client{Timeout: timeout})
	endpoint := provider.BaseURL + "/live/sessions"
	body := map[string]any{"session": session, "transport": map[string]string{"type": "webrtc", "sdp": sdp}}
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
	// 接好旁路再开始传音，避免开头一句先于服务端订阅。
	v := voiceRecord{call.id, room, m.ID, time.Now()}
	if err = s.beginVoice(v); err != nil {
		_ = wsjson.Write(dial, conn, map[string]string{"type": "session.close"})
		a.fail(w, err)
		return
	}
	_ = stream.Encode(map[string]any{"sdp": answer.Transport.SDP, "connect_ms": timeout.Milliseconds(), "call_id": call.id})
	_ = http.NewResponseController(w).Flush()
	err = a.engine.watchVoice(ctx, conn, cfg, call, created, timeout, v, func(artifact Artifact) {
		_ = stream.Encode(map[string]any{"artifact": artifact})
		_ = http.NewResponseController(w).Flush()
	})
	if saveErr := s.endVoice(v, time.Since(v.started)); saveErr != nil {
		err = errors.Join(err, fmt.Errorf("保存通话转写：%w", saveErr))
	} else {
		select {
		case a.engine.voiceReady <- struct{}{}:
		default:
		}
	}
	if err != nil {
		_ = stream.Encode(map[string]string{"error": scrub(err.Error(), provider.apiKey)})
		return
	}
	_ = stream.Encode(map[string]bool{"closed": true})
}

type liveEvent struct {
	reading    string
	Type       string
	EventID    string `json:"event_id"`
	Delta      string
	Start      int64 `json:"start_ms"`
	End        int64 `json:"end_ms"`
	Offset     int64 `json:"offset_ms"`
	Delegation struct{ ID, Target string }
	Usage      struct{ Seconds *int64 }
	Reason     string
	Error      struct{ Message string }
}

// 读取与续费、挂断分开，所有写入共用同一个事件循环。音频副本和累计秒数不落盘。
func (e *Engine) watchVoice(ctx context.Context, conn *websocket.Conn, cfg Config, call usageReservation, created time.Time, timeout time.Duration, v voiceRecord, report func(Artifact)) error {
	s := e.Store
	changes, unsubscribe := e.Hub.Subscribe()
	defer unsubscribe()
	jobs := map[string]bool{}
	reader := &voiceReader{v.room, make(chan struct{}), make(chan voiceSelection)}
	e.voiceReaders.Store(v.id, reader)
	defer e.voiceReaders.Delete(v.id)
	defer close(reader.done)
	var reading, page string
	var lastShare int64
	shared := map[string]bool{}
	readCtx, cancelRead := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelRead()
	conn.SetReadLimit(-1)
	events := make(chan liveEvent, 16)
	var readErr error
	go func() {
		defer close(events)
		for {
			var event liveEvent
			if readErr = wsjson.Read(readCtx, conn, &event); readErr != nil {
				return
			}
			switch event.Type {
			case "session.input_transcript.delta", "session.output_transcript.delta", "session.closed", "session.delegation.created", "error":
				select {
				case events <- event:
				case <-readCtx.Done():
					return
				}
				if event.Type == "session.closed" {
					return
				}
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
	// Hub 只用来尽快通知。其他房间挤满通知队列时，续费时也从相同的
	// 交付记录补读；已转达的答复和作品不会重复出现在电话里。
	deliver := func() {
		if len(jobs) == 0 || disconnected == nil || ctx.Err() != nil {
			return
		}
		send, cancel := context.WithTimeout(ctx, timeout)
		sendErr := s.voiceUpdates(send, conn, v)
		cancel()
		if sendErr != nil {
			slog.Warn("答复已保存在通话详情", "call_id", v.id, "error", sendErr)
		}
		items, err := s.voiceArtifacts(ctx, v, lastShare)
		if err != nil {
			slog.Warn("读取通话作品失败", "call_id", v.id, "error", err)
		}
		for _, item := range items {
			lastShare = item.Seq
			for _, a := range item.Artifacts {
				shared[a.ID] = true
				report(a)
			}
		}
	}
	// 先到的委托保留当时的选段和时间点。只有仍缺原话时才继续等，
	// 后一句先到不能使前一个问题失败。连接收尾仍会收到挂断前的事件。
	var waiting []liveEvent
	delegate := func(event liveEvent) {
		_, err := s.voiceWork(v, event)
		if errors.Is(err, sql.ErrNoRows) {
			waiting = append(waiting, event)
			return
		}
		if err == nil {
			e.Hub.Publish(v.room)
			return
		}
		slog.Warn("通话委托未入队", "call_id", v.id, "delegation", event.Delegation.ID, "error", err)
		if disconnected == nil || ctx.Err() != nil {
			stopErr = errors.Join(stopErr, errors.New("后台工作未能启动"))
			return
		}
		send, cancel := context.WithTimeout(ctx, timeout)
		_ = voiceUpdate(send, conn, event.Delegation.ID, "commentary", "后台工作未能启动。")
		cancel()
	}
	for {
		select {
		case q := <-reader.updates:
			if disconnected == nil || ctx.Err() != nil {
				q.result <- errors.New("通话已结束")
				continue
			}
			// 选段是供随后的提问使用的背景。与研究答复不同，它不触发朗读。
			text, err := s.voicePassage(v, q, shared)
			if err == nil && text != "" {
				send, cancel := context.WithTimeout(ctx, timeout)
				err = voiceUpdate(send, conn, "", "thinking", text)
				cancel()
			}
			if err == nil {
				if q.Text == "" {
					page = text
					reading = text
				} else {
					reading = page + "\n" + text
				}
			}
			q.result <- err
			continue
		case changed := <-changes:
			if changed == v.room {
				deliver()
			}
			continue
		case event, ok := <-events:
			if !ok {
				return errors.Join(stopErr, fmt.Errorf("通话连接中断，最终用量待核实：%w", readErr))
			}
			switch event.Type {
			case "session.input_transcript.delta", "session.output_transcript.delta":
				if err := s.recordFragment(v, event); err != nil {
					stopErr = errors.Join(stopErr, err)
					slog.Error("保存通话片段失败", "call_id", v.id, "error", err)
				} else if event.Type == "session.input_transcript.delta" && event.Delta != "" && len(waiting) > 0 {
					// 每次只重试已可能匹配的委托。复用切片，每项最多放回一次。
					pending := waiting
					waiting = waiting[:0]
					for _, req := range pending {
						if req.Offset > 0 && event.Start > req.Offset {
							waiting = append(waiting, req)
							continue
						}
						delegate(req)
					}
				}
				continue
			case "session.delegation.created":
				id := event.Delegation.ID
				if id == "" || jobs[id] {
					continue
				}
				event.reading = reading
				jobs[id] = true
				delegate(event)
				continue
			case "error":
				provider := cfg.Models.Providers[firstValue(cfg.Voice.Provider, defaultModelProvider)]
				slog.Warn("语音服务返回事件错误", "call_id", v.id, "event_id", event.EventID, "error", scrub(event.Error.Message, provider.apiKey))
				continue
			}
			if len(waiting) > 0 {
				stopErr = errors.Join(stopErr, errors.New("通话结束时未收到对应的语音转写，后台工作未能启动"))
			}
			seconds := event.Usage.Seconds
			if seconds == nil || *seconds < 0 {
				return errors.Join(stopErr, errors.New("通话已结束，未收到最终用量"))
			}
			err := s.settleCall(call, voiceCost(*seconds), responseUsage{VoiceSeconds: *seconds}, event.Reason)
			return errors.Join(stopErr, err)
		case <-deadline:
			return errors.Join(stopErr, errors.New("通话已断开，未收到结束回执"))
		case <-disconnected:
		case <-renew.C:
			var renewErr error
			reserved, renewErr = s.extendVoice(cfg, call, reserved)
			stopErr = errors.Join(stopErr, renewErr)
			if renewErr == nil {
				renew.Reset(next())
				deliver()
				continue
			}
		}
		// 正常挂断由浏览器的数据通道发送 close。关闭网页、断网、额度不足则由服务端收尾。
		renew.Stop()
		disconnected = nil
		grace, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		if err := wsjson.Write(grace, conn, map[string]string{"type": "session.close"}); err != nil {
			return errors.Join(stopErr, fmt.Errorf("未能确认挂断：%w", err))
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
	_, remaining, err := weeklyBalance(tx, cfg, day, time.Now())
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
