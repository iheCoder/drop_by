package dropby

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"

	"drop_by/internal/dropby/tools/browser"
	"drop_by/internal/dropby/tools/chat"
	"drop_by/internal/dropby/tools/web"
)

type Toolbox struct {
	// 工具记录中已有成员、工作和调用身份，由服务传入，成员只提供浏览动作。
	sessions *browser.Manager
	browser  func(context.Context, ToolRun) (json.RawMessage, error)

	webCache web.Cache
	Store    *Store
	Model    Model
	Config   Config
	Hub      *Hub
	Activity func(Activity) func()
}

// 执行器随工具箱创建。需要配对的进程到第一次操作时才启动。
func newToolbox(store *Store, model Model, cfg Config, hub *Hub, activity func(Activity) func()) *Toolbox {
	box := &Toolbox{Store: store, Model: model, Config: cfg, Hub: hub, Activity: activity}
	if cfg.Browser.Enabled {
		box.sessions = browser.New(cfg.Browser, store.path, store.lockRequest)
		box.browser = func(ctx context.Context, run ToolRun) (json.RawMessage, error) {
			return box.sessions.Execute(ctx, run.MemberID, store.browserRequest(run))
		}
	}
	return box
}

// 实验组和常用组都从成员可读的同一份原件获取基准。对照缺失只影响观察，
// 不能因为读不到上次的页面就把这次已完成的点击报告为失败。
func (s *Store) browserRequest(run ToolRun) browser.Request {
	request := browser.Request{Work: run.WorkID, RunID: run.ID, Input: run.Arguments}
	var args struct {
		Action  string
		Compare string `json:"compare_to"`
		After   struct {
			Compare string `json:"compare_to"`
		} `json:"observe_after"`
	}
	_ = json.Unmarshal(run.Arguments, &args)
	if args.Action != "observe" {
		args.Compare = args.After.Compare
	}
	if args.Compare != "" {
		if previous, err := s.readableToolRun(run.MemberID, args.Compare); err == nil && previous.Name == "browser" && json.Valid([]byte(previous.Result)) {
			request.Before = json.RawMessage(previous.Result)
		}
	}
	return request
}

func (t *Toolbox) Close() {
	if t.sessions != nil {
		t.sessions.Close()
	}
}

// 让位或故障恢复时仍要保留操作页。只在有现场时查询工作的实际终态。
func (t *Toolbox) finishWork(workID string) {
	if t.Config.Capabilities.Workspace.Enabled {
		t.Store.finishWorkspace(workID)
	}
	if t.sessions != nil {
		t.sessions.Finish(workID, func() bool { return t.Store.workFinished(workID) })
	}
}

func (s *Store) workFinished(workID string) bool {
	var status string
	if err := s.db.QueryRow("SELECT status FROM work WHERE id=?", workID).Scan(&status); err != nil {
		slog.Warn("未能确认工作是否结束", "work", workID, "error", err)
		return false
	}
	switch status {
	case "running", "pending", "paused", "waiting_budget":
		return false
	}
	return true
}

func (u *toolUse) browse() (any, error) {
	result, err := u.box.browser(u.ctx, u.run)
	// 点击超时也可能已经跳转，保留执行前采集的目标，供行动记录和回读使用。
	if err != nil {
		u.evidence = result
	}
	return result, err
}

type toolBatch struct {
	box     *Toolbox
	browser browser.Batch
}

func (t *Toolbox) newBatch() *toolBatch { return &toolBatch{box: t} }

func (batch *toolBatch) Execute(ctx context.Context, c Conversation, m Member, w Work, call ToolCall) (receipt string, failure error) {
	// 首次向当前群发送后放行同伴。失败或复用回执也要放行。
	if turn, ok := ctx.Value(groupTurnKey{}).(*groupTurn); ok && chat.ReleasesTurn(call.Function.Name, call.Function.Arguments, turn.room) {
		defer turn.release()
	}
	var skipped map[string]any
	if call.Function.Name == "browser" {
		skipped = batch.browser.Skipped()
		defer func() { batch.browser.Observe(call.ID, receipt, failure) }()
	}
	return batch.box.execute(ctx, c, m, w, call, skipped)
}

func (t *Toolbox) unavailable(ctx context.Context, w Work, m Member, call ToolCall) (string, error) {
	// 服务可能恰好在外部操作落盘、整批回执写回工作窗口之前退出。
	// 重启后关闭浏览器或更改工具来源只影响新操作。按原工作、成员、调用、名称和参数
	// 核对旧记录，仍交付当时的结果。这里不登记新调用，也不启动 Worker。
	switch call.Function.Name {
	case "web", "schedule_work", "search", "read_page", "workspace", "install_capability", "group_chat", "react_to_message", "send_private", "ask_question", "schedule_followup", "schedule_exploration", "browser", "call_mcp_tool", "install_skill", "build_environment", "install_mcp", "run_command", "workspace_file":
		if w.ID == "" {
			break
		}
		run := ToolRun{WorkID: w.ID, MemberID: m.ID, CallID: call.ID, Name: call.Function.Name, Arguments: json.RawMessage(call.Function.Arguments)}
		if err := t.Store.recordedToolRun(&run); err == nil {
			if run.Status == "running" {
				return "", errUncertainTool
			}
			noteReusedTool(ctx, run.ID, run.Name, call.Function.Arguments, run.contextResult())
			return asJSON(run.receipt()), nil
		} else if err != sql.ErrNoRows {
			return "", err
		}
	}
	return "", fmt.Errorf("当前成员没有该工具权限：%s", call.Function.Name)
}
