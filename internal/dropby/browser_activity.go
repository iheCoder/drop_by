package dropby

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// 浏览轨迹由已有工具回执生成，保留执行顺序和记录 ID。成员的说明只表达意图，
// 不能用它判定网站已收到评论、点赞或其他更改。
type browserStep struct {
	ID          string `json:"id"`
	At          string `json:"at"`
	Tab         string `json:"tab,omitempty"`
	Label       string `json:"label"`
	Target      string `json:"target,omitempty"`
	Page        string `json:"page,omitempty"`
	URL         string `json:"url,omitempty"`
	Destination string `json:"destination,omitempty"`
	Description string `json:"description,omitempty"`
	Outcome     string `json:"outcome,omitempty"`
	Status      string `json:"status"`
	Execution   string `json:"execution,omitempty"`
}

type browserTarget struct {
	Name, Subject, Author, Pressed string
}

type browserScene struct {
	Tab, URL, Title string
	Target, After   browserTarget
	Trial           bool
}

var browserActions = map[string]string{
	"goto": "打开网页", "new": "新建标签页", "close": "关闭标签页", "tabs": "查看标签页",
	"back": "后退", "forward": "前进", "reload": "刷新网页", "observe": "查看页面",
	"find": "页内查找", "screenshot": "截图", "scroll": "滚动", "wait": "等待",
	"fill": "填写", "click": "点击", "hover": "悬停", "press": "按键",
}

// 标签只用于展示。仅对点赞控件上明确的前后状态变化标注点赞方向。
// 比如“喜欢”按钮的文字往往不变，取消点赞和点赞用的是同一个按钮。
var likeControl = regexp.MustCompile(`(?i)^(?:like|unlike)\b|^(?:点赞|赞|喜欢|已赞|取消点赞|取消赞|取消喜欢|为此视频点赞|顶一下|赞此视频|喜歡|按讚|取消按讚)(?:$|[ ，,。\d])|^与.*(?:赞此视频|为此视频点赞|顶这部视频)`)

func browserActivity(run ToolRun) browserStep {
	var args struct{ Action, URL, Tab, Ref, Key, Text, Description string }
	var result struct {
		Tab, URL, Title string
		Activity        browserScene
		Execution       string
		Browser         struct {
			Activity  browserScene
			Execution string
		}
		ObservationFailure string `json:"observation_error"`
	}
	_ = json.Unmarshal(run.Arguments, &args)
	_ = json.Unmarshal([]byte(run.Result), &result)
	scene := result.Activity
	if run.Status != "succeeded" {
		result.Execution = result.Browser.Execution
		scene = result.Browser.Activity
	}
	step := browserStep{ID: run.ID, Execution: result.Execution, At: run.CreatedAt, Tab: scene.Tab, Label: browserActions[args.Action], Status: run.Status, Description: args.Description}
	if step.Label == "" {
		step.Label = "使用浏览器"
	}
	if step.Tab == "" {
		step.Tab = result.Tab
	}
	if step.Tab == "" {
		step.Tab = args.Tab
	}

	// 导航记录落地页，交互使用操作前的页面。点击跳转时保留起点与终点。
	step.URL, step.Page = scene.URL, scene.Title
	switch args.Action {
	case "goto", "new", "reload", "back", "forward":
		if result.URL != "" {
			step.URL, step.Page = result.URL, result.Title
		} else if args.URL != "" {
			step.URL, step.Page = args.URL, ""
		}
	}
	if step.URL == "" {
		step.URL, step.Page = result.URL, result.Title
	}
	if result.URL != "" && result.URL != step.URL {
		step.Destination = result.URL
	}
	if step.Page == "" {
		step.Page = step.URL
	}

	target := scene.Target
	step.Target = target.Name
	if step.Target == "" && args.Ref != "" {
		step.Target = "元素 " + args.Ref
	}
	if args.Action == "press" {
		step.Target = strings.TrimSpace(args.Key + " " + step.Target)
	}
	if args.Action == "find" || args.Action == "wait" {
		step.Target = strings.TrimSpace(step.Target + " " + args.Text)
	}
	if target.Subject != "" {
		step.Page = strings.TrimSuffix(target.Subject+" · "+step.Page, " · ")
	}
	if target.Author != "" {
		step.Page = strings.TrimSuffix(target.Author+" · "+step.Page, " · ")
	}
	if scene.Trial {
		step.Label = "检查可操作性"
	}
	if run.Status != "succeeded" {
		// 用户停止的是工作。工具若已返回，不能让“已停止”掩盖已经完成的操作。
		switch step.Execution {
		case "not_executed":
			step.Outcome = "未执行"
			if run.Status == "not_executed" {
				step.Outcome = "同批前序操作未成功，本次未执行"
			}
		case "unconfirmed":
			step.Outcome = "无法确认操作是否生效"
		case "completed":
			step.Outcome = "浏览器已完成操作"
		}
		return step
	}
	if scene.Trial {
		return step
	}
	if result.ObservationFailure != "" {
		step.Outcome = "操作后未能读取页面"
	}
	if args.Action != "click" && args.Action != "press" {
		return step
	}

	like := likeControl.MatchString(target.Name)
	before, after := target.Pressed, scene.After.Pressed
	if (before == "false" && after == "true") || (before == "true" && after == "false") {
		step.Outcome = "按钮已选中"
		if after == "false" {
			step.Outcome = "按钮已取消选中"
		}
		if like {
			step.Label = "点赞"
			if after == "false" {
				step.Label = "取消点赞"
			}
		}
	} else if like || before != "" {
		step.Outcome = "未确认状态变化"
	}
	return step
}

// 列表按一次工作归并，不让连续滚动或截图刷屏。页面交互优先列出有状态证据的动作，
// 每次尝试（含失败、相同按钮的再次点击）都可在详情中按顺序回看。
func browserFacts(steps []browserStep) []activityFact {
	seen := map[string]bool{}
	var page string
	var notable *browserStep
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
