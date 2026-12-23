package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

func PostJSON(ctx context.Context, client *http.Client, endpoint, key string, body []byte, out any, raw *string) error {
	return postBody(ctx, client, endpoint, "Authorization", "Bearer "+key, key, "application/json", body, out, raw)
}

// PostMultipart 与 PostJSON 共用连接追踪、超时、脱敏与 400 无用量判定，供图片编辑等表单接口使用。
func PostMultipart(ctx context.Context, client *http.Client, endpoint, key, contentType string, body []byte, out any, raw *string) error {
	return postBody(ctx, client, endpoint, "Authorization", "Bearer "+key, key, contentType, body, out, raw)
}

// Gemini 原生端点使用自己的密钥请求头。HTTP 客户端默认会在跳转时复制
// 这种自定义头，因而只向配置明确指定的 endpoint 发出请求。
func PostJSONWithAPIKey(ctx context.Context, client *http.Client, endpoint, header, key string, body []byte, out any, raw *string) error {
	local := *client
	local.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return postBody(ctx, &local, endpoint, header, key, key, "application/json", body, out, raw)
}

func postBody(ctx context.Context, client *http.Client, endpoint, header, credential, key, contentType string, body []byte, out any, raw *string) error {
	req, e := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if e != nil {
		return &Failure{Stage: "创建请求失败", Cause: e, NotSent: true}
	}
	req.Header.Set(header, credential)
	req.Header.Set("Content-Type", contentType)
	if ctx.Err() != nil {
		return &Failure{Stage: ctx.Err().Error(), Cause: ctx.Err(), NotSent: true}
	}
	var wroteHeaders atomic.Bool
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{WroteHeaders: func() { wroteHeaders.Store(true) }}))
	r, e := client.Do(req)
	if e != nil {
		var op *net.OpError
		var dns *net.DNSError
		notSent := !wroteHeaders.Load() && ((errors.As(e, &op) && op.Op == "dial") || errors.As(e, &dns))
		var ne net.Error
		stage := "服务连接失败"
		if errors.As(e, &ne) && ne.Timeout() {
			stage = "等待服务响应超时"
		}
		// 取消和超时仍交由上层按原语义恢复，NotSent 只决定本笔预留如何结算。
		cause := e
		if ctx.Err() != nil {
			cause, stage = ctx.Err(), ctx.Err().Error()
		}
		return &Failure{Stage: stage, Cause: cause, Temporary: ctx.Err() == nil && notSent, NotSent: notSent}
	}
	defer r.Body.Close()
	if r.StatusCode < 200 || r.StatusCode >= 300 {
		rawBody, _ := io.ReadAll(r.Body)
		if raw != nil {
			*raw = string(rawBody)
		}
		if out != nil {
			_ = json.Unmarshal(rawBody, out)
		}
		return HTTPRejection(r, rawBody, key)
	}
	b, e := io.ReadAll(r.Body)
	if raw != nil {
		*raw = string(b)
	}
	if e != nil {
		// 连接收尾失败时，已经完整收到的有效 JSON 仍可能携带可信用量。
		if json.Valid(b) {
			_ = json.Unmarshal(b, out)
		}
		if ctx.Err() != nil {
			return &Failure{Stage: "读取服务结果中断", Cause: ctx.Err()}
		}
		var timeout net.Error
		if errors.As(e, &timeout) && timeout.Timeout() {
			return &Failure{Stage: "等待服务响应超时", Cause: e}
		}
		return &Failure{Stage: "读取服务结果中断", Cause: e}
	}
	if e = json.Unmarshal(b, out); e != nil {
		return fmt.Errorf("服务返回了无法识别的 JSON")
	}
	return nil
}

// HTTP 和 WebSocket 握手读取同一种供应商错误。保留有效的 Retry-After: 0。
func HTTPRejection(r *http.Response, body []byte, key string) *Failure {
	var detail struct {
		Usage         *json.RawMessage `json:"usage"`
		UsageMetadata *json.RawMessage `json:"usageMetadata"`
		Error         struct {
			Message, Type string
			Code          json.RawMessage
		}
	}
	_ = json.Unmarshal(body, &detail)
	var code string
	_ = json.Unmarshal(detail.Error.Code, &code)
	message := detail.Error.Message
	if key != "" {
		message = strings.ReplaceAll(message, key, "[credential]")
		code = strings.ReplaceAll(code, key, "[credential]")
	}
	wait := -time.Second // 省略/无效；明确为零时沿用现有的退避间隔。
	header := r.Header.Get("Retry-After")
	if seconds, err := strconv.Atoi(header); err == nil && seconds >= 0 {
		wait = time.Duration(seconds) * time.Second
	} else if at, err := http.ParseTime(header); err == nil {
		wait = max(0, time.Until(at))
	}
	f := Rejection(r.StatusCode, code, detail.Error.Type, message, wait)
	if r.StatusCode == http.StatusBadRequest {
		// 两种协议的用量优先于状态码；字段已返回但无法计价时仍保留预留。
		f.BadRequestWithoutUsage = detail.Usage == nil && detail.UsageMetadata == nil
		f.Free = f.BadRequestWithoutUsage
	}
	return f
}

// 无用量的 400 按本地预算规则释放；其他状态继续识别明确的拒绝代码，
// 余额不足即使带有 Retry-After 也停止。限流带等待时间才允许自动重试。
func Rejection(status int, code, kind, message string, wait time.Duration) *Failure {
	f := &Failure{Stage: "服务请求失败", Status: status, Detail: message, Code: code, RetryAfter: wait}
	if message == "" {
		f.Detail = code
	}
	for _, value := range []string{code, kind, strings.TrimRight(strings.ToLower(strings.TrimSpace(message)), ".。")} {
		switch value {
		case "insufficient_quota", "insufficient_balance", "insufficient_user_quota", "billing_hard_limit_reached", "insufficient quota", "insufficient balance", "insufficient account balance", "insufficient funds", "额度不足", "余额不足", "账户余额不足", "账户额度不足":
			f.Free = true
			return f
		}
	}
	if status == http.StatusTooManyRequests && (code == "rate_limit_exceeded" || kind == "rate_limit_exceeded" || code == "rate_limit_error" || kind == "rate_limit_error" || strings.EqualFold(message, "rate limit exceeded")) {
		f.Free = true
		f.Temporary = wait >= 0
	}
	return f
}
