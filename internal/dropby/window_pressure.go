package dropby

import (
	"context"
	"fmt"

	"drop_by/internal/observe"
)

// 容量状态跟随执行断点，在行动完成时与窗口一同提交。它们不参与模型输入。
// PendingBefore 只在原生压缩已经完成、下一次完整请求尚未核对时使用。
type windowPressure struct {
	LastReminder   float64 `json:"last_reminder_percent,omitempty"`
	Consecutive    int     `json:"consecutive,omitempty"`
	HandledHistory string  `json:"handled_history,omitempty"`
	PendingBefore  int     `json:"pending_before_tokens,omitempty"`
}
type windowPressureKey struct{}

type windowRequest struct {
	messages []ChatMessage
	raw      []byte
	tokens   int
	reminder float64
}

func percentUsed(tokens, limit int) float64 { return 100 * float64(tokens) / float64(limit) }

func (m *modelCall) inputLimit() int {
	capacity := m.ContextTokenBudget
	if capacity == 0 {
		capacity = 100_000
	}
	return capacity - m.maxOutputTokens
}

// 本地估算被供应商拒绝后仅收紧该次重试的硬容量，不改变配置比例的分母。
func (m *modelCall) hardInputLimit() int {
	if m.rejectedInput > 0 {
		return min(m.inputLimit(), m.rejectedInput-1)
	}
	return m.inputLimit()
}

func (m *modelCall) buildWindow(messages []ChatMessage, defs []ToolDefinition, jsonOutput bool, reminder float64) ([]byte, error) {
	return m.encodeWindow(messages, defs, jsonOutput, reminder, true)
}
func (m *modelCall) encodeWindow(messages []ChatMessage, defs []ToolDefinition, jsonOutput bool, reminder float64, hydrate bool) ([]byte, error) {
	ordered, boundary := memberRequestMessages(messages)
	if reminder > 0 {
		// 另建请求尾部，不能写入历史、缓存边界或随后要压缩的材料。
		ordered = append(ordered[:len(ordered):len(ordered)], ChatMessage{Role: "user", Content: fmt.Sprintf("当前工作窗口已占可用输入容量的 %.1f%%。请判断现在使用 organize_context，能否为后续对话省下输入开销，或减少无关内容的干扰。", reminder)})
	}
	if hydrate {
		var err error
		ordered, err = m.Store.attachVision(ordered)
		if err != nil {
			return nil, err
		}
	}
	return m.backend.Build(ordered, boundary, defs, jsonOutput, m.outputSchema)
}

// 小窗口继续走原有的保守上界快速路径。上界触线时，使用当前接入点的
// 计数方式核对。压后总是重算，计入工具、最新现场以及本次要附的提醒。
func (m *modelCall) measureWindow(ctx context.Context, messages []ChatMessage, defs []ToolDefinition, jsonOutput, exact bool) (windowRequest, error) {
	req := windowRequest{messages: messages}
	limit := m.inputLimit()
	if limit <= 0 {
		return req, fmt.Errorf("%w：上下文容量配置不足以预留本次输出", ErrContextCapacity)
	}
	encode := func(input []ChatMessage) ([]byte, error) { return m.buildWindow(input, defs, jsonOutput, req.reminder) }
	estimate := func(input []ChatMessage) ([]byte, error) {
		return m.encodeWindow(input, defs, jsonOutput, req.reminder, false)
	}
	var err error
	req.raw, err = encode(messages)
	if err != nil {
		return req, err
	}
	imageCount := visionInputCount(req.raw)
	count := func() (int, error) {
		if imageCount > 0 && m.TokenCounting == "local" {
			n, err := m.backend.Estimate(messages, estimate)
			// Local mode uses a separate approximate allowance for visual tokens, never Base64 byte length.
			return n + imageCount*2048, err
		}
		if m.TokenCounting == "local" {
			return m.backend.Estimate(messages, encode)
		}
		return m.countResponseInput(ctx, req.raw)
	}
	if !exact {
		if imageCount > 0 {
			req.tokens, err = count()
		} else {
			req.tokens, err = m.backend.Estimate(messages, estimate)
		}
		if err != nil {
			return req, err
		}
		if req.tokens <= m.hardInputLimit() && (m.pressure == nil || percentUsed(req.tokens, limit) < m.Config.windowPolicy().ReminderPercent) {
			return req, nil
		}
	}
	if exact || (m.TokenCounting != "local" && imageCount == 0) {
		req.tokens, err = count()
	}
	if err != nil {
		return req, fmt.Errorf("无法核对实际输入容量：%w", err)
	}
	if m.pressure == nil || req.tokens > m.hardInputLimit() {
		return req, nil
	}
	percent := percentUsed(req.tokens, limit)
	cfg := m.Config.windowPolicy()
	if percent < cfg.ReminderPercent || (m.pressure.LastReminder > 0 && percent < m.pressure.LastReminder+cfg.ReminderGrowth) {
		return req, nil
	}
	// 提醒本身也占容量。若只有这句话使原本可发的输入超限，保留可发的正文。
	bare := req
	req.reminder = percent
	req.raw, err = encode(messages)
	if err != nil {
		return req, err
	}
	req.tokens, err = count()
	if err == nil && req.tokens > m.hardInputLimit() {
		return bare, nil
	}
	return req, err
}

func saveWindow(ctx context.Context, messages []ChatMessage) error {
	if save, ok := ctx.Value(preparedContextKey{}).(savePreparedContext); ok {
		return save(messages)
	}
	return nil
}

// 只在实际采用的完整窗口上更新状态。核对一个用于比较的候选片段，
// 或者在同一个高占用窗口上继续正常生成，都不能算作一次压缩。
func (m *modelCall) observeWindow(ctx context.Context, req windowRequest, persist bool) error {
	state := m.pressure
	if state == nil {
		if persist {
			return saveWindow(ctx, req.messages)
		}
		return nil
	}
	old := *state
	cfg, limit := m.Config.windowPolicy(), m.inputLimit()
	percent := percentUsed(req.tokens, limit)
	high := percent >= cfg.CompactPercent
	if !high {
		state.Consecutive = 0
	} else if state.PendingBefore > 0 {
		state.Consecutive++
	}
	if percent < cfg.ReminderPercent {
		state.LastReminder = 0
	}
	state.PendingBefore = 0
	if persist || old != *state {
		if err := saveWindow(ctx, req.messages); err != nil {
			*state = old
			return err
		}
	}
	if old.PendingBefore > 0 {
		if tr := observe.Current(ctx); tr != nil {
			status := "succeeded"
			if state.Consecutive >= cfg.ConsecutiveLimit {
				status = "failed"
			}
			tr.Write(observe.Step{ID: tr.NewID("step"), CallID: tr.Call(), ParentID: tr.Compact(), Kind: "request", Name: "compact_capacity", Status: status,
				Summary: fmt.Sprintf("完整输入 %d → %d，可用 %d，剩余 %d，连续未降线 %d 次", old.PendingBefore, req.tokens, limit, limit-req.tokens, state.Consecutive),
				Output:  asJSON(map[string]any{"before_tokens": old.PendingBefore, "after_tokens": req.tokens, "input_limit": limit, "remaining_tokens": limit - req.tokens, "threshold_percent": cfg.CompactPercent, "consecutive": state.Consecutive})})
		}
	}
	if old.PendingBefore > 0 && high && state.Consecutive >= cfg.ConsecutiveLimit {
		return m.compactionLimitError(req.tokens)
	}
	return nil
}

func (m *modelCall) compactionLimitError(tokens int) error {
	return fmt.Errorf("%w：连续 %d 次系统压缩后完整请求仍达到 %g%% 触发线，本次 %d / %d 个输入 token", ErrContextCapacity, m.pressure.Consecutive, m.Config.windowPolicy().CompactPercent, tokens, m.inputLimit())
}
