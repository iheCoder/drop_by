package dropby

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"drop_by/internal/dropby/model"
	"drop_by/internal/dropby/upstream"
)

// completeModel 让一次工具循环继续使用压缩后的上下文。普通 Model（包括测试替身）
// 无需实现压缩；HTTP 边界仍负责所有调用的容量检查，包括只有一次请求的核对阶段。
func completeModel(ctx context.Context, model Model, messages *[]ChatMessage, defs []ToolDefinition, jsonOutput bool) (ChatMessage, error) {
	if httpModel, ok := model.(*HTTPModel); ok {
		return httpModel.complete(ctx, *messages, defs, jsonOutput, messages)
	}
	return model.Complete(ctx, *messages, defs, jsonOutput)
}

// 计数重试和记录归应用管理，计数请求的字段及用量由供应商解释。
func (m *modelCall) countResponseInput(ctx context.Context, raw []byte) (int, error) {
	counter, ok := m.backend.(model.InputCounter)
	if !ok {
		return 0, fmt.Errorf("%w：当前接入点未提供精确输入计数", ErrContextCapacity)
	}
	payload, err := counter.CountBody(raw)
	if err != nil {
		return 0, err
	}
	var count int
	var previous string
	attempt := 0
	err = retryRequest(ctx, func() error {
		attempt++
		requestCtx, id, finish := m.beginPreparationRequest(ctx, attempt, previous, "input_tokens", "输入计数", payload)
		previous = id
		value, response, err := counter.Count(requestCtx, payload)
		count = value
		finish(response, err)
		return err
	})
	return count, classifyRouteFailure(upstream.BeforeGeneration(err), modelResult{})
}

// 在本次选中的模型上处理容量。提前压缩只面向持续的成员工作窗口；
// 其他一次性请求继续使用已有的硬上限恢复，非原生接入点沿用来源回读。
func (m *modelCall) prepareWindow(ctx context.Context, messages []ChatMessage, defs []ToolDefinition, jsonOutput bool) (windowRequest, error) {
	measure := func(window []ChatMessage, exact bool) (windowRequest, error) {
		if loader, ok := m.backend.(model.ToolHistorySession); ok {
			var err error
			window, err = loader.PrepareToolHistory(window, defs)
			if err != nil {
				return windowRequest{}, err
			}
		}
		return m.measureWindow(ctx, window, defs, jsonOutput, exact)
	}
	pending := m.pressure != nil && m.pressure.PendingBefore > 0
	// 已有连续未达标记录时，解除错误也需要核对本次完整输入。
	full, err := measure(messages, pending || (m.pressure != nil && m.pressure.Consecutive > 0))
	if err != nil {
		return full, err
	}
	messages = full.messages
	limit := m.hardInputLimit()
	// 上次压缩的原生候选若还超硬限，先走分段回读，再以选定的完整请求结算。
	if !pending || full.tokens <= limit {
		if err = m.observeWindow(ctx, full, false); err != nil {
			return full, err
		}
	}
	_, native := m.backend.(model.CompactionSession)
	early := m.pressure != nil && native && percentUsed(full.tokens, m.inputLimit()) >= m.Config.windowPolicy().CompactPercent
	if full.tokens <= limit && !early {
		return full, nil
	}

	core, history, next := splitCompactionWindow(messages)
	freshHistory := len(history) > 0 && (m.pressure == nil || m.pressure.HandledHistory == "" || historyFingerprint(history) != m.pressure.HandledHistory)
	if full.tokens <= limit && !freshHistory {
		// 同一失败断点原样恢复不能继续偷跑生成。若后来有新的已读材料，
		// 仍允许一次正常压缩来解除问题，连续次数只在实际降线时清零。
		if m.pressure != nil && m.pressure.HandledHistory != "" && m.pressure.Consecutive >= m.Config.windowPolicy().ConsecutiveLimit {
			return full, m.compactionLimitError(full.tokens)
		}
		return full, nil
	}
	var canReadResults, canReadHistory, canReadSkills bool
	for _, def := range defs {
		canReadResults = canReadResults || def.Function.Name == "external_recall"
		canReadHistory = canReadHistory || def.Function.Name == "recall"
		canReadSkills = canReadSkills || def.Function.Name == "load_skill"
	}
	tooLarge := func(req windowRequest) error {
		if m.TokenCounting == "local" {
			return fmt.Errorf("%w：本地估算续接需要 %d 个输入 token，可用 %d，原始记录已保留", ErrContextCapacity, req.tokens, limit)
		}
		return fmt.Errorf("%w：续接仍需 %d 个输入 token，可用 %d，原始记录已保留", ErrContextCapacity, req.tokens, limit)
	}
	accept := func(req windowRequest) (windowRequest, error) { return req, m.observeWindow(ctx, req, true) }

	// 仅在硬容量不足时动待交付的内容。逐个换出最大的可回读项，
	// 短结果以及同批失败回执仍完整交给成员。
	if full.tokens > limit {
		required := slices.Concat(core, next)
		current := full
		if len(history) > 0 {
			current, err = measure(required, false)
			if err != nil {
				return current, err
			}
		}
		deferred := false
		for current.tokens > limit || (m.rejectedInput > 0 && !deferred && canReadResults) {
			if !deferLargestSource(required, canReadHistory, canReadResults, canReadSkills) {
				if current.tokens > limit {
					if pending {
						if err = m.observeWindow(ctx, full, true); err != nil {
							return full, err
						}
					}
					return current, tooLarge(current)
				}
				break
			}
			deferred = true
			current, err = measure(required, true)
			if err != nil {
				return current, err
			}
		}
		if deferred {
			core, next = required[:len(core)], required[len(core):]
			full, err = measure(slices.Concat(core, history, next), true)
			if err != nil {
				return full, err
			}
			if full.tokens <= limit {
				return accept(full)
			}
		}
		if len(history) == 0 {
			return full, tooLarge(full)
		}
	}

	compact := func(material []ChatMessage, before windowRequest) (windowRequest, error) {
		// 恢复期间收到新材料或候选仍超硬限，需要第二次压缩时，
		// 先把上一轮的完整请求核对完，避免覆盖未结算的那一次。
		if m.pressure != nil && m.pressure.PendingBefore > 0 {
			if err := m.observeWindow(ctx, before, true); err != nil {
				return before, err
			}
		}
		item, err := m.compactHistory(ctx, material, defs, before.tokens)
		if err != nil {
			return windowRequest{}, err
		}
		// 独立压缩返回的摘要不恢复工具。直接能力由新窗口声明，按需能力
		// 只恢复刚被压走且当前仍可用的那些；还在待交付批次中的发现照常回放。
		window := slices.Concat(core, []ChatMessage{item}, restoreDiscoveredTools(material, next, defs), next)
		// 原生调用已经完成。成员断点先保存返回值与待核对标志；若计数请求
		// 失败，恢复只补做计数。核对结果和连续次数由 observeWindow 同时提交。
		if m.pressure != nil {
			_, preparedHistory, _ := splitCompactionWindow(window)
			m.pressure.HandledHistory = historyFingerprint(preparedHistory)
			m.pressure.PendingBefore = before.tokens
			if err = saveWindow(ctx, window); err != nil {
				return windowRequest{}, err
			}
		}
		result, err := measure(window, true)
		if err != nil {
			if m.pressure == nil {
				if _, _, checkErr := boundedRequest(window, limit+m.maxOutputTokens, m.maxOutputTokens, m.backend.Estimate, func(input []ChatMessage) ([]byte, error) { return m.responseBody(input, defs, jsonOutput) }); checkErr == nil {
					if saveErr := saveWindow(ctx, window); saveErr != nil {
						return result, saveErr
					}
				}
			}
			return result, fmt.Errorf("压缩后容量核对未完成：%w", err)
		}
		if result.tokens <= limit {
			return accept(result)
		}
		return result, nil
	}
	best := full
	if native && freshHistory {
		best, err = compact(history, full)
		if err != nil {
			return best, err
		}
		if best.tokens <= limit {
			return best, nil
		}
		// 提前压缩偶尔会返回更大的窗口。原请求装得下时仍能继续，
		// 不允许一个过大的压缩候选把可发的工作变成硬容量错误。
		if full.tokens <= limit {
			if m.pressure != nil {
				m.pressure.HandledHistory = historyFingerprint(history)
			}
			return accept(full)
		}
	}

	// 供应商有时会保留已读长原话。回到原历史换出可回读的正文。
	// 能发就继续；只有材料确实变小且仍过硬上限，才再付费压缩一次。
	shorter, changed := referenceOldContext(history, canReadHistory, canReadResults)
	if changed {
		candidate, err := measure(slices.Concat(core, shorter, next), true)
		if err != nil {
			return candidate, err
		}
		if candidate.tokens <= limit {
			return accept(candidate)
		}
		if native && candidate.tokens < full.tokens {
			retry, err := compact(shorter, candidate)
			if err != nil {
				return retry, err
			}
			if retry.tokens <= limit {
				return retry, nil
			}
			if retry.tokens < best.tokens {
				best = retry
			}
		}
	}
	if canReadResults || canReadHistory || canReadSkills {
		window := slices.Clone(best.messages)
		for deferLargestSource(window, canReadHistory, canReadResults, canReadSkills) {
			candidate, err := measure(window, true)
			if err != nil {
				return candidate, err
			}
			if candidate.tokens <= limit {
				return accept(candidate)
			}
			best = candidate
		}
	}
	if m.pressure != nil && m.pressure.PendingBefore > 0 {
		if err = m.observeWindow(ctx, best, true); err != nil {
			return best, err
		}
	}
	return best, tooLarge(best)
}

// 只比较送入原生压缩的已读材料。时间、最新现场或待交付项的变化不值得
// 为同一份历史再调用一次；新读过的聊天或工具结果自然形成不同指纹。
func historyFingerprint(history []ChatMessage) string {
	// 恢复声明会从“待补回的名字”变为原生定义，同一份已读材料不应为此再次付费压缩。
	if slices.ContainsFunc(history, ChatMessage.IsToolDeclaration) {
		history = slices.DeleteFunc(slices.Clone(history), ChatMessage.IsToolDeclaration)
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(asJSON(history))))
}

// 请求组装已把当前现场和行动说明移到末尾。压缩只接收已读前缀，遇到
// 待交付工具回执时把原 assistant 批次一并保留，确保每个 call_id 都成对。
func splitCompactionWindow(messages []ChatMessage) (core, history, next []ChatMessage) {
	messages, _ = orderMemberWindow(messages, true)
	var live, transcript []ChatMessage
	for _, item := range messages {
		switch {
		case item.IsToolDeclaration():
			// 声明属于它原先出现的位置，不是应挪到人格前缀的开发者指令。
			transcript = append(transcript, item)
		case item.Role == "system" || item.Role == "developer":
			core = append(core, item)
		case item.Role == "user" && len(item.ResponseItems) == 0 && strings.HasPrefix(item.Content, organizedContextPrefix):
			core = append(core, item)
		case sceneFields(item) != nil || (item.Role == "user" && len(item.ResponseItems) == 0 && strings.HasPrefix(item.Content, actionCausePrefix)):
			live = append(live, item)
		default:
			transcript = append(transcript, item)
		}
	}
	boundary, assistant := len(transcript), -1
	for i, item := range transcript {
		if item.Role == "assistant" {
			assistant = i
		}
		if item.PendingDelivery {
			boundary = i
			if item.Role == "tool" && assistant >= 0 {
				boundary = assistant
			}
			break
		}
	}
	history, goal := retainActionSource(transcript[:boundary], live)
	// 只有本地声明时没有可供摘要的对话。继续保留原来的位置，尤其是首次
	// 生成前容量已满时，不为一个空的聊天窗口调用独立压缩接口。
	if !slices.ContainsFunc(history, func(m ChatMessage) bool { return !m.IsToolDeclaration() }) {
		return core, nil, slices.Concat(history, goal, transcript[boundary:], live)
	}
	return core, history, slices.Concat(goal, transcript[boundary:], live)
}

// 行动来由通常只带任务与消息 ID，原话已经在历史中去重。容量恢复时把这条
// 仍在处理的原话单独带上，避免只留下一个 ID 或由压缩替成员解释它。
func retainActionSource(history, live []ChatMessage) ([]ChatMessage, []ChatMessage) {
	var source string
	for _, item := range live {
		if raw, ok := strings.CutPrefix(item.Content, actionCausePrefix); ok {
			var cause struct {
				Trigger Work `json:"trigger"`
			}
			if json.Unmarshal([]byte(raw), &cause) == nil {
				source = cause.Trigger.SourceID
			}
		}
	}
	if source == "" {
		return history, nil
	}
	for i, item := range history {
		prefix, messages, ok := messageBlock(item)
		if !ok {
			continue
		}
		for j, message := range messages {
			if message.ID == source {
				remaining := slices.Delete(messages, j, j+1)
				kept := slices.Clone(history)
				if len(remaining) == 0 {
					kept = slices.Delete(kept, i, i+1)
				} else {
					kept[i].Content = prefix + asJSON(remaining)
				}
				goal := appendDeliveredMessages(nil, []Message{message})
				goal[0].VisionRetired = item.VisionRetired
				return kept, goal
			}
		}
	}
	return history, nil
}

// 原生压缩只接收历史，使用供应商默认的推理续接。应用拥有的最新现场留在
// 外面，原生返回项按原顺序整体回传，包括供应商保留的用户消息。
func (m *modelCall) compactHistory(ctx context.Context, history []ChatMessage, defs []ToolDefinition, count int) (msg ChatMessage, err error) {
	compactor, ok := m.backend.(model.CompactionSession)
	if !ok {
		return ChatMessage{}, fmt.Errorf("%w：当前接入点未提供原生压缩", ErrContextCapacity)
	}
	encode := func(input []ChatMessage) ([]byte, error) {
		raw, err := m.responseBody(input, defs, false)
		if err != nil {
			return nil, err
		}
		return compactor.CompactBody(raw)
	}
	compactBody, err := encode(history)
	if err != nil {
		return ChatMessage{}, err
	}
	// 预留只针对发给压缩的旧输入。
	if upper, err := m.backend.Estimate(history, encode); err == nil {
		count = min(count, upper)
	}
	reserve := m.reserveMicros(count, m.maxOutputTokens)
	stepID := beginCompact(ctx, modelTraceInput(compactBody))
	var call usageReservation
	settled := false
	var actual int64
	var result modelResult
	defer func() {
		finishCompact(ctx, stepID, result.Raw, err, settled, actual, reserve, call, m.apiKey)
	}()
	call, err = m.Store.reserveCall(ctx, m.Config, reserve, m.Provider, m.Model, "compact")
	if err != nil {
		return ChatMessage{}, &modelAccountingError{err}
	}
	defer func() { m.Store.finishUsageCall(call, scrub(modelFailureReason(result, err), m.apiKey), err != nil) }()
	if err = m.Store.sending(call); err != nil {
		return ChatMessage{}, &modelAccountingError{err}
	}
	result, err = compactor.Compact(ctx, compactBody)
	if result.CostError != nil {
		return ChatMessage{}, result.CostError
	}
	if result.HasUsage {
		actual = result.CostMicros
		if e := m.Store.recordReceipt(call, usageReceipt{actual, result.Usage, ""}, failureReason(err)); e != nil {
			return ChatMessage{}, &modelAccountingError{e}
		}
		settled = true
	} else if err != nil {
		if e := m.releaseUnsent(call, err); e != nil {
			return ChatMessage{}, e
		}
	}
	if err != nil {
		return ChatMessage{}, fmt.Errorf("上下文压缩尚未完成：%w", requestEnded(classifyRouteFailure(err, result)))
	}
	if len(result.Message.ResponseItems) > 0 {
		return result.Message, nil
	}
	return ChatMessage{}, fmt.Errorf("%w：服务未返回可续接的压缩记录", ErrContextCapacity)
}
