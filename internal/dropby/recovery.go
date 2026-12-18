package dropby

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"drop_by/internal/dropby/upstream"
)

var errActionStopped = fmt.Errorf("%w：该行动已停止", ErrStale)

func resumeNetworkWork(w Work, err error) bool {
	var disconnected *upstream.PreGenerationDisconnect
	// 计数和握手断开时还没发送正式生成。聊天和个人探索都可以从原断点继续。
	if (w.Kind == "chat" || (w.Kind == "explore" && w.ConversationID == "")) && errors.As(err, &disconnected) {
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
		run := ToolRun{WorkID: w.ID, MemberID: m.ID, CallID: call.ID, Name: call.Function.Name, Arguments: json.RawMessage(call.Function.Arguments)}
		var result string
		err := e.Store.recordedToolRun(&run)
		if errors.Is(err, errToolCallConflict) {
			// 新指令借用了另一条指令的编号。和正常执行一样返回这次的失败，
			// 不能把旧动作的成功交给它，也不影响余下能正确配对的回执。
			result = asJSON(map[string]string{"status": "failed", "error": err.Error()})
		} else if err == sql.ErrNoRows {
			result = asJSON(toolReceipt{Status: "not_executed"})
		} else if err != nil {
			return nil, err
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
		} else if run.Status == "running" && run.Name == "chat_card" {
			// 发卡后、写回执前中断，只能认领这次真正发布的卡。参与或查看已有卡
			// 没有新消息可作凭据，按未确认交付，不能借用其他消息的正文冒充结果。
			var args cardArgs
			if err := json.Unmarshal(run.Arguments, &args); err != nil {
				return nil, err
			}
			run.Status, run.Result = "unconfirmed", ""
			if args.MessageID == "" {
				id := messageIDForRun(run.ID)
				var published bool
				var err error
				if args.Kind == "question" {
					// 选择题允许跨聊天发布，归属用实际消息、作者和这次工作核对。
					err = e.Store.db.QueryRow("SELECT EXISTS(SELECT 1 FROM messages m JOIN message_questions q ON m.id=q.message_id WHERE m.id=? AND m.author_id=? AND m.work_id=?)", id, m.ID, w.ID).Scan(&published)
				} else {
					published, err = cardWasPublished(e.Store.db, id, w.ID, m.ID, w.ConversationID, args.Kind)
				}
				if err != nil {
					return nil, err
				}
				if published {
					run.Status, run.Result = "succeeded", asJSON(map[string]string{"message_id": id, "kind": args.Kind})
				}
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
		messages = append(messages, toolResponseMessage(call, result))
	}
	presentRecallBatch(last.ToolCalls, messages[start:])
	return messages, nil
}
