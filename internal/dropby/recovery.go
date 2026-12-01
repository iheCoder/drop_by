package dropby

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

var errActionStopped = fmt.Errorf("%w：该行动已停止", ErrStale)

// 不新增恢复计数或网络状态机。可恢复的网络错误回到原工作，沿用个人时钟间隔；
// 用户停止和永久参数错误不会因这个分支复活，历史 failed 也不会批量重放。
func recoverableNetwork(err error) bool {
	var ended *finishedRequestError
	if errors.As(err, &ended) {
		return false
	}
	var failure *requestFailure
	return errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &failure) && failure.Temporary)
}

// 同批工具可能只完成了一部分。已经落盘的结果必须交付；未执行的旧调用
// 以真实状态配对，模型看到新条件后可另作选择，而不是先执行过时的发送。
func (e *Engine) resumeReceipts(messages []ChatMessage, w Work, m Member) ([]ChatMessage, error) {
	if len(messages) == 0 || messages[len(messages)-1].Role != "assistant" {
		return messages, nil
	}
	last := messages[len(messages)-1]
	if len(last.ToolCalls) == 0 {
		return append(messages[:len(messages)-1], ChatMessage{Role: "user", Content: "上次尚未完成发布的内容：" + last.Content, PendingDelivery: true}), nil
	}
	start := len(messages)
	for _, call := range last.ToolCalls {
		var id, status, result string
		err := e.Store.db.QueryRow(`SELECT id,status,result FROM tool_runs WHERE work_id=? AND member_id=? AND call_id=? AND call_id<>''`, w.ID, m.ID, call.ID).Scan(&id, &status, &result)
		if err != nil && err != sql.ErrNoRows {
			return nil, err
		}
		if err == sql.ErrNoRows {
			result = asJSON(map[string]string{"status": "not_executed", "reason": "恢复时先结合最新情况重新决定"})
		} else if status == "running" && call.Function.Name == "send_message" {
			// 新现场到达后只补交已发送的事实，不能为了拿回回执而执行旧稿。
			receipt, err := e.Store.interruptedSendReceipt(messageIDForRun(id))
			if err != nil {
				return nil, err
			}
			if receipt.MessageID != "" {
				result = asJSON(map[string]any{"tool_run_id": id, "status": "succeeded", "result": receipt})
			} else {
				result = asJSON(map[string]string{"status": "unconfirmed", "tool_run_id": id})
			}
		} else if status == "running" {
			var body string
			messageErr := e.Store.db.QueryRow(`SELECT body FROM messages WHERE id=?`, messageIDForRun(id)).Scan(&body)
			if messageErr == nil {
				result = asJSON(map[string]string{"status": "succeeded", "message": body})
			} else {
				result = asJSON(map[string]string{"status": "unconfirmed", "tool_run_id": id})
			}
		} else {
			result = fmt.Sprintf(`{"tool_run_id":%q,"status":%q,"result":%s}`, id, status, result)
		}
		messages = append(messages, ChatMessage{Role: "tool", ToolCallID: call.ID, Content: result, PendingDelivery: true})
	}
	presentRecallBatch(last.ToolCalls, messages[start:])
	return messages, nil
}
