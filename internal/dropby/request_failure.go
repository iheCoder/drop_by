package dropby

import (
	"errors"

	"drop_by/internal/dropby/upstream"
)

type requestFailure = upstream.Failure

var retryRequest = upstream.Retry

// 写入结果未知时不盲目重放，避免重复发布或创建任务。
var errUncertainTool = errors.New("上次工具执行结果尚未确认，未重复执行")

// 单次供应商调用已按允许的次数尝试。给调度器保留原始错误供展示，
// 同时避免它把失败工作再次排队，绕过本次请求的有限重试。
type finishedRequestError struct{ error }

func (*finishedRequestError) NoRequestRetry() {}
func (e *finishedRequestError) Unwrap() error { return e.error }
func requestEnded(err error) error {
	if err == nil {
		return nil
	}
	return &finishedRequestError{err}
}

func interruptedModelRequest(err error) bool {
	var ended *finishedRequestError
	var failure *requestFailure
	return errors.As(err, &ended) && (!errors.As(err, &failure) || !failure.NotSent)
}
