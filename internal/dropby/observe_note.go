package dropby

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"drop_by/internal/observe"
)

// 观测写入全部走内存队列。没有观测库时仍在服务日志保留生成前的连接故障。

func note(ctx context.Context, s observe.Step) {
	if tr := observe.Current(ctx); tr != nil {
		if s.ID == "" {
			s.ID = tr.NewID("step")
		}
		tr.Write(s)
	}
}

func scrub(text, secret string) string {
	if text == "" || secret == "" {
		return text
	}
	return strings.ReplaceAll(text, secret, "[credential]")
}

func billing(err error, settled, released bool, actual, reserved int64) (status string, cost, hold *int64) {
	if settled {
		v := actual
		return "settled", &v, nil
	}
	if released {
		zero := int64(0)
		return "released", &zero, nil
	}
	var failure *requestFailure
	if errors.As(err, &failure) && failure.NotSent {
		return "none", nil, nil
	}
	if errors.As(err, &failure) && failure.ReleaseWithoutUsage() {
		zero := int64(0)
		return "released", &zero, nil
	}
	if reserved > 0 {
		v := reserved
		return "unknown", nil, &v
	}
	if err != nil {
		return "unknown", nil, nil
	}
	return "none", nil, nil
}

func heldMicros(call usageReservation, reserved int64) int64 {
	if call.id == 0 {
		return 0
	}
	return reserved
}

func callRef(call usageReservation) string {
	if call.id == 0 {
		return ""
	}
	return strconv.FormatInt(call.id, 10)
}

func branchObservation(ctx context.Context) context.Context {
	return observe.Branch(ctx)
}

func noteActor(ctx context.Context, member, room string) {
	if tr := observe.Current(ctx); tr != nil {
		tr.SetActor(member, room)
	}
}

func beginCall(ctx context.Context) {
	if tr := observe.Current(ctx); tr != nil {
		tr.SetCall(tr.NewID("call"))
		tr.SetCompact("")
	}
}

func (m *modelCall) beginModelAttempt(ctx context.Context, input string, attempt int, retryOf, parent string) string {
	tr := observe.Current(ctx)
	if tr == nil {
		return ""
	}
	if parent == "" {
		parent = tr.Compact()
	}
	id := tr.NewID("step")
	tr.SetModel(id)
	tr.Write(observe.Step{
		ID: id, CallID: tr.Call(), ParentID: parent, RetryOf: retryOf,
		Kind: "model", Name: m.Model, Attempt: attempt, Status: "started",
		Input: modelTraceInput([]byte(input)), Summary: m.Provider + " / " + m.Model,
	})
	return id
}

func (m *modelCall) finishModelAttempt(ctx context.Context, id string, response modelResult, err error, settled bool, actual, reserved int64, call usageReservation) {
	if id == "" {
		return
	}
	status := "succeeded"
	if err != nil {
		status = "failed"
	}
	summary := status
	output := strings.TrimSpace(response.Raw)
	if output == "" {
		output = modelObserved(response.Message, err)
	} else if response.DecodeError != nil && err != nil {
		// 响应已到达但本地解析失败。原因写在步骤上，快照里的供应商 JSON 仍能直接回放。
		summary = scrub(err.Error(), m.apiKey)
	} else if err != nil {
		output += "\n" + err.Error()
	}
	if err != nil {
		summary = scrub(err.Error(), m.apiKey)
	}
	if response.Incomplete {
		summary = response.IncompleteReason
	}
	costStatus, cost, hold := billing(err, settled, false, actual, heldMicros(call, reserved))
	note(ctx, observe.Step{
		ID: id, Status: status, Summary: m.Provider + " · " + summary, Output: scrub(output, m.apiKey),
		CostStatus: costStatus, CostMicros: cost, ReservedMicros: hold, BusinessID: callRef(call),
	})
}

func modelObserved(msg ChatMessage, err error) string {
	if err != nil && msg.Content == "" && len(msg.ToolCalls) == 0 && len(msg.ResponseItems) == 0 {
		return err.Error()
	}
	body := map[string]any{"content": msg.Content, "tool_calls": msg.ToolCalls, "output": msg.ResponseItems}
	if err != nil {
		body["error"] = err.Error()
	}
	return asJSON(body)
}

func beginCompact(ctx context.Context, input string) string {
	tr := observe.Current(ctx)
	if tr == nil {
		return ""
	}
	id := tr.NewID("step")
	tr.SetCompact(id)
	tr.Write(observe.Step{
		ID: id, CallID: tr.Call(), Kind: "compact", Name: "compact", Status: "started",
		Input: input, Summary: "压缩了窗口",
	})
	return id
}

// 每次真正发起计数或握手前先落开始步骤；退避时间属于两次步骤之间。
func (m *modelCall) beginPreparationRequest(ctx context.Context, attempt int, retryOf, name, summary string, payload []byte) (context.Context, string, func(string, error)) {
	var id string
	if tr := observe.Current(ctx); tr != nil {
		id = tr.NewID("step")
		tr.Write(observe.Step{
			ID: id, CallID: tr.Call(), ParentID: tr.Compact(), RetryOf: retryOf, Kind: "request",
			Name: name, Attempt: attempt, Status: "started", Input: modelTraceInput(payload), Summary: summary,
		})
	}

	// 同一个 EOF 可能发生在代理建连、TLS 握手或发出请求之后。只记最后观察到的进度，
	// 不据此推断谁断开连接，也不改变错误分类。HTTP 回调可能与请求返回并发。
	start := time.Now()
	var phase, peer atomic.Value
	phase.Store("准备连接")
	peer.Store("")
	traced := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GetConn:      func(addr string) { peer.Store(addr); phase.Store("获取连接") },
		DNSStart:     func(httptrace.DNSStartInfo) { phase.Store("解析域名") },
		ConnectStart: func(_, addr string) { peer.Store(addr); phase.Store("建立连接") },
		ConnectDone: func(_, _ string, err error) {
			if err == nil {
				phase.Store("已连接")
			}
		},
		TLSHandshakeStart: func() { phase.Store("TLS 握手") },
		GotConn: func(info httptrace.GotConnInfo) {
			peer.Store(info.Conn.RemoteAddr().String())
			if info.Reused {
				phase.Store("复用连接")
			} else {
				phase.Store("取得连接")
			}
		},
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				phase.Store("已写出请求")
			} else {
				phase.Store("写请求失败")
			}
		},
		GotFirstResponseByte: func() { phase.Store("收到响应首字节") },
	})
	return traced, id, func(output string, err error) {
		status := "succeeded"
		if err != nil {
			status = "failed"
			if output == "" {
				output = err.Error()
			}
			var failure *requestFailure
			var cause error
			if errors.As(err, &failure) {
				cause = failure.Cause
			} else if errors.Is(err, context.DeadlineExceeded) {
				// WebSocket 拨号超时可能直接返回上下文错误。
				cause = err
			}
			if cause != nil {
				// url.Error 会带出完整 URL，保留底层网络错误即可。请求头和正文不进入服务日志。
				var u *url.Error
				if errors.As(cause, &u) {
					cause = u.Err
				}
				call, _ := ctx.Value(usageCallKey{}).(usageCall)
				detail := scrub(fmt.Sprintf("连接端点=%s，最后进度=%s，原因=%v", peer.Load(), phase.Load(), cause), m.apiKey)
				slog.Warn("生成前请求失败", "work", call.work, "member", call.member, "step", id,
					"request", name, "provider", m.Provider, "model", m.Model,
					"attempt", attempt, "elapsed", time.Since(start), "detail", detail)
				output += "\n" + detail
			}
		}
		if id != "" {
			note(ctx, observe.Step{ID: id, Status: status, Output: scrub(output, m.apiKey)})
		}
	}
}

func finishCompact(ctx context.Context, id, output string, err error, settled bool, actual, reserved int64, call usageReservation, secret string) {
	if id == "" {
		return
	}
	status := "succeeded"
	if err != nil {
		status = "failed"
		if strings.TrimSpace(output) == "" {
			output = err.Error()
		} else {
			output += "\n" + err.Error()
		}
	}
	costStatus, cost, hold := billing(err, settled, false, actual, heldMicros(call, reserved))
	note(ctx, observe.Step{
		ID: id, Status: status, Summary: status, Output: scrub(output, secret),
		CostStatus: costStatus, CostMicros: cost, ReservedMicros: hold, BusinessID: callRef(call),
	})
}

func finishSteering(ctx context.Context, id, status, output string) {
	if id == "" {
		return
	}
	note(ctx, observe.Step{ID: id, Status: status, Output: output, Summary: output})
}

func noteSteering(ctx context.Context, input, status, output string) string {
	tr := observe.Current(ctx)
	if tr == nil {
		return ""
	}
	id := tr.NewID("step")
	tr.Write(observe.Step{
		ID: id, CallID: tr.Call(), ParentID: tr.Model(), Kind: "steering", Name: "steer",
		Status: status, Input: input, Output: output, Summary: "中途追加",
	})
	return id
}

func noteParticipation(ctx context.Context, member, action, full string) {
	note(ctx, observe.Step{
		Kind: "participation", Name: member, Status: action,
		Summary: full, MemberID: member,
	})
}

func noteNotCalled(ctx context.Context, member string) {
	note(ctx, observe.Step{
		Kind: "participation", Name: member, Status: "not_called",
		Summary: "这次没有叫到", MemberID: member,
	})
}

func noteSentMessage(ctx context.Context, author, source, target, messageID string, reused bool) {
	status, summary := "sent", "已写入"
	if reused {
		status, summary = "reused", "这条消息之前已经写入，没有再发一次"
	}
	note(ctx, observe.Step{
		Kind: "message", Name: "send_message", Status: status,
		Summary: summary, BusinessID: messageID, MemberID: author,
		ConversationID: source, TargetID: target, ParentID: modelParent(ctx),
	})
}

func modelParent(ctx context.Context) string {
	if tr := observe.Current(ctx); tr != nil {
		return tr.Model()
	}
	return ""
}

func noteReusedTool(ctx context.Context, businessID, name, args, result string) {
	tr := observe.Current(ctx)
	if tr == nil {
		return
	}
	tr.Write(observe.Step{
		ID: tr.NewID("step"), CallID: tr.Call(), ParentID: tr.Model(),
		Kind: "tool", Name: name, Status: "reused", BusinessID: businessID,
		Input: args, Output: result, Summary: "复用已有结果，没有再执行",
	})
}

func noteBlockedTool(ctx context.Context, name, args, summary string) {
	tr := observe.Current(ctx)
	if tr == nil {
		return
	}
	tr.Write(observe.Step{
		ID: tr.NewID("step"), CallID: tr.Call(), ParentID: tr.Model(),
		Kind: "tool", Name: name, Status: "blocked", Input: args, Summary: summary,
	})
}

func beginTool(ctx context.Context, businessID, name, args string, resuming bool) string {
	tr := observe.Current(ctx)
	if tr == nil {
		return ""
	}
	id := tr.NewID("step")
	tr.SetTool(id)
	summary := name
	status := "started"
	if resuming {
		summary = "接着上次未完成的执行"
		status = "resume"
	}
	tr.Write(observe.Step{
		ID: id, CallID: tr.Call(), ParentID: tr.Model(), Kind: "tool", Name: name,
		Status: status, BusinessID: businessID, Input: args, Summary: summary,
	})
	return id
}

func finishTool(ctx context.Context, id, status, output string) {
	if id == "" {
		return
	}
	note(ctx, observe.Step{ID: id, Status: status, Output: output, Summary: status})
}

func noteWebTry(ctx context.Context, name string, attempt int, retryOf, input, output string, err error, settled, released bool, actual, reserved int64, call usageReservation, secret string) string {
	tr := observe.Current(ctx)
	if tr == nil {
		return ""
	}
	id := tr.NewID("step")
	status := "succeeded"
	if err != nil {
		status = "failed"
		output = err.Error()
	}
	costStatus, cost, hold := billing(err, settled, released, actual, heldMicros(call, reserved))
	parent := tr.Tool()
	tr.Write(observe.Step{
		ID: id, CallID: tr.Call(), ParentID: parent, RetryOf: retryOf,
		Kind: "request", Name: name, Attempt: attempt, Status: status,
		Input: input, Output: scrub(output, secret), Summary: name,
		CostStatus: costStatus, CostMicros: cost, ReservedMicros: hold, BusinessID: callRef(call),
	})
	return id
}
