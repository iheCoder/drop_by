package browser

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
type Worker struct {
	cmd      *exec.Cmd
	in       io.WriteCloser
	out      *os.File
	dec      *json.Decoder
	done     chan struct{}
	stopOnce sync.Once
	grace    time.Duration
	current  sync.Map // workID → 本次连接中的标签页编号，工作交替时保留，断线时丢弃。
}

func StartWorker(cmd *exec.Cmd, grace time.Duration, greeting any) (*Worker, error) {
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
	cmd.Stdout = writer
	err = cmd.Start()
	// 子进程启动后，父进程必须在等待实验站点首条消息前放下写端。
	// 否则进程提前退出时，读取方仍要等待父进程自己关闭管道。
	writer.Close()
	if err != nil {
		in.Close()
		out.Close()
		return nil, err
	}
	w := &Worker{cmd: cmd, in: in, out: out, dec: json.NewDecoder(out), done: make(chan struct{}), grace: grace}
	go func() { cmd.Wait(); close(w.done) }()
	// 临时测试站先报告网址，正式进程从首条请求开始通信。
	if greeting != nil {
		if err = w.dec.Decode(greeting); err != nil {
			w.Close()
			return nil, err
		}
	}
	return w, nil
}

// 先通知执行端断开 Playwright 并返回已经取得的证据。仅在进程无法退出时兜底回收，
// 这个宽限期不限制成员可以等待网页多久。
func (w *Worker) stop() {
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

func (w *Worker) Close() {
	w.stop()
	<-w.done
	w.out.Close()
}

// 调用编号与比较原件由宿主提供。成员传入的参数和页面内容不能指定宿主身份。
type Request struct {
	Input   json.RawMessage `json:"input"`
	Current any             `json:"current,omitempty"`
	Work    string          `json:"work"`
	RunID   string          `json:"run_id"`
	Before  json.RawMessage `json:"before,omitempty"`
}

func (w *Worker) Call(ctx context.Context, request Request) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return notExecuted(), err
	}
	// 等待响应时同样接收取消。此回调只绑定本进程，不能在下一次调用中途才关闭管道。
	stopped := make(chan struct{})
	unregister := context.AfterFunc(ctx, func() { w.stop(); close(stopped) })
	var reply workerReply
	workID := request.Work
	request.Current, _ = w.current.Load(workID)
	err := json.NewEncoder(w.in).Encode(request)
	if err == nil {
		err = w.dec.Decode(&reply)
	}
	if !unregister() {
		<-stopped
	}
	if err != nil || ctx.Err() != nil {
		w.Close()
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
	page, err := reply.confirm()
	if page == "" {
		w.current.Delete(workID)
	} else {
		w.current.Store(workID, page)
	}
	return reply.Result, err
}

type workerReply struct {
	Result json.RawMessage
	Error  string
}

// 管道读到 JSON 只表示收到响应。确认的是动作本身，成功后的观察失败不会让成员重复提交。
func (reply *workerReply) confirm() (string, error) {
	var result struct{ Current, Execution string }
	if err := json.Unmarshal(reply.Result, &result); err != nil || result.Execution == "" {
		result.Current, result.Execution = "", "unconfirmed"
		// 空响应不能放行下次提交。对象中已有的截图和操作证据留在原位，
		// 让回执仍按原路径剥离图片字节，原图可通过工具记录回读。
		var fields map[string]json.RawMessage
		if json.Unmarshal(reply.Result, &fields) != nil || fields == nil {
			fields = make(map[string]json.RawMessage)
			if len(reply.Result) > 0 {
				fields["worker_result"] = reply.Result
			}
		}
		fields["execution"] = json.RawMessage(`"unconfirmed"`)
		reply.Result, _ = json.Marshal(fields)
	}
	if reply.Error != "" {
		return result.Current, fmt.Errorf("%s", reply.Error)
	}
	switch result.Execution {
	case "completed":
		return result.Current, nil
	case "not_executed":
		return result.Current, fmt.Errorf("浏览器未执行操作")
	default:
		return result.Current, fmt.Errorf("浏览器操作结果未确认")
	}
}

func notExecuted() json.RawMessage {
	return json.RawMessage(`{"execution":"not_executed"}`)
}
