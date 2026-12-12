package dropby

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"
)

// 一个进程只服务一个浏览器连接。调用方按顺序交给它操作，取消只中断这条连接。
// 标准输入结束也是父服务退出的通知，Node 能在 Playwright 等待期间收到它。
type browserWorker struct {
	cmd      *exec.Cmd
	in       io.WriteCloser
	out      *os.File
	dec      *json.Decoder
	done     chan struct{}
	stopOnce sync.Once
	grace    time.Duration
	current  sync.Map // workID → 本次连接中的标签页编号，工作交替时保留，断线时丢弃。
}

func startBrowserWorker(cmd *exec.Cmd, grace time.Duration) (*browserWorker, error) {
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	// 进程退出由 Wait 及时回收。独立管道允许 Go 在退出后继续读完最后一份大回执。
	out, writer, err := os.Pipe()
	if err != nil {
		in.Close()
		return nil, err
	}
	defer writer.Close()
	cmd.Stdout = writer
	if err = cmd.Start(); err != nil {
		in.Close()
		out.Close()
		return nil, err
	}
	w := &browserWorker{cmd: cmd, in: in, out: out, dec: json.NewDecoder(out), done: make(chan struct{}), grace: grace}
	go func() { cmd.Wait(); close(w.done) }()
	return w, nil
}

// 先通知执行端断开 Playwright 并返回已经取得的证据。仅在进程无法退出时兜底回收，
// 这个宽限期不限制成员可以等待网页多久。
func (w *browserWorker) stop() {
	w.stopOnce.Do(func() {
		go func() {
			select {
			case <-w.done:
			case <-time.After(w.grace):
				_ = w.cmd.Process.Kill()
			}
		}()
		w.in.Close()
	})
}

func (w *browserWorker) close() {
	w.stop()
	<-w.done
	w.out.Close()
}

func (w *browserWorker) call(ctx context.Context, run ToolRun) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return browserNotExecuted(), err
	}
	// 等待响应时同样接收取消。此回调只绑定本进程，不能在下一次调用中途才关闭管道。
	stopped := make(chan struct{})
	unregister := context.AfterFunc(ctx, func() { w.stop(); close(stopped) })
	var reply struct {
		Result json.RawMessage
		Error  string
	}
	current, _ := w.current.Load(run.WorkID)
	err := json.NewEncoder(w.in).Encode(struct {
		Input   json.RawMessage `json:"input"`
		Current any             `json:"current,omitempty"`
		Work    string          `json:"work"`
	}{run.Arguments, current, run.WorkID})
	if err == nil {
		err = w.dec.Decode(&reply)
	}
	if !unregister() {
		<-stopped
	}
	if err != nil || ctx.Err() != nil {
		w.close()
		if len(reply.Result) == 0 {
			// 子进程在调用中退出时无法推断网页是否已收到动作。
			reply.Result = json.RawMessage(`{"execution":"unconfirmed"}`)
		}
		if ctx.Err() != nil {
			return reply.Result, ctx.Err()
		}
		return reply.Result, fmt.Errorf("浏览器连接中断，操作结果未确认：%w", err)
	}
	// 失败也可能使原页面失效。只认执行端最后确认仍存在的操作页。
	var result struct{ Current string }
	if err = json.Unmarshal(reply.Result, &result); err != nil || result.Current == "" {
		w.current.Delete(run.WorkID)
	} else {
		w.current.Store(run.WorkID, result.Current)
	}
	if reply.Error != "" {
		return reply.Result, fmt.Errorf("%s", reply.Error)
	}
	return reply.Result, nil
}

func browserNotExecuted() json.RawMessage {
	return json.RawMessage(`{"execution":"not_executed"}`)
}
