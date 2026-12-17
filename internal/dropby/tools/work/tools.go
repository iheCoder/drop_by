package work

import (
	"fmt"
	"time"

	"drop_by/internal/dropby/model"
	"drop_by/internal/dropby/tools"
)

type Source struct {
	ID      string `json:"id"`
	Version int    `json:"version,omitempty"`
}

func sources() any {
	return map[string]any{
		"type": "array", "description": "给后续安排附上相关对话、白板或已有结果。",
		"items": map[string]any{"type": "object", "properties": map[string]any{
			"id":      tools.Text("相关消息、白板、作品、工作或工具记录 ID"),
			"version": map[string]any{"type": "integer", "minimum": 1, "description": "指定白板或作品版本。省略时白板取开工时的最新版，作品取安排时的最新版。"},
		}, "required": []string{"id"}},
	}
}

// 空字符串选本人个人空间，省略则沿用当前聊天。
type ReadArgs struct {
	ConversationID *string `json:"conversation_id"`
	MemberID       string  `json:"member_id"`
	ID             string
	Offset, Limit  int
}

type ScheduleArgs struct {
	ReadArgs
	Action         string
	Kind           string
	Instruction    string
	Reason         string
	DelaySeconds   int      `json:"delay_seconds"`
	DueAt          string   `json:"due_at"`
	ContextSources []Source `json:"context_sources"`
}

func Schedule(paused bool) model.ToolDefinition {
	actions := []string{"create", "list", "cancel"}
	desc := "create 用 kind 和 instruction 预约一次回访或后台研究制作。list 查未结束的安排。cancel 取消自己在当前场景尚未执行的安排。用 recall 按 id 回读工作记录。"
	hint := "安排、查看或取消回访和后台研究、制作"
	if paused {
		actions = []string{"list", "cancel"}
		desc = "研究已暂停，可以用 list 查看安排，用 cancel 取消自己的安排。"
		hint = "查看或取消已有安排"
	}
	return tools.Deferred(tools.Define("schedule_work", desc, map[string]any{
		"action":          map[string]any{"type": "string", "enum": actions},
		"id":              tools.Text("cancel 时指定自己的工作 ID"),
		"member_id":       tools.Text("list 可按成员筛选"),
		"conversation_id": tools.Text("list 默认当前场景，可选本人参与的聊天，显式空字符串看本人的个人活动和安排"),
		"offset":          map[string]any{"type": "integer", "minimum": 0},
		"limit":           tools.Limit(),
		"kind":            map[string]any{"type": "string", "enum": []string{"followup", "exploration"}},
		"instruction":     tools.Text("具体要核对的事情或研究制作的方向"),
		"reason":          tools.Text("来自什么交流、兴趣或新材料"),
		"delay_seconds":   map[string]any{"type": "integer", "minimum": 0, "description": "回访至少 1 秒，探索可立即开始"},
		"due_at":          tools.Text("绝对预约时间，RFC3339，含时区，与 delay_seconds 二选一"),
		"context_sources": sources(),
	}, "action"), "future_work", hint)
}

// 自然语言里的“明早九点”由模型根据当前时区转成绝对时刻，执行层只核对
// 时间格式与真实未来时间，不用字符串猜日期。现有相对预约仍然兼容。
func FollowupTime(at time.Time, delay int, absolute string) (time.Time, error) {
	if absolute == "" {
		if delay <= 0 {
			return time.Time{}, fmt.Errorf("预约延时必须为正数")
		}
		return at.Add(time.Duration(delay) * time.Second), nil
	}
	if delay != 0 {
		return time.Time{}, fmt.Errorf("定时时刻和相对延时只能填写一个")
	}
	due, err := time.Parse(time.RFC3339, absolute)
	if err != nil || !due.After(at) {
		return time.Time{}, fmt.Errorf("定时需要带时区的未来时刻，请重新核对时间")
	}
	return due, nil
}

// 后台研究允许立即开始。回访必须有一个未来时刻。
func (a ScheduleArgs) Due(at time.Time, followup bool) (time.Time, error) {
	if !followup {
		if a.DelaySeconds < 0 {
			return time.Time{}, fmt.Errorf("延时不能为负数")
		}
		if a.DueAt == "" {
			return at.Add(time.Duration(a.DelaySeconds) * time.Second), nil
		}
	}
	return FollowupTime(at, a.DelaySeconds, a.DueAt)
}
