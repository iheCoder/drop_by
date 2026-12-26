package dropby

import (
	"context"
	"encoding/json"
	"errors"

	"drop_by/internal/dropby/model"
)

type steeringKey struct{}
type steeringInput = model.SteeringInput

// 只将真人追加内容送入 steering。事件只是唤醒提示，SQLite 才是可靠来源，
// 因而连接失败或通知合并都不会消耗未读位置；同伴发言仍在普通行动边界接续。
func (e *Engine) completeMemberModel(ctx context.Context, c Conversation, seen *int64, messages *[]ChatMessage, defs []ToolDefinition) (ChatMessage, error) {
	cfg := e.Config.Models
	enabled := cfg.route(sceneFromContext(ctx)).steeringEnabled()
	if pool := cfg.poolForCall(ctx); pool != nil {
		// 若备用项支持追加消息，也须在本次请求之前开始监听。实际发送仍由当前供应商决定。
		enabled = false
		for _, item := range pool.remaining {
			if cfg.Providers[item.Provider].steeringEnabled() {
				enabled = true
				break
			}
		}
	}
	// 个人空间没有当前聊天室。真人发言走对应房间的唤醒，可在现有工具批次结束后让位。
	if !enabled || c.ID == "" {
		return completeModel(ctx, e.Model, messages, defs, true)
	}
	events, unsubscribe := e.Hub.Subscribe()
	defer unsubscribe()
	input := &steeringInput{Applied: map[string]bool{}, Events: events, Room: c.ID}
	input.Read = func() ([]model.Update, error) {
		all, err := e.Store.messagesAfter(c.ID, *seen, 0, -1)
		var human []model.Update
		for _, msg := range all {
			if msg.AuthorID == "user" && msg.VoiceCall == 0 {
				// Text-only steering must not acknowledge an image it did not deliver.
				if len(msg.Images) > 0 {
					break
				}
				if msg.ReplyTo != "" && e.Store.messageHasImages(msg.ConversationID, msg.ReplyTo) {
					break
				}
				e.Store.attachRequestedSkills(&msg)
				update := model.Update{ID: msg.ID, Data: json.RawMessage(asJSON(msg))}
				if len(msg.RequestedSkills) > 0 && input.RemainingInput != nil && len(asJSON(append(human, update))) > *input.RemainingInput {
					break
				}
				human = append(human, update)
			}
		}
		return human, err
	}
	reply, err := completeModel(context.WithValue(ctx, steeringKey{}, input), e.Model, messages, defs, true)
	if err == nil {
		arrived, readErr := e.Store.messagesAfter(c.ID, *seen, 0, -1)
		if readErr != nil {
			return reply, readErr
		}
		// 只能推进连续已应用的原文；夹在其中的 BOT 消息不能被人类 steering 跳过。
		for _, msg := range arrived {
			if !input.Applied[msg.ID] {
				break
			}
			*seen = msg.Seq
		}
	}
	return reply, err
}

// 连接如何续接由供应商决定。每一次可能计费的响应仍由应用预留、结算
// 和记录，供应商包只接收这四种操作，不依赖 SQLite 或观测库。
func (m *modelCall) steeringHooks(ctx context.Context) model.SteeringHooks {
	var previous string
	return model.SteeringHooks{
		Reserve: func(inputTokens int) (model.SteeringCall, error) {
			reserve := m.reserveMicros(inputTokens, m.maxOutputTokens) + m.webReserve
			call, err := m.Store.reserveCall(ctx, m.Config, reserve, m.Provider, m.Model, "")
			if err != nil {
				return nil, &modelAccountingError{err}
			}
			return &steeringBill{model: m, ctx: ctx, call: call, reserve: reserve}, nil
		},
		BeginConnection: func(dialCtx context.Context, attempt int) (context.Context, func(error)) {
			requestCtx, id, finish := m.beginPreparationRequest(dialCtx, attempt, previous, "websocket", "建立连接", nil)
			previous = id
			return requestCtx, func(err error) { finish("", err) }
		},
		SendUpdate: func(body string, err error) string {
			if err != nil {
				return noteSteering(ctx, body, "failed", scrub(err.Error(), m.apiKey))
			}
			return noteSteering(ctx, body, "started", "")
		},
		FinishUpdate: func(id, status, detail string) { finishSteering(ctx, id, status, detail) },
	}
}

type steeringBill struct {
	model   *modelCall
	ctx     context.Context
	call    usageReservation
	step    string
	reserve int64
	failed  bool
	reason  string
}

func (b *steeringBill) Sending() error { return b.model.Store.sending(b.call) }

func (b *steeringBill) Start(body, parent string) {
	b.step = b.model.beginModelAttempt(b.ctx, body, 1, "", parent)
}

func (b *steeringBill) Complete(result model.Result, failure error) (err error) {
	var actual int64
	settled := false
	defer func() {
		if saveErr := b.model.recordNativeWeb(b.ctx, result, b.call); saveErr != nil {
			err = errors.Join(err, saveErr)
		}
		if err != nil {
			failure = err
		}
		b.model.finishModelAttempt(b.ctx, b.step, result, failure, settled, actual, b.reserve, b.call)
	}()
	b.failed = failure != nil
	b.reason = scrub(modelFailureReason(result, failure), b.model.apiKey)
	if result.CostError != nil {
		b.reason = result.CostError.Error()
		return result.CostError
	}
	if !result.HasUsage {
		if failure != nil {
			return b.model.releaseUnsent(b.call, failure)
		}
		return nil
	}
	actual = result.CostMicros
	if err := b.model.Store.recordReceipt(b.call, usageReceipt{actual, result.Usage, usageOutcome(b.ctx, result)}, b.reason); err != nil {
		return &modelAccountingError{err}
	}
	settled = true
	return nil
}

func (b *steeringBill) Release() error {
	return b.model.Store.settleCall(b.call, 0, responseUsage{}, "released")
}

func (b *steeringBill) Close() {
	b.model.Store.finishUsageCall(b.call, b.reason, b.failed)
}
