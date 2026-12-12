package dropby

import (
	"context"
	"encoding/json"
	"log/slog"

	"drop_by/internal/dropby/tools/browser"
)

// 执行器随工具箱创建。需要配对的进程到第一次操作时才启动。
func newToolbox(store *Store, model Model, cfg Config, hub *Hub, activity func(Activity) func()) *Toolbox {
	box := &Toolbox{Store: store, Model: model, Config: cfg, Hub: hub, Activity: activity}
	if cfg.Browser.Enabled {
		box.sessions = browser.New(cfg.Browser, store.path, store.lockRequest)
		box.browser = func(ctx context.Context, run ToolRun) (json.RawMessage, error) {
			return box.sessions.Execute(ctx, run.MemberID, run.WorkID, run.Arguments)
		}
	}
	return box
}

func (t *Toolbox) Close() {
	if t.sessions != nil {
		t.sessions.Close()
	}
}

// 成员事务可能已经把未完研究排回 pending。只在有现场时查询实际终态。
func (t *Toolbox) finishWork(workID string) {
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
