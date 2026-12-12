package member

import (
	"drop_by/internal/dropby/model"
	"drop_by/internal/dropby/tools"
)

// 指令由正在参与的成员理解。这个工具只负责落实明确的共享变化，普通聊天无需调用。
// 复用既有 Control 写入路径，避免另一份协调状态或另一轮模型审批。
func Instruction() model.ToolDefinition {
	array := func(props map[string]any, required ...string) any {
		items := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
		if len(required) > 0 {
			items["required"] = required
		}
		return map[string]any{"type": "array", "items": items}
	}
	ids := map[string]any{"type": "array", "items": map[string]string{"type": "string"}}
	return tools.Deferred(tools.Define("apply_instruction", "落实真人明确提出的暂停、继续、工作调整、人物设定或组织职责。普通聊天无需调用。source_id 引用实际真人消息；只填写需要改变的部分。职责可长期或限于一件事，撤销职责不等于取消工作。", map[string]any{
		"conversation_id": tools.Text("目标聊天，省略为当前聊天"), "source_id": tools.Text("明确指示的真人消息 ID"),
		"discussion": map[string]any{"type": "string", "enum": []string{"keep", "pause", "resume"}}, "research": map[string]any{"type": "string", "enum": []string{"keep", "pause", "resume"}},
		"related_work_id": tools.Text("已有事项 ID，交接或继续该事项时填写"),
		"stop_ids":        ids, "resume_ids": ids, "complete_ids": ids,
		"updates":                array(map[string]any{"id": tools.Text("实际工作 ID"), "instruction": tools.Text("调整后的方向")}),
		"responsibility_changes": array(map[string]any{"id": tools.Text("修改或撤销已有职责时填写"), "member_id": tools.Text("承担职责的成员"), "scope_id": tools.Text("空串为长期；this 为本次事项；也可用已有工作 ID"), "body": tools.Text("职责内容"), "revoke": map[string]string{"type": "boolean"}}),
		"preference_updates": array(map[string]any{
			"member_id":         tools.Text("成员 ID"),
			"profile":           tools.Text("真人明确修改通用性情时，给出调整后的完整人格正文。按原意和力度落实，保留其他特点。随口举例保留原有范围。仅与用户相处的长期约定用 remember，本次要求留在当前交流"),
			"source_id":         tools.Text("同一真人消息 ID"),
			"expected_revision": map[string]any{"type": "integer", "description": "目标成员当前人物设定的版本。修改自己时取 self.profile_revision，未取得时省略"},
			"change_note":       tools.Text("简述这次修改了什么"),
			"domain_profile_updates": array(map[string]any{
				"domain":  tools.Text("真人明确设置的领域。修改已有画像时使用实际领域名"),
				"profile": tools.Text("真人明确修改该领域时，结合 read_domain_profile 读到的现有全文提交完整画像。按真人给出的力度落实，保留仍成立的具体偏好。删除时省略"),
				"remove":  map[string]any{"type": "boolean", "description": "真人明确移除这一项画像时填写 true"},
			}, "domain"),
		}),
	}, "source_id"), "member_settings", "落实真人对人物、群聊开关、工作和分工的明确要求")
}

func WakeRhythm() model.ToolDefinition {
	window := func(mean bool) map[string]any {
		props := map[string]any{
			"weekdays": map[string]any{"type": "array", "items": map[string]any{"type": "integer", "minimum": 1, "maximum": 7}, "description": "1 到 7 表示周一到周日。省略表示每天"},
			"start":    tools.Text("开始时刻 HH:MM，含该分钟"),
			"end":      tools.Text("结束时刻 HH:MM，不含该分钟。24:00 表示当天结束；早于 start 表示跨过午夜"),
		}
		required := []string{"start", "end"}
		if mean {
			props["mean_minutes"] = map[string]any{"type": "integer", "minimum": 0, "description": "该时段两次自主活动机会之间的平均分钟数，实际间隔随机变化。0 表示该时段不唤醒"}
			required = append(required, "mean_minutes")
		}
		return map[string]any{"type": "object", "additionalProperties": false, "properties": props, "required": required}
	}
	return tools.Deferred(tools.Define("set_wakeup_rhythm", "读取或调整自己的长期自主活动节律。唤醒是自主活动机会，不要求发消息。没有提供修改参数时，返回当前节律。当真人要求调整你的长期主动性、活动时间，或明确修改了与主动性、作息有关的人格时，可以使用本工具调整节律。结合当前节律、你的人格和真人的意思决定调整方式；真人给出了明确时间或频率时，遵照其要求。只改变本次要求涉及的部分，未涉及的部分保持不变。一次活动、情绪或临时安排不改变长期节律。某件具体事情的后续安排使用 schedule_followup。关闭自主唤醒不影响待办和普通回复。", map[string]any{
		"enabled":        map[string]any{"type": "boolean", "description": "省略则保持开关。false 关闭自主唤醒"},
		"timezone":       tools.Text("IANA 时区，省略则保持。例如 Asia/Shanghai"),
		"set_windows":    map[string]any{"type": "array", "description": "新增或按相同星期和时间范围替换时段。不提交的时段保持原样", "items": window(true)},
		"remove_windows": map[string]any{"type": "array", "description": "按星期和时间范围删除时段", "items": window(false)},
	}), "member_settings", "调整长期自主活动的作息")
}

const FocusName = "set_personal_focus"

func Focus() model.ToolDefinition {
	return tools.Define(FocusName, "写下你最近对哪类事感兴趣，尤其在意其中哪一点。根据自己的经历，只留眼下仍想留意的方向。临时要办的事留在待办里，做过的事留在行动记录里。", map[string]any{
		"body": tools.Text("更新后保留的全部近期关注。没写进来的旧关注会被删掉。全部放下时传空字符串 \"\"。"),
	}, "body")
}

type DomainArgs struct{ Domain string }

func Domain() model.ToolDefinition {
	return tools.Define("read_domain_profile", "按 self.domain_names 中的名称读取本人的领域画像全文和版本。", map[string]any{"domain": tools.Text("要读取的领域名称")}, "domain")
}
