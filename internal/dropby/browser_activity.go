package dropby

import (
	"fmt"
	"net/url"

	"drop_by/internal/dropby/tools/browser"
)

func browserActivity(run ToolRun) browser.Step {
	return browser.Activity(run.ID, run.CreatedAt, run.Status, run.Arguments, run.Result)
}

// 列表按一次工作归并，不让连续滚动或截图刷屏。页面交互优先列出有状态证据的动作，
// 每次尝试（含失败、相同按钮的再次点击）都可在详情中按顺序回看。
func browserFacts(steps []browser.Step) []activityFact {
	seen := map[string]bool{}
	var page string
	var notable *browser.Step
	var failed, uncertain, completed int
	for i := range steps {
		step := &steps[i]
		if step.Status != "succeeded" {
			switch step.Execution {
			case "unconfirmed":
				uncertain++
			case "completed":
				completed++
			default:
				if step.Status == "failed" || step.Execution == "not_executed" {
					failed++
				}
			}
			continue
		}
		for _, raw := range []string{step.URL, step.Destination} {
			u, err := url.Parse(raw)
			if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
				continue
			}
			seen[raw] = true
			if page == "" {
				page = step.Page
			}
		}
		if step.Label == "点赞" || step.Label == "取消点赞" || (step.Label == "点击" && (notable == nil || notable.Label == "点击")) {
			notable = step
		}
	}
	facts := []activityFact{}
	if page != "" {
		more := ""
		if len(seen) > 1 {
			more = fmt.Sprintf("共 %d 个网页", len(seen))
		}
		facts = append(facts, activityFact{Label: "浏览", Text: activityExcerptLine(page), More: more})
	}
	if notable != nil {
		text, more := notable.Page, ""
		if notable.Label == "点击" {
			text, more = notable.Target, notable.Outcome
		}
		if text != "" {
			facts = append(facts, activityFact{Label: notable.Label, Text: activityExcerptLine(text), More: more})
		}
	}
	if uncertain > 0 {
		facts = append(facts, activityFact{Label: "结果未确认", Text: fmt.Sprintf("%d 次浏览器操作", uncertain)})
	}
	if completed > 0 {
		facts = append(facts, activityFact{Label: "中断前已执行", Text: fmt.Sprintf("%d 次浏览器操作", completed)})
	}
	if failed > 0 {
		facts = append(facts, activityFact{Label: "未完成", Text: fmt.Sprintf("%d 次浏览器操作", failed)})
	}
	return facts
}
