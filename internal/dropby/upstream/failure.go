package upstream

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Failure 保留故障分类和供应商 error.message，凭据在请求边界脱敏。
// 只在外部只读/模型请求边界重试；不重放工具，也不重跑整项工作。
type Failure struct {
	Cause                  error // 保留取消/超时等原始语义；费用状态不能改变调度器的恢复判断。
	Detail                 string
	Stage                  string
	Status                 int
	RetryAfter             time.Duration
	Temporary              bool
	Free                   bool // 可释放预留并允许走备用路由；已产生输出时清除。
	BadRequestWithoutUsage bool // HTTP 400 未附用量，按本地政策零费用结算。
	NotSent                bool // 仅在可证明连接未建立/请求尚未开始时释放预留。
}

// 只在没有返回用量时使用。400 即使附带部分输出也释放预算，切换路由另看执行证据。
func (e *Failure) ReleaseWithoutUsage() bool {
	return e.Free || e.BadRequestWithoutUsage
}

func (e *Failure) Unwrap() error { return e.Cause }

func (e *Failure) Error() string {
	if e.Status != 0 {
		return fmt.Sprintf("%s：HTTP %d %s", e.Stage, e.Status, e.Detail)
	}
	if e.Detail != "" {
		return e.Stage + "：" + e.Detail
	}
	return e.Stage
}

// 即使错误文字写着“余额不足”，已经开始生成或同时返回了输出，就不能当成
// 执行前拒绝。保留原始错误，交给账本按实际用量或结果未知结算。
func WithExecutionEvidence(err error, started bool) error {
	var failure *Failure
	if started && errors.As(err, &failure) {
		failure.Free, failure.Temporary, failure.NotSent = false, false, false
	}
	return err
}

func Retry(ctx context.Context, request func() error) error {
	for attempt := 0; ; attempt++ {
		err := request()
		var terminal interface{ NoRequestRetry() }
		if errors.As(err, &terminal) {
			return err
		}
		var failure *Failure
		if !errors.As(err, &failure) || !failure.Temporary || attempt >= 2 {
			return err
		}
		delay := time.Duration(1<<attempt) * time.Second
		if failure.RetryAfter > delay {
			delay = failure.RetryAfter
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
