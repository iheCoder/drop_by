package browser

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

// 同一份本地数据和同一成员共用一个标签组。工作只决定默认操作页，
// 账号、登录态仍由用户选择的 Chrome Profile 共享。
type Manager struct {
	path    string
	lock    func(context.Context, any) (func(), error)
	config  Config
	workers sync.Map // memberID → *Worker
}

type Config struct {
	Enabled       bool
	Worker        string
	Endpoint      string
	TokenFile     string
	ShutdownGrace time.Duration
	EventCapacity int
}

// 工具只需要稳定的数据源标识和同成员互斥。它不持有业务数据库或调度器。
func New(cfg Config, databasePath string, lock func(context.Context, any) (func(), error)) *Manager {
	return &Manager{config: cfg, path: databasePath, lock: lock}
}

// 组名在成员改名、服务重启后保持不变，同一 Profile 下的其他数据目录使用不同组。
// 组名只是扩展的重连线索，操作对象仍从本次连接分配的真实页面中选择。
func (b *Manager) groupName(member string) string {
	path, _ := filepath.Abs(b.path)
	key := sha256.Sum256([]byte(path))
	return fmt.Sprintf("Drop By · %s · %x", member, key[:6])
}

func (b *Manager) start(member string) (*Worker, error) {
	cfg := b.config
	cmd := exec.Command("node", cfg.Worker)
	cmd.Env = append(os.Environ(),
		"DROPBY_BROWSER_SESSION="+b.groupName(member),
		"DROPBY_BROWSER_ENDPOINT="+cfg.Endpoint,
		"DROPBY_BROWSER_TOKEN_FILE="+cfg.TokenFile,
		"DROPBY_BROWSER_EVENT_CAPACITY="+strconv.Itoa(cfg.EventCapacity),
	)
	worker, err := StartWorker(cmd, cfg.ShutdownGrace, nil)
	if err != nil {
		return nil, fmt.Errorf("启动成员 %s 的浏览器执行进程：%w", member, err)
	}
	return worker, nil
}

// 一条管道内只有一对正在收发的请求和回执。锁只按成员区分，
// 因此 A 等网页时，B 仍能操作。排队期间被停止的调用不进入执行器。
type browserConnection string

func (b *Manager) Execute(ctx context.Context, memberID string, request Request) (json.RawMessage, error) {
	release, err := b.lock(ctx, browserConnection(memberID))
	if err != nil {
		return notExecuted(), err
	}
	defer release()
	if err = ctx.Err(); err != nil {
		return notExecuted(), err
	}
	worker := b.Worker(memberID)
	if worker != nil {
		select {
		case <-worker.done:
			worker.Close()
			b.workers.Delete(memberID)
			worker = nil
		default:
		}
	}
	if worker == nil {
		worker, err = b.start(memberID)
		if err != nil {
			return notExecuted(), err
		}
		b.workers.Store(memberID, worker)
	}
	// 在途断线的操作不能重发。只有下一次调用才重建连接，回到原标签组。
	return worker.Call(ctx, request)
}

// 同一工作可能有多名成员参与。只有工作确实结束才清除各自的默认页，不关闭真实标签。
func (b *Manager) Finish(workID string, finished func() bool) {
	terminal := sync.OnceValue(finished)
	b.workers.Range(func(_, item any) bool {
		w := item.(*Worker)
		if _, ok := w.current.Load(workID); ok && terminal() {
			w.current.Delete(workID)
		}
		return true
	})
}

// 所有工作退出后再回收连接。先并发通知所有进程退出，再等待它们结束。
func (b *Manager) Close() {
	b.workers.Range(func(_, v any) bool { v.(*Worker).stop(); return true })
	b.workers.Range(func(k, v any) bool { v.(*Worker).Close(); b.workers.Delete(k); return true })
}

// Worker 只查询已建立的连接，不会为了查询状态启动进程。
func (b *Manager) Worker(memberID string) *Worker {
	v, _ := b.workers.Load(memberID)
	w, _ := v.(*Worker)
	return w
}

func (w *Worker) Done() <-chan struct{} { return w.done }
