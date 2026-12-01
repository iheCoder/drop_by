package dropby

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"drop_by/internal/dropby/upstream"
)

var errActionStopped = fmt.Errorf("%w：该行动已停止", ErrStale)

func resumeNetworkWork(w Work, err error) bool {
	var disconnected *upstream.PreGenerationDisconnect
	if w.Kind == "explore" && w.ConversationID == "" && errors.As(err, &disconnected) {
		return true
	}
	return recoverableNetwork(err)
}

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
		var run ToolRun
		var result string
		err := e.Store.db.QueryRow(`SELECT id,status,result,created_at,reread_at FROM tool_runs WHERE work_id=? AND member_id=? AND call_id=? AND call_id<>''`, w.ID, m.ID, call.ID).Scan(&run.ID, &run.Status, &run.Result, &run.CreatedAt, &run.RereadAt)
		if err != nil && err != sql.ErrNoRows {
			return nil, err
		}
		if err == sql.ErrNoRows {
			result = asJSON(toolReceipt{Status: "not_executed"})
		} else if run.Status == "running" && call.Function.Name == "send_message" {
			// 新现场到达后只补交已发送的事实，不能为了拿回回执而执行旧稿。
			receipt, err := e.Store.interruptedSendReceipt(messageIDForRun(run.ID))
			if err != nil {
				return nil, err
			}
			run.Status, run.Result = "unconfirmed", ""
			if receipt.MessageID != "" {
				run.Status, run.Result = "succeeded", asJSON(receipt)
			}
			result = asJSON(run.receipt())
		} else if run.Status == "running" {
			var body string
			messageErr := e.Store.db.QueryRow(`SELECT body FROM messages WHERE id=?`, messageIDForRun(run.ID)).Scan(&body)
			if messageErr == nil {
				result = asJSON(map[string]string{"status": "succeeded", "message": body, "tool_run_id": run.ID, "started_at": run.CreatedAt})
			} else {
				result = asJSON(toolReceipt{ID: run.ID, Status: "unconfirmed", StartedAt: run.CreatedAt})
			}
		} else {
			result = asJSON(run.receipt())
		}
		messages = append(messages, ChatMessage{Role: "tool", ToolCallID: call.ID, Content: result, PendingDelivery: true})
	}
	presentRecallBatch(last.ToolCalls, messages[start:])
	return messages, nil
}
