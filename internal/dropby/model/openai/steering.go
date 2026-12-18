package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"drop_by/internal/dropby/model"
	"drop_by/internal/dropby/upstream"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// 握手可以重试。response.create 发出后，任何重连都必须由应用依据断点决定。
func (m *Client) Steer(ctx context.Context, raw []byte, inputEstimate int, input *model.SteeringInput, chain *[]model.ChatMessage, hooks model.SteeringHooks) (out model.Result, err error) {
	if m.HTTP.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, m.HTTP.Timeout)
		defer cancel()
	}
	var conn *websocket.Conn
	attempt := 0
	err = upstream.Retry(ctx, func() error {
		attempt++
		dialCtx, finishConnection := hooks.BeginConnection(ctx, attempt)
		var response *http.Response
		var failure error
		conn, response, failure = websocket.Dial(dialCtx, m.BaseURL+"/responses", &websocket.DialOptions{
			HTTPClient: m.HTTP, HTTPHeader: http.Header{"Authorization": []string{"Bearer " + m.APIKey}},
		})
		if failure != nil {
			if ctx.Err() != nil {
				failure = ctx.Err()
			} else {
				if response != nil {
					var data []byte
					if response.Body != nil {
						data, _ = io.ReadAll(response.Body)
						response.Body.Close()
					}
					failure = upstream.HTTPRejection(response, data, m.APIKey)
				} else {
					// 握手尚未成功，不可能已经写出 response.create。
					failure = &upstream.Failure{Stage: "建立 Responses WebSocket 失败", Cause: failure, NotSent: true, Temporary: true}
				}
			}
		}
		finishConnection(failure)
		return failure
	})
	if err != nil {
		return out, upstream.BeforeGeneration(err)
	}
	defer conn.CloseNow()
	conn.SetReadLimit(-1)

	var request map[string]json.RawMessage
	if err = json.Unmarshal(raw, &request); err != nil {
		return out, err
	}
	request["type"] = json.RawMessage(`"response.create"`)
	sentBody, _ := json.Marshal(request)
	call, err := hooks.Reserve(inputEstimate)
	if err != nil {
		return out, err
	}
	var queuedCall model.SteeringCall
	var transcript []string
	var completed *model.Result
	var steerStep string
	defer func() {
		// 已发送却没等到续接、拒绝或工具回合的明确结果时，不能让测光一直显示进行中。
		if steerStep != "" {
			hooks.FinishUpdate(steerStep, "unconfirmed", "本次请求已结束，未确认追加消息是否进入续接")
		}
		if completed == nil {
			out.Raw = strings.Join(transcript, "\n")
			if e := call.Complete(out, err); e != nil {
				err = e
			}
		}
		call.Close()
		if queuedCall != nil {
			if err != nil {
				if e := queuedCall.Complete(model.Result{}, fmt.Errorf("续接结果未知：%v", err)); e != nil {
					err = e
				}
			}
			queuedCall.Close()
		}
	}()
	if err = call.Sending(); err != nil {
		return out, err
	}
	if err = wsjson.Write(ctx, conn, request); err != nil {
		return out, err
	}
	call.Start(string(sentBody), "")

	type event struct {
		Type     string           `json:"type"`
		Response responseEnvelope `json:"response"`
		Error    responseError    `json:"error"`
	}
	type received struct {
		Event event
		Raw   string
		Err   error
	}
	incoming := make(chan received, 1)
	readCtx, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		for {
			var ev event
			_, data, err := conn.Read(readCtx)
			if err == nil {
				err = json.Unmarshal(data, &ev)
			}
			select {
			case incoming <- received{ev, string(data), err}:
			case <-readCtx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()

	var responseID string
	var queued, applied []model.Update
	sent := map[string]bool{}
	active := false
	steer := func() error {
		if !active || len(queued) > 0 {
			return nil
		}
		updates, err := input.Read()
		if err != nil {
			return err
		}
		var batch []model.Update
		for _, msg := range updates {
			if !sent[msg.ID] {
				batch = append(batch, msg)
			}
		}
		if len(batch) == 0 {
			return nil
		}
		inputEstimate += m.MaxOutputTokens + len(asJSON(batch))
		queuedCall, err = hooks.Reserve(inputEstimate)
		if err != nil {
			// 额度不足的新增输入仍由应用在普通边界交付。
			return nil
		}
		queued = batch
		body := map[string]any{"type": "response.steer", "previous_response_id": responseID, "input": "真人追加的消息：" + asJSON(batch)}
		if err = queuedCall.Sending(); err != nil {
			return err
		}
		err = wsjson.Write(ctx, conn, body)
		steerStep = hooks.SendUpdate(asJSON(body), err)
		if err != nil {
			steerStep = "" // SendUpdate 已记录发送失败。
			return err
		}
		for _, msg := range batch {
			sent[msg.ID] = true
		}
		return nil
	}

	for {
		select {
		case <-ctx.Done():
			return out, ctx.Err()
		case room := <-input.Events:
			if input.Room == "" || room == input.Room {
				if err := steer(); err != nil {
					return out, err
				}
			}
		case got := <-incoming:
			if got.Raw != "" {
				transcript = append(transcript, got.Raw)
			}
			if got.Err != nil {
				return out, &upstream.Failure{Stage: "Responses WebSocket 中断，未读消息保留", Cause: got.Err, Temporary: false}
			}
			ev := got.Event
			switch ev.Type {
			case "response.created":
				if responseID != "" {
					if completed == nil || queuedCall == nil {
						return out, fmt.Errorf("服务返回无法关联的 steering 续接")
					}
					// 新响应创建才证明追加输入进入了续接。
					content := "真人追加的消息：" + asJSON(queued)
					if chain != nil {
						*chain = append(*chain, completed.Message, model.ChatMessage{Role: "user", Content: content})
					}
					applied = append(applied, queued...)
					hooks.FinishUpdate(steerStep, "accepted", "追加消息已进入续接")
					call.Close()
					call, queuedCall = queuedCall, nil
					call.Start(content, steerStep)
					transcript = []string{got.Raw}
					steerStep, queued, completed = "", nil, nil
				}
				responseID, active = ev.Response.ID, true
				if err := steer(); err != nil {
					return out, err
				}
			case "response.completed", "response.incomplete":
				active = false
				result, err := m.decodeResponse(ev.Response)
				if err != nil {
					return out, err
				}
				result.Raw = strings.Join(transcript, "\n")
				invalid := result.Incomplete && ev.Response.IncompleteDetails.Reason != "steered" && len(queued) > 0 && len(result.Message.ToolCalls) == 0
				var resultErr error
				if invalid {
					resultErr = model.IncompleteError(result.IncompleteReason)
				}
				if result.DecodeError != nil {
					resultErr = result.DecodeError
				}
				completed = &result
				if err := call.Complete(result, resultErr); err != nil {
					return out, err
				}
				if input.Applied == nil {
					input.Applied = map[string]bool{}
				}
				for _, msg := range applied {
					input.Applied[msg.ID] = true
				}
				if resultErr != nil || queuedCall == nil {
					return result, resultErr
				}
				// 尚未启动的续接可释放预留。工具结果随后由应用按原调用配对。
				if len(result.Message.ToolCalls) > 0 {
					hooks.FinishUpdate(steerStep, "deferred", "本轮先执行工具，追加消息仍待后续请求读取")
					steerStep = ""
					return result, queuedCall.Release()
				}
			case "response.steer.failed":
				hooks.FinishUpdate(steerStep, "failed", "服务器没有接受这次追加")
				steerStep = ""
				if queuedCall != nil {
					if err := queuedCall.Release(); err != nil {
						return out, err
					}
					queuedCall.Close()
				}
				queued, queuedCall = nil, nil
				if completed != nil {
					return *completed, nil
				}
			case "response.failed", "error":
				m.applyEnvelopeUsage(&out, ev.Response, m.cache)
				detail := ev.Error
				if ev.Response.Error.Code != "" {
					detail = ev.Response.Error
				}
				failure := upstream.Rejection(0, detail.Code, detail.Type, detail.Message, 0)
				return out, upstream.WithExecutionEvidence(failure, active || completed != nil || queuedCall != nil || len(ev.Response.Output) > 0)
			}
		}
	}
}
