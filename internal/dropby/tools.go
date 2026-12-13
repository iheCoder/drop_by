package dropby

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"drop_by/internal/dropby/tools/artifact"
)

// 执行身份只来自已核对的成员和工作。参数解码由所选工具自己负责，
// 例如搜索的原始字段不会再被私聊或作息工具的同名字段提前解码。
type toolUse struct {
	ctx          context.Context
	box          *Toolbox
	room         Conversation
	member       Member
	work         Work
	call         ToolCall
	run          ToolRun
	receiptSaved bool
	params       map[string]any
	evidence     json.RawMessage
}

type toolHandler func(*toolUse) (any, error)

func withArgs[A any](handle func(*toolUse, A) (any, error)) toolHandler {
	return inCurrentRoom(func(u *toolUse) (any, error) {
		var args A
		if err := json.Unmarshal(u.run.Arguments, &args); err != nil {
			return nil, fmt.Errorf("工具参数格式不正确")
		}
		return handle(u, args)
	})
}

// 普通工具在成员看到的会话版本上操作。直接接收原生参数或在事务内核对版本的
// 工具在目录中绑定自己的入口，不经过这里。JSON null 不能当成空对象执行。
func inCurrentRoom(handle toolHandler) toolHandler {
	return func(u *toolUse) (any, error) {
		if u.params == nil {
			return nil, fmt.Errorf("工具参数格式不正确")
		}
		if u.room.ID != "" {
			current, err := u.box.Store.Conversation(u.room.ID)
			if err != nil {
				return nil, err
			}
			if current.Revision != u.room.Revision {
				return nil, ErrStale
			}
		}
		return handle(u)
	}
}

// 读写其他聊天时先解析成员能进入的真实房间，回执仍属于最初发起的那次调用。
func (u *toolUse) targetRoom(id string) (Conversation, error) {
	if id == "" {
		return u.room, nil
	}
	return u.box.Store.accessibleConversation(u.member.ID, id)
}

func (t *Toolbox) Execute(ctx context.Context, c Conversation, m Member, w Work, call ToolCall) (string, error) {
	return t.newBatch().Execute(ctx, c, m, w, call)
}

func (t *Toolbox) execute(ctx context.Context, c Conversation, m Member, w Work, call ToolCall, skipped map[string]any) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// 停止是实际工作状态；同批后面的旧操作也不能越过停止。
	if w.ID != "" {
		var done func()
		ctx, done = t.Store.watchTool(ctx, w.ID)
		defer done()
		var status string
		err := t.Store.db.QueryRow(`SELECT status FROM work WHERE id=?`, w.ID).Scan(&status)
		if err != nil && err != sql.ErrNoRows {
			return "", err
		}
		if status == "stopped" || status == "superseded" {
			return "", errActionStopped
		}
	}
	if err := t.Store.checkMembership(c, m.ID); err != nil {
		return "", err
	}
	tool, allowed := t.lookup(m, c, w, call.Function.Name)
	if !allowed {
		return t.unavailable(ctx, w, m, call)
	}
	if strings.TrimSpace(call.ID) == "" {
		return "", fmt.Errorf("工具 %s 缺少调用 ID，无法配对执行结果", call.Function.Name)
	}
	canonical, err := decodeToolArguments([]byte(call.Function.Arguments))
	if err != nil {
		return "", err
	}
	call.Function.Arguments = asJSON(canonical)

	// 同一条模型 tool_call 的重放复用已有结果；新的调用 ID 是成员的新行动，
	// 不按相似文本去重。执行中断且结果不明时禁止盲目重放写操作。
	args, _ := canonical.(map[string]any)
	run := ToolRun{WorkID: w.ID, MemberID: m.ID, CallID: call.ID, ConversationID: c.ID, Name: call.Function.Name, Arguments: json.RawMessage(call.Function.Arguments), Status: "running", CreatedAt: now()}
	tool.prepare(&run, args)
	// 同一模型调用可能正由另一个协程执行。先等它交付回执，再走相同的恢复判断。
	release, err := t.Store.lockRequest(ctx, [3]string{w.ID, m.ID, call.ID})
	if err != nil {
		return "", err
	}
	defer release()
	// 直接以未执行状态落盘，避免进程退出后把从未下发的调用误报为执行中断。
	// beginToolRun 优先认领旧回执，即使旧版本已经执行了后续动作也不能改写历史。
	if skipped != nil {
		run.Status = "not_executed"
		run.Result = asJSON(skipped)
	}
	existed, err := t.Store.beginToolRun(&run)
	if err != nil {
		return "", err
	}

	if existed && run.Status != "running" {
		noteReusedTool(ctx, run.ID, run.Name, call.Function.Arguments, run.contextResult())
		return asJSON(run.receipt()), nil
	}
	if run.Status == "not_executed" {
		reason, _ := skipped["reason"].(string)
		noteBlockedTool(ctx, run.Name, call.Function.Arguments, reason)
		t.Hub.Publish(c.ID)
		return asJSON(run.receipt()), nil
	}
	if existed && tool.replay == noReplay {
		noteBlockedTool(ctx, run.Name, call.Function.Arguments, "结果不明，没有重放")
		return "", errUncertainTool
	}
	// 指向特定会话的读、写在目标实际解析后报告。个人探索调用工具时，群头仍显示探索。
	if t.Activity != nil && c.ID != "" && tool.label != "" {
		kind := "tools"
		if run.Name == "organize_context" {
			kind = "think"
		}

		defer t.Activity(Activity{ConversationID: c.ID, MemberID: m.ID, Kind: kind, Label: tool.label})()
	}
	toolStep := beginTool(ctx, run.ID, call.Function.Name, call.Function.Arguments, existed)
	// 已完成的调用已在上面返回。中断后真正重新读取时才更新读取时间。
	if existed && tool.replay == reread {
		run.RereadAt = now()
	}
	use := toolUse{ctx: ctx, box: t, room: c, member: m, work: w, call: call, run: run, params: args}
	result, err := tool.run(&use)
	status := "succeeded"
	if err != nil {
		status = "failed"
		failure := map[string]any{"error": err.Error(), "failed_at": now()}
		if len(use.evidence) > 0 {
			failure[run.Name] = use.evidence
		}
		result = failure
		if errors.Is(err, ErrBudget) {
			failure["status"] = "not_sent"
		}
		var transport *requestFailure
		if errors.As(err, &transport) {
			failure["execution_error"] = true
		}
		var pending *pendingResearchError
		if errors.As(err, &pending) {
			// 工具没有结束职责，但也没有发生执行故障。明确返回未完工作，
			// 模型可等待既有回报，不必把收尾反复尝试成新的后台任务。
			status = "waiting"
			result = map[string]any{"status": "waiting", "reason": err.Error(), "pending_work": pending.Work}
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, ErrStale) {
			status = "cancelled"
		}
	}
	// 完整工具返回值留在本地；旧上下文可以折叠，原始结果始终可回读。
	raw := asJSON(result)
	if !use.receiptSaved {
		if _, saveErr := t.Store.db.Exec(`UPDATE tool_runs SET result=?,status=?,reread_at=? WHERE id=?`, raw, status, run.RereadAt, run.ID); saveErr != nil {
			finishTool(ctx, toolStep, "failed", saveErr.Error())
			return "", saveErr
		}
	}
	run.Status, run.Result = status, raw
	finishTool(ctx, toolStep, status, run.contextResult())
	if !(run.Name == "send_message" && args["reaction"] != nil) && call.Function.Name != artifact.AppName {
		t.Hub.Publish(c.ID)
	}
	// 即使失败也返回实际记录 ID，成员可以如实说明失败的具体来由。
	if errors.Is(err, ErrBudget) || errors.Is(err, ErrStale) || errors.Is(err, context.Canceled) {
		return "", err
	}
	return asJSON(run.receipt()), nil
}

func decode(s string, out any) { _ = json.Unmarshal([]byte(s), out) }
