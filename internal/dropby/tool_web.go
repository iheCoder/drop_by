package dropby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"drop_by/internal/dropby/tools/web"
)

// 公开网页的缓存以最终请求为键。只有真正发出的请求才进入账本。
func (u *toolUse) web() (any, error) {
	search, fetch := webAccess(u.member)
	request, urls, err := web.Prepare(u.call.Function.Arguments, search, fetch)
	if err != nil {
		return nil, err
	}
	if len(urls) == 0 {
		return u.webRequest(request)
	}
	// 每页独立走同一条缓存和账本路径。按输入顺序保留成功原件和失败原因，允许只重试失败页。
	pages := make([]any, 0, len(urls))
	for _, url := range urls {
		request.URL = url
		request.Body["url"] = url
		page, err := u.webRequest(request)
		if err != nil {
			pages = append(pages, map[string]string{"url": url, "error": err.Error()})
			if errors.Is(err, ErrBudget) || errors.Is(err, context.Canceled) || errors.Is(err, ErrStale) {
				u.evidence = json.RawMessage(asJSON(pages))
				return nil, err
			}
			continue
		}
		pages = append(pages, page)
	}
	return map[string]any{"pages": pages}, nil
}

func (u *toolUse) webRequest(request web.Request) (any, error) {
	t := u.box
	return t.webCache.Fetch(u.ctx, u.room.ID, t.Config.SearchURL, t.Config.SearchKey, request, func() (map[string]any, error) {
		var out map[string]any
		ctx := withUsageCall(u.ctx, workUsage(u.run.Name, u.member.ID, u.room, u.work))
		if err := t.webRequest(ctx, request.Path, request.Body, &out); err != nil {
			return nil, err
		}
		if request.Path == "fetch" {
			out["url"] = request.URL
		}
		return out, nil
	})
}

func (t *Toolbox) webRequest(ctx context.Context, path string, body, out any) error {
	if t.Config.SearchKey == "" {
		return fmt.Errorf("尚未配置搜索服务，不能执行真实网页探索")
	}
	var previous string
	attempt := 0
	return retryRequest(ctx, func() (err error) {
		attempt++
		purpose, model := "read_page", "DeepSeek Fetch"
		if path == "search" {
			purpose, model = "search", "DeepSeek Search"
		}
		var call usageReservation
		settled, released := false, false
		var cost int64
		var response map[string]any
		defer func() {
			output := ""
			if response != nil {
				output = asJSON(response)
			}
			previous = noteWebTry(ctx, purpose, attempt, previous, asJSON(body), output, err, settled, released, cost, t.Config.ToolCostMicros, call, t.Config.SearchKey)
		}()
		call, err = t.Store.reserveCall(ctx, t.Config, t.Config.ToolCostMicros, "DeepSeek", model, purpose)
		if err != nil {
			return err
		}
		defer func() { t.Store.finishUsageCall(call, failureReason(err), err != nil) }()
		if err = t.Store.sending(call); err != nil {
			return err
		}
		err = requestJSON(ctx, &http.Client{Timeout: 45 * time.Second}, t.Config.SearchURL+"/"+path, t.Config.SearchKey, []byte(asJSON(body)), &response)
		if err != nil {
			var failure *requestFailure
			// 网页调用也按发送与拒绝证据判零。普通 503 仍然未知。
			if errors.As(err, &failure) && (failure.NotSent || failure.Free) {
				outcome := "released"
				if failure.NotSent {
					outcome = "not_sent"
				}
				if settleErr := t.Store.recordReceipt(call, usageReceipt{Outcome: outcome}, failure.Error()); settleErr != nil {
					return settleErr
				}
				released = true
			}
			return err
		}
		cost, outcome := t.Config.ToolCostMicros, ""
		if path == "search" {
			results, ok := response["results"].([]any)
			if !ok {
				return fmt.Errorf("搜索响应缺少有效 results 数组，计费结果未知")
			}
			for _, item := range results {
				entry, ok := item.(map[string]any)
				if !ok {
					return fmt.Errorf("搜索结果结构异常，计费结果未知")
				}
				if _, ok := entry["url"].(string); !ok {
					return fmt.Errorf("搜索结果缺少链接，计费结果未知")
				}
			}
			if len(results) == 0 {
				cost = 0
				outcome = "empty"
			}
		} else {
			content, ok := response["content"].(string)
			if !ok {
				return fmt.Errorf("网页响应缺少正文，计费结果未知")
			}
			if strings.TrimSpace(content) == "" {
				if err = t.Store.settleCall(call, 0, responseUsage{}, "empty"); err != nil {
					return err
				}
				settled, cost = true, 0
				return fmt.Errorf("网页没有返回可用正文")
			}
		}
		if err = t.Store.settleCall(call, cost, responseUsage{}, outcome); err != nil {
			return err
		}
		settled = true
		data, _ := json.Marshal(response)
		return json.Unmarshal(data, out)
	})
}
