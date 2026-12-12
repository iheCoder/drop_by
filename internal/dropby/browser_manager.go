package dropby

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
)

// 同一份本地数据和同一成员共用一个标签组。工作只决定默认操作页，
// 账号、登录态仍由用户选择的 Chrome Profile 共享。
type browserManager struct {
	store   *Store
	config  browserConfig
	workers sync.Map // memberID → *browserWorker
}

type browserConfig struct {
	Enabled       bool
	Worker        string
	Endpoint      string
	TokenFile     string
	ShutdownGrace time.Duration
}

func (e *Engine) connectBrowser(cfg browserConfig) {
	e.browsers = &browserManager{store: e.Store, config: cfg}
	e.Tools.browser = e.browsers.execute
}

// 组名在成员改名、服务重启后保持不变，同一 Profile 下的其他数据目录使用不同组。
// 组名只是扩展的重连线索，操作对象仍从本次连接分配的真实页面中选择。
func (b *browserManager) groupName(member string) string {
	path, _ := filepath.Abs(b.store.path)
	key := sha256.Sum256([]byte(path))
	return fmt.Sprintf("Drop By · %s · %x", member, key[:6])
}

func (b *browserManager) start(member string) (*browserWorker, error) {
	cfg := b.config
	cmd := exec.Command("node", cfg.Worker)
	cmd.Env = append(os.Environ(),
		"DROPBY_BROWSER_SESSION="+b.groupName(member),
		"DROPBY_BROWSER_ENDPOINT="+cfg.Endpoint,
		"DROPBY_BROWSER_TOKEN_FILE="+cfg.TokenFile,
	)
	worker, err := startBrowserWorker(cmd, cfg.ShutdownGrace)
	if err != nil {
		return nil, fmt.Errorf("启动成员 %s 的浏览器执行进程：%w", member, err)
	}
	return worker, nil
}

// 一条管道内只有一对正在收发的请求和回执。锁只按成员区分，
// 因此 A 等网页时，B 仍能操作。排队期间被停止的调用不进入执行器。
type browserConnection string

func (b *browserManager) execute(ctx context.Context, run ToolRun) (json.RawMessage, error) {
	release, err := b.store.lockRequest(ctx, browserConnection(run.MemberID))
	if err != nil {
		return browserNotExecuted(), err
	}
	defer release()
	if err = ctx.Err(); err != nil {
		return browserNotExecuted(), err
	}
	var worker *browserWorker
	if v, ok := b.workers.Load(run.MemberID); ok {
		worker = v.(*browserWorker)
		select {
		case <-worker.done:
			worker.close()
			b.workers.Delete(run.MemberID)
			worker = nil
		default:
		}
	}
	if worker == nil {
		worker, err = b.start(run.MemberID)
		if err != nil {
			return browserNotExecuted(), err
		}
		b.workers.Store(run.MemberID, worker)
	}
	// 在途断线的操作不能重发。只有下一次调用才重建连接，回到原标签组。
	return worker.call(ctx, run)
}

// 未完研究可能已经在成员事务里排回 pending，调度器的局部结果无法代表它的终态。
// 只对持有操作页的工作查询一次最终状态。让出执行权、暂停和等待预算都保留现场。
func (b *browserManager) finish(workID string) {
	checked := false
	b.workers.Range(func(_, v any) bool {
		w := v.(*browserWorker)
		if _, ok := w.current.Load(workID); !ok {
			return true
		}
		if !checked {
			var status string
			if err := b.store.db.QueryRow("SELECT status FROM work WHERE id=?", workID).Scan(&status); err != nil {
				slog.Warn("未能确认浏览器工作是否结束", "work", workID, "error", err)
				return false
			}
			switch status {
			case "running", "pending", "paused", "waiting_budget":
				return false
			}
			checked = true
		}
		w.current.Delete(workID)
		return true
	})
}

// 所有工作退出后再回收连接。先并发通知所有进程退出，再等待它们结束。
func (b *browserManager) close() {
	b.workers.Range(func(_, v any) bool { v.(*browserWorker).stop(); return true })
	b.workers.Range(func(k, v any) bool { v.(*browserWorker).close(); b.workers.Delete(k); return true })
}
