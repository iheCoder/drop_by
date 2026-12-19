package dropby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"drop_by/internal/dropby/model"
	"drop_by/internal/dropby/tools/memory"
)

// 按模型给出的顺序调用工具。每个调用都有独立回执，写入后也能继续查询或修改。
func (w *userMemoryReviewWindow) request(ctx context.Context, m Model, prompt string, in userMemoryReviewInput) (ChatMessage, error) {
	defs := []ToolDefinition{memory.Recall(), memory.Remember()}
	history := []ChatMessage{{Role: "system", Content: prompt}, {Role: "user", Content: asJSON(in), PendingDelivery: true}}
	for {
		if in.SourceNote != "" {
			history[0].Content = prompt + memoryNotePrompt
		}
		answer, err := m.Complete(ctx, history, defs, true)
		if memoryCapacity(err) && len(history) > 2 {
			// 主动查回的原件也可能超过容量。只有实际超限时才分段阅读，
			// 连同原查询一起保留在临时笔记里，可再次按记录号取原文。
			var parts []memoryReadingPart
			names := map[string]string{}
			for _, msg := range history[2:] {
				for _, call := range msg.ToolCalls {
					names[call.ID] = call.Function.Name
					parts = append(parts, readingPart(call.Function.Name, call.ID, "", call.Function.Arguments))
				}
				if msg.Role == "tool" {
					parts = append(parts, readingPart(names[msg.ToolCallID]+"_result", msg.ToolCallID, "", msg.Content))
				}
			}
			in.SourceNote, err = readMemoryParts(ctx, m, in.SourceNote, parts)
			if err != nil {
				return ChatMessage{}, err
			}
			// 回执笔记也要跨目录分页保留，避免下一页重新查询已经读过的材料。
			w.sourceNote = in.SourceNote
			history = history[:2]
			history[1].Content = asJSON(in)
			continue
		}
		if err != nil || len(answer.ToolCalls) == 0 {
			return answer, err
		}
		if err = model.ValidateToolCallIDs(answer.ToolCalls); err != nil {
			return ChatMessage{}, err
		}
		history = append(history, answer)
		for _, call := range answer.ToolCalls {
			var content string
			switch call.Function.Name {
			case "remember":
				content, err = w.remember(ctx, call.Function.Arguments)
			case "recall":
				content, err = w.recall(ctx, call)
			default:
				return ChatMessage{}, fmt.Errorf("整理时收到未知工具 %s", call.Function.Name)
			}
			if err != nil {
				if !errors.Is(err, ErrInvalidUserUnderstanding) {
					return ChatMessage{}, err
				}
				content = asJSON(map[string]string{"error": err.Error()})
			}
			history = append(history, ChatMessage{Role: "tool", ToolCallID: call.ID, Content: content, PendingDelivery: true})
		}
	}
}

// 一次调用中的 changes 同成同败。后续 recall 读取已提交的结果，下一次
// remember 沿用本次提交后的版本。所有聊天的处理进度由整理完成信号单独确认。
func (w *userMemoryReviewWindow) remember(ctx context.Context, arguments string) (string, error) {
	changes, err := parseMemoryChanges(arguments)
	if err != nil {
		return "", fmt.Errorf("%w：%v", ErrInvalidUserUnderstanding, err)
	}
	s := w.engine.Store
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err = s.writeReviewedChanges(ctx, tx, w.epoch, changes); err != nil {
		return "", err
	}
	results, err := memoryReceipts(ctx, tx, changes)
	if err != nil {
		return "", err
	}
	// 同轮后续回查要能看到刚撤回的误解，或移除已经遗忘的纠正。
	notes, err := memoryRows[storedMemoryCorrection](ctx, tx, "SELECT data FROM user_memory_corrections ORDER BY rowid")
	if err != nil {
		return "", err
	}
	if err = tx.Commit(); err != nil {
		return "", err
	}
	w.notes = notes
	w.epoch++
	w.engine.Hub.Publish("")
	return asJSON(map[string]any{"changes": results}), nil
}

func (w *userMemoryReviewWindow) recall(ctx context.Context, call ToolCall) (string, error) {
	q, err := memory.ParseQuery(call.Function.Arguments)
	var result any
	if err == nil {
		result, err = w.engine.Store.recall(ctx, "", q)
	}
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return asJSON(map[string]string{"error": err.Error()}), nil
	}

	if len(w.notes) == 0 {
		return asJSON(result), nil
	}
	raw := asJSON(result)
	tokens := json.NewDecoder(strings.NewReader(raw))
	seen := map[string]bool{}
	for {
		token, err := tokens.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		if value, ok := token.(string); ok {
			seen[value] = true
		}
	}
	corrections := relatedCorrections(w.notes, seen)
	if len(corrections) == 0 {
		return raw, nil
	}
	var page map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &page); err != nil {
		return "", err
	}
	page["prior_corrections"] = json.RawMessage(asJSON(corrections))
	return asJSON(page), nil
}
