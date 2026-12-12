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
		"type": "array", "description": "如果接手的人需要知道前面为什么这样约、已经查到了哪里，可以附上当时的对话或已有结果。",
		"items": map[string]any{"type": "object", "properties": map[string]any{
			"id":      tools.Text("相关消息、作品、工作或工具记录 ID"),
			"version": map[string]any{"type": "integer", "minimum": 1, "description": "作品版本，省略则选定现在能看到的最新版"},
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

func Read() model.ToolDefinition {
	return tools.Define("read_work", "查看当前聊天的实际工作状态与结果。提供 id 读完整工作；省略 id 列出未完工作，可按 member_id 筛选、offset 翻页。可用 conversation_id 选择本人参与的其他聊天。", map[string]any{"id": tools.Text("实际工作ID"), "member_id": tools.Text("可选，浏览某位成员的未完工作"), "offset": map[string]any{"type": "integer", "minimum": 0},
		"limit":           tools.Limit(),
		"conversation_id": tools.Text("省略看当前场景；填本人参与的聊天 ID 看该聊天，显式填空字符串看自己的个人活动和安排"),
	})
}

type ScheduleArgs struct {
	Instruction    string
	Reason         string
	DelaySeconds   int      `json:"delay_seconds"`
	DueAt          string   `json:"due_at"`
	ContextSources []Source `json:"context_sources"`
}

func Followup() model.ToolDefinition {
	return tools.Deferred(tools.Define("schedule_followup", "预约稍后检查某件事，例如邀请后是否有人回应、约定是否有进展。到期会读取最新消息和工作，再自行决定行动；服务需运行。", map[string]any{"instruction": tools.Text("到时要核对的具体事情或相关消息，以及自己的打算"), "reason": tools.Text("来自哪段交流、兴趣或真实进展"), "delay_seconds": map[string]any{"type": "integer", "minimum": 1}, "due_at": tools.Text("可选绝对时间，RFC3339且含时区，例如2026-11-08T09:00:00+08:00；与delay_seconds只选一个。一次定时，不是周期任务，服务需运行。"),
		"context_sources": sources(),
	}, "instruction"), "future_work", "预约稍后回访")
}

func Explore() model.ToolDefinition {
	return tools.Deferred(tools.Define("schedule_exploration", "安排后台研究或制作。", map[string]any{"instruction": tools.Text("可用现有工具执行的具体方向，不是泛泛关注"), "reason": tools.Text("来自什么兴趣、经历或新材料"), "delay_seconds": map[string]any{"type": "integer", "minimum": 0},
		"due_at":          tools.Text("绝对预约时间，RFC3339，含时区；与 delay_seconds 二选一"),
		"context_sources": sources(),
	}, "instruction"), "future_work", "安排后台研究或制作")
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

type DelegateArgs struct {
	MemberID            string `json:"member_id"`
	Instruction, Reason string
	Coordinate          bool
	ContextSources      []Source `json:"context_sources"`
}

func Delegate() model.ToolDefinition {
	return tools.Define("delegate_work", "依据当前真实约定，委托同群成员完成一项具体工作。coordinate=true 可请对方组织这个子事项，不扩大原授权。写明预期结果、边界及选择理由；完成或遇到问题后会获得复看机会。", map[string]any{"member_id": tools.Text("本群另一成员ID"), "instruction": tools.Text("具体任务、预期结果和边界"), "reason": tools.Text("为什么需要这件事、为什么选择这位成员"), "coordinate": map[string]any{"type": "boolean", "description": "是否委托对方组织这项子工作；默认自己完成具体产出"},
		"context_sources": sources(),
	}, "member_id", "instruction")
}

type IDArgs struct{ ID string }

func Cancel() model.ToolDefinition {
	return tools.Deferred(tools.Define("cancel_work", "取消自己在当前聊天里已经安排、但现在不再需要的后续或研究；不能取消同伴的工作，自己的已结束工作会返回实际终态。先从已有工作中取真实 ID；用户改意或事情已解决时及时取消。", map[string]any{"id": tools.Text("自己的待执行工作 ID")}, "id"), "future_work", "取消自己的工作安排")
}

func CloseResponsibility() model.ToolDefinition {
	return tools.Define("close_responsibility", "当前事项已经完成时，结束自己对应的临时组织职责。不取消研究、不修改长期约定；需先收齐实际结果，有未完工作时返回 waiting 及具体工作。", map[string]any{"id": tools.Text("conversation.responsibilities 中自己的临时职责ID")}, "id")
}
