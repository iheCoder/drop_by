package dropby

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"drop_by/internal/dropby/model"
)

var toolActivityLabels = map[string]string{
	personalFocusTool:      "正在更新近期关注",
	"organize_context":     "正在整理思路",
	"search":               "正在搜索网页",
	"read_page":            "正在阅读网页",
	"browser":              "正在使用浏览器",
	"save_artifact":        "正在保存成果",
	"remember":             "正在整理经历",
	"schedule_exploration": "正在安排后续探索",
	"schedule_followup":    "正在记下之后想继续的事",
	"set_wakeup_rhythm":    "正在调整自己的活动节律",
	"cancel_work":          "正在取消已不需要的安排",
	"chat_card":            "正在处理互动卡片",
	"ask_question":         "正在提出一个问题",
	"recall":               "正在回顾",
	"read_tool_result":     "正在核对已有材料",
	"read_work":            "正在查看实际进展",
	"delegate_work":        "正在和同伴分工",
	"close_responsibility": "正在整理已完成的分工",
}

type Toolbox struct {
	// 工具记录中已有成员、工作和调用身份，由服务传入，成员只提供浏览动作。
	browser func(context.Context, ToolRun) (json.RawMessage, error)

	webCache webResultCache
	Store    *Store
	Model    Model
	Config   Config
	Hub      *Hub
	Activity func(Activity) func()
}

func defaultMemberTools() []string {
	return []string{"search", "read_page", "save_artifact"}
}

// 新老成员共用同一个默认工具集合。在运行时展开以保留本地配置的可逆性，
// 不改写任何已保存的人物或工具清单。自定义清单仍按显式的 browser 决定。
// 向成员介绍自己、描述协作者和实际声明工具时都使用同一份结果。
func (t *Toolbox) memberTools(m Member, c Conversation) []string {
	enabled := t.browser != nil && !c.ResearchPaused
	if slices.Contains(m.Tools, "browser") {
		if !enabled {
			return slices.DeleteFunc(slices.Clone(m.Tools), func(name string) bool { return name == "browser" })
		}
		return m.Tools
	}
	if enabled && t.Config.Browser.Enabled && slices.Equal(m.Tools, defaultMemberTools()) {
		return append(slices.Clone(m.Tools), "browser")
	}
	return m.Tools
}

const groupChatGuidance = "从你的人格、相关领域画像和当前状态出发，默认带点群里还没说过的东西。结论一样，也可以换个角度，用自己的理由、观察、经历或联想来接；别人说得绕，你也可以把关键说透。只是认同，就简短接一句、用表情，或不接，不用再讲一遍。用你平时在群里聊天的口气，前情能省就省，说到点上就停，不用拿问题收尾。"

func definition(name, desc string, properties map[string]any, required ...string) ToolDefinition {
	// JSON Schema 的 required 必须是数组；无必填参数的检索工具传 []，不能传 null。
	if required == nil {
		required = []string{}
	}
	return ToolDefinition{Type: "function", Function: ToolFunction{Name: name, Description: desc, Parameters: map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}}}
}
func textField(desc string) any { return map[string]string{"type": "string", "description": desc} }

// 简介只用来发现能力。分组按这位成员实际拥有的函数组成，例如研究暂停时
// “后续工作”仍可介绍取消安排，但不会宣称此时能安排新的研究。
var deferredMemberTools = map[string]*model.ToolGroup{
	"browser":              {Name: "local_browser", Description: "需要操作网页、查看截图或访问已登录的网站时，可用本地浏览器。"},
	"apply_instruction":    {Name: "member_settings", Description: "落实真人对人物、群聊开关、工作和分工的明确要求"},
	"set_wakeup_rhythm":    {Name: "member_settings", Description: "调整长期自主活动的作息"},
	"schedule_followup":    {Name: "future_work", Description: "预约稍后回访"},
	"schedule_exploration": {Name: "future_work", Description: "安排后台研究或制作"},
	"cancel_work":          {Name: "future_work", Description: "取消自己的工作安排"},
	"ask_question":         {Name: "chat_extras", Description: "发可自由作答的选择题"},
	"chat_card":            {Name: "chat_extras", Description: "发起或参与投票、接龙、猜谜揭晓等互动卡片"},
	"save_artifact":        {Name: "saved_works", Description: "保存或修改可打开的 Markdown 或 HTML 作品"},
}

func (t *Toolbox) Definitions(m Member, c Conversation, w Work) []ToolDefinition {
	defs := []ToolDefinition{instructionDefinition(), wakeRhythmDefinition(),
		definition(personalFocusTool, "写下你最近对哪类事感兴趣，尤其在意其中哪一点。根据自己的经历，只留眼下仍想留意的方向。临时要办的事留在待办里，做过的事留在行动记录里。", map[string]any{
			"body": textField("更新后保留的全部近期关注。没写进来的旧关注会被删掉。全部放下时传空字符串 \"\"。"),
		}, "body"),
		definition("read_domain_profile", "按 self.domain_names 中的名称读取本人的领域画像全文和版本。", map[string]any{"domain": textField("要读取的领域名称")}, "domain"),
		definition("organize_context", "用新便笺和选中的记录替换当前工作窗口。只选留与眼下话题或任务强相关、还需直接使用的记录。结合你的人格、相关领域画像和当前状态回看这段经历，你以后还想记得什么？用自己的话记下在意的具体之处，旁边附上能找回相关原文的来源。其余移出窗口。", map[string]any{
			"note":                        textField("概括和对应的来源索引写在一起，不只留 ID。可为空。"),
			"keep_message_ids":            map[string]any{"type": "array", "items": map[string]string{"type": "string"}, "description": "措辞会影响理解时保留原话，可选本人参与聊天中的消息 ID"},
			"keep_tool_run_ids":           map[string]any{"type": "array", "items": map[string]string{"type": "string"}, "description": "仍需在窗口中使用的工具结果 ID，可以选一次分段读取的结果"},
			"next_exploration_memory_ids": map[string]any{"type": "array", "items": map[string]string{"type": "string"}, "description": "下次自己有空时还想记起哪些经历？可选已有的本人记忆 ID，无需重写。"},
		}, "note"),
		definition("send_message", "可发一条或多条，每项是一条独立消息。发送后可继续行动。可发到自己所在的聊天；个人活动省略目的地时发给真人私聊。", map[string]any{
			"conversation_id": textField("目的聊天 ID，普通聊天省略则发在当前聊天"),
			"messages":        map[string]any{"type": "array", "items": map[string]string{"type": "string"}, "description": "按发送顺序排列的消息"},
			"reply_to":        textField("平常接话直接发，默认不填。需要让读者知道你特指哪一条消息时，再填那条消息的 ID。"),
			"evidence":        map[string]any{"type": "array", "items": map[string]string{"type": "string"}, "description": "可选成果 tool_run ID"},
			"notify":          map[string]any{"type": "boolean", "description": "额外系统通知，默认 false"},
		}, "messages"),
		definition("read_tool_result", "查找或读取本人可访问的工具记录。省略 id 可按 query 检索或浏览索引，提供 id 按需读取正文。", map[string]any{"id": textField("真实 tool_run ID"), "offset": map[string]any{"type": "integer", "minimum": 0}}, "id"),
		recallDefinition(),
		definition("remember", "按自己的视角保存个人经历。真人明确托你记住或订正某件事，用 scope=user 当场写入「关于我」。只写这次托付的部分，同一条消息里顺带聊起的事和旧聊天留给后台。更新带 id 和 revision，正文为空时删除指定条目。", map[string]any{
			"id": textField("更新已有笔记的 ID；新建省略"), "revision": map[string]any{"type": "integer", "minimum": 1, "description": "更新/删除时填写读到的 revision；发生冲突先重新读取"},
			"scope":            map[string]any{"type": "string", "enum": []string{"conversation", "member", "user"}, "description": "个人经历新建默认 conversation，更新沿用原范围，member 可跨聊天使用。新建或修改「关于我」填 user"},
			"body":             textField("要记下的完整内容"),
			"subject_ids":      map[string]any{"type": "array", "items": map[string]string{"type": "string"}, "description": "相关人的真实 ID，不限当前聊天成员"},
			"source_ids":       map[string]any{"type": "array", "items": map[string]string{"type": "string"}, "description": "个人经历可引用消息或行动。关于我以首个 ID 指向真人要求保存的消息，可附其他聊天依据。省略用本次触发消息"},
			"time_scope":       textField("关于我：本人所说的适用时间，省略沿用"),
			"valid_until":      textField("关于我：能从发言时间确定的截止时刻（RFC3339），空字符串清除"),
			"next_exploration": map[string]any{"type": "boolean", "description": "如果你希望下次自己有空时还能想起这段经历，可以把它留给那次活动。true 带上，false 撤回这次选择，省略沿用原选择。"},
		}, "body"),
		definition("read_work", "查看当前聊天的实际工作状态与结果。提供 id 读完整工作；省略 id 列出未完工作，可按 member_id 筛选、offset 翻页。可用 conversation_id 选择本人参与的其他聊天。", map[string]any{"id": textField("实际工作ID"), "member_id": textField("可选，浏览某位成员的未完工作"), "offset": map[string]any{"type": "integer", "minimum": 0}}),
		// 本地成果创作是基本能力，旧成员不必重新配置工具才能生成网页。
		definition("save_artifact", "保存可查看的 Markdown 或 HTML 成果，如小卡片、文章、网页草稿。HTML 使用完整自包含文档和内联样式，不依赖 CDN 或外部资源。修改时提供原 id，新版本保留历史。", map[string]any{"id": textField("修改已有成果的 ID，新建时省略"), "title": textField("具体标题"), "format": map[string]any{"type": "string", "enum": []string{"markdown", "html"}, "description": "新建默认 markdown；修改省略时沿用原格式"}, "content": textField("完整内容；HTML 使用完整源代码")}, "title", "content"),
		definition("cancel_work", "取消自己在当前聊天里已经安排、但现在不再需要的后续或研究；不能取消同伴的工作，自己的已结束工作会返回实际终态。先从已有工作中取真实 ID；用户改意或事情已解决时及时取消。", map[string]any{"id": textField("自己的待执行工作 ID")}, "id"),
	}
	// 声明本身交付群聊说明，成员第一次决定要不要接话时就能看到。
	if groupReply(c, w) {
		defs = append(defs, definition("group_chat", groupChatGuidance, map[string]any{}))
	}
	if !c.ResearchPaused {
		defs = append(defs, definition("schedule_followup", "预约稍后检查某件事，例如邀请后是否有人回应、约定是否有进展。到期会读取最新消息和工作，再自行决定行动；服务需运行。", map[string]any{"instruction": textField("到时要核对的具体事情或相关消息，以及自己的打算"), "reason": textField("来自哪段交流、兴趣或真实进展"), "delay_seconds": map[string]any{"type": "integer", "minimum": 1}, "due_at": textField("可选绝对时间，RFC3339且含时区，例如2026-11-08T09:00:00+08:00；与delay_seconds只选一个。一次定时，不是周期任务，服务需运行。")}, "instruction"))
		defs = append(defs, definition("schedule_exploration", "安排后台研究或制作。", map[string]any{"instruction": textField("可用现有工具执行的具体方向，不是泛泛关注"), "reason": textField("来自什么兴趣、经历或新材料"), "delay_seconds": map[string]any{"type": "integer", "minimum": 0}}, "instruction"))
	}
	// 本轮已看到的本人临时职责允许重复确认结束；Store 仍核对本人和事项。
	// 真正委托权限每次查当前记录，结束职责后不能继续安排同伴。
	for _, responsibility := range c.Responsibilities {
		if responsibility.MemberID != m.ID || responsibility.ScopeID == "" {
			continue
		}
		defs = append(defs, definition("close_responsibility", "当前事项已经完成时，结束自己对应的临时组织职责。不取消研究、不修改长期约定；需先收齐实际结果，有未完工作时返回 waiting 及具体工作。", map[string]any{"id": textField("conversation.responsibilities 中自己的临时职责ID")}, "id"))
		break
	}
	if t.Store.CanDelegate(c, m, w) {
		defs = append(defs, definition("delegate_work", "依据当前真实约定，委托同群成员完成一项具体工作。coordinate=true 可请对方组织这个子事项，不扩大原授权。写明预期结果、边界及选择理由；完成或遇到问题后会获得复看机会。", map[string]any{"member_id": textField("本群另一成员ID"), "instruction": textField("具体任务、预期结果和边界"), "reason": textField("为什么需要这件事、为什么选择这位成员"), "coordinate": map[string]any{"type": "boolean", "description": "是否委托对方组织这项子工作；默认自己完成具体产出"}}, "member_id", "instruction"))
	}
	{ // 交流能力属于成员；目标房间在执行时检查。
		faces := make([]string, 0, len(reactionPalette))
		for _, face := range reactionPalette {
			faces = append(faces, face.Emoji)
		}
		defs = append(defs, definition(reactionTool, "用表情回应当前聊天的一条消息，或撤回自己的回应。回应显示在原消息下，不发送新消息。可只回应表情，也可以继续交流。", map[string]any{
			"message_id": textField("本人参与聊天中的实际消息 ID"),
			"emoji":      map[string]any{"type": "string", "enum": faces},
			"present":    map[string]any{"type": "boolean", "description": "true 添加自己的回应；false 撤回自己的回应"},
		}, "message_id", "emoji", "present"))
		defs = append(defs, chatCardDefinition())
		defs = append(defs, definition("ask_question", "在聊天里发布一个可自由回答的选择题。用户也可以直接聊别的；调用成功即已发布。", map[string]any{"text": textField("一个简短自然的问题"), "options": map[string]any{"type": "array", "items": map[string]string{"type": "string"}, "minItems": 2, "description": "可选答案"}}, "text", "options"))
		defs = append(defs, definition("send_private", "向真人发送私聊消息。", map[string]any{"message": textField("自然的私聊内容"), "notify": map[string]string{"type": "boolean"}}, "message", "notify"))
	}
	for _, name := range t.memberTools(m, c) {
		switch name {
		case "browser":
			defs = append(defs, browserDefinition())
		case "search":
			if !c.ResearchPaused && t.Config.SearchKey != "" {
				defs = append(defs, definition("search", "搜索公开网页，返回标题、链接和摘要。", map[string]any{"query": textField("1 到 128 个 Unicode 字符；支持 site:、-site:、lang:、after:、before: 等搜索语法"), "count": map[string]any{"type": "integer", "minimum": 1, "maximum": 50, "description": "结果数量，省略默认 8"}, "need_content": map[string]any{"type": "boolean", "description": "是否获取正文，默认 false"}, "ori_question": map[string]any{"type": []string{"string", "null"}, "description": "原始问题，最多 128 字符"}, "localization": textField("本地化搜索使用的 IP 地址")}, "query"))
			}
		case "read_page":
			if !c.ResearchPaused && t.Config.SearchKey != "" {
				defs = append(defs, definition("read_page", "读取公开网页，返回正文或本次读取结果。", map[string]any{"url": textField("公开 HTTP(S) 地址")}, "url"))
			}
		}
	}
	defs = append(defs, definition("read_conversation", "查看自己所在聊天的信息和最近消息。", map[string]any{"conversation_id": textField("conversations 中的聊天 ID")}, "conversation_id"))
	scene := actionScene(c.Kind == "personal", w.Kind)
	for i := range defs {
		props := defs[i].Function.Parameters.(map[string]any)["properties"].(map[string]any)
		name := defs[i].Function.Name
		if name != "save_artifact" || scene == sceneChat {
			defs[i].Discovery = deferredMemberTools[name]
		}
		if name == "read_work" || name == "read_tool_result" || name == "remember" || name == "ask_question" {
			props["conversation_id"] = textField("可选，自己参与的聊天 ID；省略使用当前场景")
		}

		switch name {
		case "search", "read_page":
			props["refresh"] = map[string]any{"type": "boolean", "description": "重新获取，跳过已有缓存；默认 false"}
		}
		switch name {
		case "read_tool_result", "read_conversation", "read_work":
			props["limit"] = map[string]any{"type": "integer", "minimum": 1, "description": "列表条数；省略使用默认值"}
		}
		if name == "read_conversation" {
			props["after_message_id"] = textField("只看这个聊天里某条消息之后的新发言。用上次看到的最后一条消息 ID 接着读；省略则看最近消息。")
		}
		if name == "read_work" {
			props["conversation_id"] = textField("省略看当前场景；填本人参与的聊天 ID 看该聊天，显式填空字符串看自己的个人活动和安排")
		}
		switch name {
		case "read_tool_result":
			props["length"] = map[string]any{"type": "integer", "minimum": 1, "description": "正文读取字符数；省略默认 5000"}
		}
		if name == "read_tool_result" {
			defs[i].Function.Parameters.(map[string]any)["required"] = []string{}
			props["arguments_path"] = textField("按 ID 读取入参中的 JSON 路径，如 /content 或 /messages/0。query、offset 和 length 作用于该字段，省略路径时沿用结果读取。")
			props["query"] = textField("省略 id 时检索当前聊天可见工具的参数和结果；提供 id 时从 offset 起定位此文本")
		}
		if name == "schedule_exploration" {
			props["due_at"] = textField("绝对预约时间，RFC3339，含时区；与 delay_seconds 二选一")
		}
		if name == "schedule_exploration" || name == "schedule_followup" || name == "delegate_work" {
			props["context_sources"] = map[string]any{
				"type": "array", "description": "如果接手的人需要知道前面为什么这样约、已经查到了哪里，可以附上当时的对话或已有结果。",
				"items": map[string]any{"type": "object", "properties": map[string]any{
					"id":      textField("相关消息、作品、工作或工具记录 ID"),
					"version": map[string]any{"type": "integer", "minimum": 1, "description": "作品版本，省略则选定现在能看到的最新版"},
				}, "required": []string{"id"}},
			}
		}

	}
	return defs
}

func (t *Toolbox) Execute(ctx context.Context, c Conversation, m Member, w Work, call ToolCall) (string, error) {
	return t.execute(ctx, c, m, w, call, "")
}

func (t *Toolbox) execute(ctx context.Context, c Conversation, m Member, w Work, call ToolCall, browserBlockedBy string) (string, error) {
	// 首次向当前群发送的调用结束就放行，失败或复用回执也走这一出口。
	// 参数无法解析时没有可执行的发送，也让同伴继续；明确发往别处则与本群无关。
	if turn, ok := ctx.Value(groupTurnKey{}).(*groupTurn); ok && (call.Function.Name == "send_message" || call.Function.Name == "ask_question" || call.Function.Name == "chat_card") {
		var target struct {
			Room      string `json:"conversation_id"`
			MessageID string `json:"message_id"`
		}
		if err := json.Unmarshal([]byte(call.Function.Arguments), &target); err != nil || (target.MessageID == "" && (target.Room == "" || target.Room == turn.room)) {
			defer turn.release()
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// 停止是实际工作状态；同批后面的旧操作也不能越过停止。
	if w.ID != "" {
		var done func()
		ctx, done = t.Store.watchTool(ctx, w.ID)
		defer done()
		var status string
		err := t.Store.db.QueryRow(`SELECT status FROM work WHERE id=?`, w.ID).Scan(&status)
		if err != nil && err != sql.ErrNoRows {
			return "", err
		}
		if status == "stopped" || status == "superseded" {
			return "", errActionStopped
		}
	}
	if err := t.Store.checkMembership(c, m.ID); err != nil {
		return "", err
	}
	allowed := false
	for _, def := range t.Definitions(m, c, w) {
		if def.Function.Name == call.Function.Name {
			allowed = true
		}
	}
	if !allowed {
		// 服务可能恰好在网页操作落盘、整批回执写回工作窗口之前退出。
		// 重启后关闭浏览器只影响新操作。按原工作、成员、调用、名称和参数
		// 核对旧记录，仍交付当时的结果。这里不登记新调用，也不启动 Worker。
		if call.Function.Name == "browser" && w.ID != "" {
			run := ToolRun{WorkID: w.ID, MemberID: m.ID, CallID: call.ID, Name: call.Function.Name, Arguments: json.RawMessage(call.Function.Arguments)}
			if err := t.Store.recordedToolRun(&run); err == nil {
				if run.Status == "running" {
					return "", errUncertainTool
				}
				noteReusedTool(ctx, run.ID, run.Name, call.Function.Arguments, run.contextResult())
				return asJSON(run.receipt()), nil
			} else if err != sql.ErrNoRows {
				return "", err
			}
		}
		return "", fmt.Errorf("当前成员没有该工具权限：%s", call.Function.Name)
	}
	if strings.TrimSpace(call.ID) == "" {
		return "", fmt.Errorf("工具 %s 缺少调用 ID，无法配对执行结果", call.Function.Name)
	}
	canonical, err := decodeToolArguments([]byte(call.Function.Arguments))
	if err != nil {
		return "", err
	}
	call.Function.Arguments = asJSON(canonical)

	// 同一条模型 tool_call 的重放复用已有结果；新的调用 ID 是成员的新行动，
	// 不按相似文本去重。执行中断且结果不明时禁止盲目重放写操作。
	args, _ := canonical.(map[string]any)
	userWrite := call.Function.Name == "remember" && args["scope"] == "user"
	run := ToolRun{WorkID: w.ID, MemberID: m.ID, CallID: call.ID, ConversationID: c.ID, Name: call.Function.Name, Arguments: json.RawMessage(call.Function.Arguments), Status: "running", CreatedAt: now()}
	if run.Name == "read_work" {
		if room, explicit := args["conversation_id"].(string); explicit && room == "" {
			// 在群里查自己的个人事项，回执也归本人。发起它的聊天工作仍可通过 WorkID 追溯。
			run.ConversationID = ""
		}
	}
	// 同一模型调用可能正由另一个协程执行。先等它交付回执，再走相同的恢复判断。
	release, err := t.Store.lockRequest(ctx, [3]string{w.ID, m.ID, call.ID})
	if err != nil {
		return "", err
	}
	defer release()
	// 直接以未执行状态落盘，避免进程退出后把从未下发的调用误报为执行中断。
	// beginToolRun 优先认领旧回执，即使旧版本已经执行了后续动作也不能改写历史。
	if run.Name == "browser" && browserBlockedBy != "" {
		run.Status = "not_executed"
		run.Result = asJSON(map[string]any{
			"browser": browserNotExecuted(), "blocked_by_call_id": browserBlockedBy,
			"reason": "同批前序浏览器操作未成功，未执行此操作",
		})
	}
	existed, err := t.Store.beginToolRun(&run)
	if err != nil {
		return "", err
	}
	runID := run.ID
	if existed && run.Status != "running" {
		noteReusedTool(ctx, run.ID, run.Name, call.Function.Arguments, run.contextResult())
		return asJSON(run.receipt()), nil
	}
	if run.Status == "not_executed" {
		noteBlockedTool(ctx, run.Name, call.Function.Arguments, "同批浏览器操作未成功，未执行此操作")
		t.Hub.Publish(c.ID)
		return asJSON(run.receipt()), nil
	}
	if existed && !readOnlyTool(run.Name) && run.Name != "send_message" && run.Name != reactionTool && run.Name != "ask_question" && run.Name != "chat_card" && run.Name != personalFocusTool && !userWrite {
		noteBlockedTool(ctx, run.Name, call.Function.Arguments, "结果不明，没有重放")
		return "", errUncertainTool
	}
	// 指向特定会话的读、写在目标实际解析后报告。个人探索调用工具时，群头仍显示探索。
	if t.Activity != nil && c.ID != "" && run.Name != reactionTool && run.Name != "send_message" && run.Name != "send_private" && run.Name != "read_conversation" {
		kind, label := "tools", toolActivityLabels[run.Name]
		if run.Name == "organize_context" {
			kind = "think"
		}
		if label == "" {
			label = "正在使用工具"
		}
		defer t.Activity(Activity{ConversationID: c.ID, MemberID: m.ID, Kind: kind, Label: label})()
	}
	toolStep := beginTool(ctx, run.ID, call.Function.Name, call.Function.Arguments, existed)
	var result any
	// 当场写「关于我」、表情和当前状态会把变更与成功回执一起提交，方便恢复被打断的行动。
	receiptSaved := false
	switch {
	case userWrite:
		result, err = t.Store.rememberUserRequest(ctx, c, m.ID, w.SourceID, call.Function.Arguments, runID)
		receiptSaved = err == nil
	case call.Function.Name == reactionTool:
		result, err = t.reactToMessage(ctx, c, m, call, run.ID)
		receiptSaved = err == nil
	case call.Function.Name == personalFocusTool:
		result, err = t.Store.setPersonalFocus(ctx, c, m.ID, call.Function.Arguments, runID)
		receiptSaved = err == nil
	default:
		// 已完成的调用已在上面原样返回。中断后真的重新读取时，新结果和这次
		// 读取的时刻一起落盘，后续重放仍能分清首次发起和重新观察。
		if existed && (readOnlyTool(run.Name) || viewingCard(run.Name, call.Function.Arguments)) {
			run.RereadAt = now()
		}
		result, err = t.performRun(ctx, c, m, w, call, run)
		if organized, ok := result.(organizedContext); ok && err == nil && len(organized.NextExplorationMemoryIDs) > 0 {
			receiptSaved = true // 选择和成功回执已一起落盘，故障重放不会再次排入。
		}
	}
	status := "succeeded"
	if err != nil {
		status = "failed"
		failure := map[string]any{"error": err.Error(), "failed_at": now()}
		// 失败时网页可能已跳转，仍保留执行前采集到的目标。不能把点击超时当成操作已生效。
		if run.Name == "browser" {
			if partial, ok := result.(json.RawMessage); ok && len(partial) > 0 {
				failure["browser"] = partial
			}
		}
		result = failure
		if errors.Is(err, ErrBudget) {
			failure["status"] = "not_sent"
		}
		var transport *requestFailure
		if errors.As(err, &transport) {
			failure["execution_error"] = true
		}
		var pending *pendingResearchError
		if errors.As(err, &pending) {
			// 工具没有结束职责，但也没有发生执行故障。明确返回未完工作，
			// 模型可等待既有回报，不必把收尾反复尝试成新的后台任务。
			status = "waiting"
			result = map[string]any{"status": "waiting", "reason": err.Error(), "pending_work": pending.Work}
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, ErrStale) {
			status = "cancelled"
		}
	}
	// 完整工具返回值留在本地；旧上下文可以折叠，原始结果始终可回读。
	raw := asJSON(result)
	if !receiptSaved {
		if _, saveErr := t.Store.db.Exec(`UPDATE tool_runs SET result=?,status=?,reread_at=? WHERE id=?`, raw, status, run.RereadAt, run.ID); saveErr != nil {
			finishTool(ctx, toolStep, "failed", saveErr.Error())
			return "", saveErr
		}
	}
	run.Status, run.Result = status, raw
	finishTool(ctx, toolStep, status, run.contextResult())
	if call.Function.Name != reactionTool {
		t.Hub.Publish(c.ID)
	}
	// 即使失败也返回实际记录 ID，成员可以如实说明失败的具体来由。
	if errors.Is(err, ErrBudget) || errors.Is(err, ErrStale) || errors.Is(err, context.Canceled) {
		return "", err
	}
	return asJSON(run.receipt()), nil
}

func (t *Toolbox) performRun(ctx context.Context, c Conversation, m Member, w Work, call ToolCall, run ToolRun) (any, error) {
	// 浏览器在自己的页面上执行，仍走统一的调用身份、停止、完整回执和失败回读路径。
	if run.Name == "browser" {
		return t.browser(ctx, run)
	}
	runID := run.ID
	// 所有本地工具都用参数对象。JSON 的空值可以被解到普通结构体且不报错，
	// 用指针区分它与合法的空对象，参数异常时返回可回读的失败回执。
	var args *struct {
		Message        string          `json:"message"` // send_private 的单条正文。
		Messages       []string        `json:"messages"`
		ConversationID string          `json:"conversation_id"`
		AfterMessageID string          `json:"after_message_id"`
		ReplyTo        string          `json:"reply_to"`
		Evidence       []string        `json:"evidence"`
		ID             string          `json:"id"`
		Scope          string          `json:"scope"`
		Body           string          `json:"body"`
		Domain         string          `json:"domain"`
		Query          string          `json:"query"`
		ArgumentsPath  *string         `json:"arguments_path"`
		URL            string          `json:"url"`
		Title          string          `json:"title"`
		Content        string          `json:"content"`
		Format         string          `json:"format"`
		Instruction    string          `json:"instruction"`
		Reason         string          `json:"reason"`
		DelaySeconds   int             `json:"delay_seconds"`
		Notify         bool            `json:"notify"`
		Offset         int             `json:"offset"`
		Text           string          `json:"text"`
		Options        []string        `json:"options"`
		MemberID       string          `json:"member_id"`
		DueAt          string          `json:"due_at"`
		Coordinate     bool            `json:"coordinate"`
		ContextSources []workSourceRef `json:"context_sources"`
		Limit          int             `json:"limit"`
		Length         int             `json:"length"`
		Refresh        bool            `json:"refresh"`
		Enabled        *bool           `json:"enabled"`
		Timezone       string          `json:"timezone"`
		SetWindows     []wakeWindow    `json:"set_windows"`
		RemoveWindows  []wakeWindow    `json:"remove_windows"`
	}
	if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil || args == nil {
		return nil, fmt.Errorf("工具参数格式不正确")
	}
	if args.Limit < 0 || args.Length < 0 {
		return nil, fmt.Errorf("读取数量不能为负数")
	}
	if args.Length == 0 {
		args.Length = 5000
	}
	if c.ID != "" {
		current, err := t.Store.Conversation(c.ID)
		if err != nil {
			return nil, err
		}
		if current.Revision != c.Revision {
			return nil, ErrStale
		}
	}
	var err error
	if args.ConversationID != "" && (call.Function.Name == "read_work" || call.Function.Name == "read_tool_result" || call.Function.Name == "remember" || call.Function.Name == "ask_question") {
		c, err = t.Store.accessibleConversation(m.ID, args.ConversationID)
		if err != nil {
			return nil, err
		}
	}

	if len(args.ContextSources) > 0 && (call.Function.Name == "schedule_exploration" || call.Function.Name == "schedule_followup" || call.Function.Name == "delegate_work") {
		recipient := m.ID
		if call.Function.Name == "delegate_work" {
			recipient = args.MemberID
		}
		args.ContextSources, err = t.Store.selectWorkSources(ctx, m.ID, recipient, args.ContextSources)
		if err != nil {
			return nil, err
		}
	}
	switch call.Function.Name {
	case "apply_instruction":
		return t.applyInstruction(ctx, c, m, w, call, runID)
	case "read_domain_profile":
		member, err := t.Store.Member(m.ID)
		if err != nil {
			return nil, err
		}
		// 一个行动使用同一版身份。编辑后回到最新现场，再决定要读哪项画像。
		if member.ProfileRevision != m.ProfileRevision {
			return nil, ErrStale
		}
		domain := strings.TrimSpace(args.Domain)
		for _, profile := range member.DomainProfiles {
			if profile.Domain == domain {
				return map[string]any{"domain": profile.Domain, "profile": profile.Profile, "profile_revision": member.ProfileRevision}, nil
			}
		}
		return nil, fmt.Errorf("没有名为 %q 的领域画像，可查看 self.domain_names", domain)
	case "group_chat":
		return groupChatGuidance, nil
	case "organize_context":
		organized, err := t.Store.organizeContext(c, m, call.Function.Arguments)
		if err == nil && len(organized.NextExplorationMemoryIDs) > 0 {
			err = t.Store.Guard(c.ID, c.Revision, func(tx *sql.Tx) error {
				for _, id := range organized.NextExplorationMemoryIDs {
					if err := selectExplorationMemory(tx, m.ID, id); err != nil {
						return err
					}
				}
				if runID != "" {
					_, err := tx.Exec(`UPDATE tool_runs SET status='succeeded',result=?,reread_at=? WHERE id=?`, asJSON(organized), run.RereadAt, runID)
					return err
				}
				return nil
			})
		}
		return organized, err
	case "send_message":
		return t.sendMessage(ctx, c, m, w, messageIDForRun(runID), args.ConversationID, args.Messages, args.ReplyTo, args.Evidence, args.Notify)
	case "read_conversation":
		room, err := t.Store.accessibleConversation(m.ID, args.ConversationID)
		if err != nil {
			return nil, err
		}
		if t.Activity != nil {
			defer t.Activity(Activity{ConversationID: room.ID, MemberID: m.ID, Kind: "read", Label: "正在看聊天近况"})()
		}
		room.Avatar = ""
		limit := args.Limit
		if limit == 0 {
			limit = 16
		}
		if args.AfterMessageID != "" {
			var seq int64
			err := t.Store.db.QueryRowContext(ctx, `SELECT seq FROM messages WHERE conversation_id=? AND id=? AND NOT (author_id='system' AND substr(id,1,7)='budget_')`, room.ID, args.AfterMessageID).Scan(&seq)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, fmt.Errorf("在这个聊天找不到起点消息 %s，请核对消息 ID", args.AfterMessageID)
			}
			if err != nil {
				return nil, err
			}
			if limit < 1 {
				return nil, fmt.Errorf("limit 必须大于零")
			}
			// 多取一条只用来判断是否还有下一页。成员下次从实际交付的末条继续读。
			fetch := limit
			if fetch < math.MaxInt {
				fetch++
			}
			messages, err := t.Store.chatMessagePage(room.ID, seq, math.MaxInt64, fetch, true)
			if err != nil {
				return nil, err
			}
			more := len(messages) > limit
			if more {
				messages = messages[:limit]
			}
			page := map[string]any{"messages": messages, "has_more": more}
			if len(messages) == 0 {
				page["summary"] = "这条之后没有新消息"
			}
			return page, nil
		}
		messages, err := t.Store.Messages(room.ID, 0, limit)
		if err != nil {
			return nil, err
		}
		return map[string]any{"conversation": room, "messages": messages}, nil
	case "schedule_followup":
		due, err := followupTime(time.Now(), args.DelaySeconds, args.DueAt)
		if err != nil {
			return nil, err
		}
		return t.Store.ScheduleFollowup(c, m, w, args.Instruction, args.Reason, due, args.ContextSources...)
	case "set_wakeup_rhythm":
		return t.Store.UpdateWakeRhythm(m.ID, wakePatch{Enabled: args.Enabled, Timezone: args.Timezone, Set: args.SetWindows, Remove: args.RemoveWindows})
	case "close_responsibility":
		return map[string]string{"responsibility_id": args.ID, "status": "closed"}, t.Store.CloseResponsibility(c, m, w, args.ID)
	case "cancel_work":
		return t.Store.CancelOwnWork(c, m, args.ID)
	case "chat_card":
		var card cardArgs
		if err := json.Unmarshal([]byte(call.Function.Arguments), &card); err != nil {
			return nil, err
		}
		return t.chatCard(ctx, c, m, w, messageIDForRun(runID), card)
	case "ask_question":
		return t.sendQuestion(ctx, c, m, w, messageIDForRun(runID), args.Text, args.Options)
	case "read_tool_result":
		if args.ID == "" {
			if args.ArgumentsPath != nil {
				return nil, fmt.Errorf("读取入参字段需要工具记录 ID")
			}
			return t.toolIndex(c.ID, m.ID, args.Query, args.Offset, args.Limit)
		}
		var run ToolRun
		var originalArguments string
		if err := t.Store.db.QueryRow(`SELECT member_id,name,result,arguments,created_at,reread_at FROM tool_runs WHERE id=? AND ((conversation_id='' AND member_id=?) OR conversation_id IN (SELECT conversation_id FROM participants WHERE member_id=?))`, args.ID, m.ID, m.ID).Scan(&run.MemberID, &run.Name, &run.Result, &originalArguments, &run.CreatedAt, &run.RereadAt); err != nil {
			return nil, fmt.Errorf("当前聊天没有这条可读取的行动记录")
		}
		if !toolResultVisibleTo(run, m.ID) {
			return nil, fmt.Errorf("当前聊天没有这条可读取的行动记录")
		}
		// 原结果与入参字段共用字符坐标。按字段读取时只回传该页，
		// 避免把数据库里的完整草稿再附在响应旁边。
		body := run.Result
		page := map[string]any{"tool_run_id": args.ID, "name": run.Name, "created_at": run.CreatedAt}
		if run.RereadAt != "" {
			page["reread_at"] = run.RereadAt
		}
		if args.ArgumentsPath != nil {
			body, err = toolArgumentText(originalArguments, *args.ArgumentsPath)
			if err != nil {
				return nil, err
			}
			page["arguments_path"] = *args.ArgumentsPath
		} else {
			page["arguments"] = json.RawMessage(originalArguments)
			if run.Name == "browser" {
				summary := string(browserReceipt(args.ID, json.RawMessage(body)))
				if summary != body {
					page["browser_image_id"] = args.ID
					body = summary
				}
			}
		}
		chars := []rune(body)
		if args.Offset < 0 || args.Offset > len(chars) {
			return nil, fmt.Errorf("读取位置无效")
		}
		if args.ArgumentsPath != nil {
			page["total_chars"] = len(chars)
		}
		if args.Query != "" {
			suffix := string(chars[args.Offset:])
			position := strings.Index(suffix, args.Query)
			if position < 0 {
				miss := map[string]any{"tool_run_id": args.ID, "found": false}
				if args.ArgumentsPath != nil {
					miss["arguments_path"], miss["total_chars"] = *args.ArgumentsPath, len(chars)
				}
				return miss, nil
			}
			args.Offset += utf8.RuneCountInString(suffix[:position])
		}
		end := args.Offset + min(args.Length, len(chars)-args.Offset)
		page["content"], page["next_offset"], page["has_more"] = string(chars[args.Offset:end]), end, end < len(chars)
		return page, nil
	case "recall":
		var q recallRequest
		decoder := json.NewDecoder(strings.NewReader(call.Function.Arguments))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&q); err != nil {
			return nil, err
		}
		return t.Store.recall(ctx, m.ID, q)
	case "search", "read_page":
		// 原生参数完整传给供应商；refresh 只控制本地缓存。
		var body map[string]any
		if err := json.Unmarshal([]byte(call.Function.Arguments), &body); err != nil {
			return nil, err
		}
		delete(body, "refresh")
		path := "fetch"
		if call.Function.Name == "search" {
			path = "search"
			if _, ok := body["count"]; !ok {
				body["count"] = 8
			}
			if _, ok := body["need_content"]; !ok {
				body["need_content"] = false
			}
		}
		return t.cachedWeb(ctx, c.ID, path, body, func() (map[string]any, error) {
			var out map[string]any
			if err := t.webRequest(withUsageCall(ctx, workUsage(call.Function.Name, m.ID, c, w)), path, body, &out); err != nil {
				return nil, err
			}
			if path == "fetch" {
				out["url"] = args.URL
			}
			return out, nil
		}, args.Refresh)

	case "remember":
		var memory memoryWrite
		if err := json.Unmarshal([]byte(call.Function.Arguments), &memory); err != nil {
			return nil, fmt.Errorf("经历参数格式不正确")
		}
		return t.remember(ctx, c, m, w, memory)
	case "read_work":
		// 区分省略（当前聊天）与明确选择自己的个人空间。这样成员可以在接到
		// 真人指示的房间找到被打断的那项工作，无须把所有待办放进每次开场。
		var selection struct {
			Room *string `json:"conversation_id"`
		}
		if err := json.Unmarshal([]byte(call.Function.Arguments), &selection); err != nil {
			return nil, err
		}
		personal := selection.Room != nil && *selection.Room == ""
		roomID := c.ID
		if personal {
			roomID = ""
		}
		if args.ID != "" {
			w, err := t.Store.ReadWork(roomID, args.ID)
			if err == nil && roomID == "" && w.MemberID != m.ID {
				return nil, fmt.Errorf("这不是你的个人行动")
			}
			return roleWork(w), err
		}
		jobs, err := t.Store.OpenWork(roomID, personal)
		if err != nil {
			return nil, err
		}
		filtered := jobs[:0]
		for _, job := range jobs {
			if (roomID != "" || job.MemberID == m.ID) && (args.MemberID == "" || args.MemberID == job.MemberID) {
				filtered = append(filtered, job)
			}
		}
		if args.Offset < 0 || args.Offset > len(filtered) {
			return nil, fmt.Errorf("读取位置无效")
		}
		limit := args.Limit
		if limit == 0 {
			limit = 20
		}
		end := args.Offset + min(limit, len(filtered)-args.Offset)
		page := filtered[args.Offset:end]
		for i := range page {
			page[i] = roleWork(page[i])
		}
		return map[string]any{"work": page, "next_offset": end, "has_more": end < len(filtered)}, nil
	case "delegate_work":
		assigned, err := t.Store.delegateWork(c, m, w, args.MemberID, args.Instruction, args.Reason, args.ContextSources, args.Coordinate)
		return map[string]any{"work_id": assigned.ID, "work": assigned}, err
	case "save_artifact":
		return t.saveArtifact(ctx, c, m, w, Artifact{ID: args.ID, Title: args.Title, Content: args.Content, Format: args.Format})
	case "schedule_exploration":
		if args.DelaySeconds < 0 {
			return nil, fmt.Errorf("延时不能为负数")
		}
		due := time.Now().Add(time.Duration(args.DelaySeconds) * time.Second)
		if args.DueAt != "" {
			due, err = followupTime(time.Now(), args.DelaySeconds, args.DueAt)
			if err != nil {
				return nil, err
			}
		}
		return t.Schedule(ctx, c, m, w, args.Instruction, args.Reason, due, args.ContextSources...)

	case "send_private":
		if strings.TrimSpace(args.Message) == "" {
			return nil, fmt.Errorf("私聊消息为空")
		}
		direct, err := t.Store.CreateConversation(m.Name, "direct", []string{m.ID}, t.Config.ExploreInterval)
		if err != nil {
			return nil, err
		}
		if t.Activity != nil {
			defer t.Activity(Activity{ConversationID: direct.ID, MemberID: m.ID, Kind: "reply", Label: "正在发送消息"})()
		}
		message := Message{workID: w.ID, ID: t.Store.ids.New("msg"), ConversationID: direct.ID, AuthorID: m.ID, Body: args.Message, Notify: args.Notify, CreatedAt: now()}
		err = t.Store.Guard(c.ID, c.Revision, func(tx *sql.Tx) error {
			var paused bool
			if err := tx.QueryRow(`SELECT discussion_paused FROM conversations WHERE id=?`, direct.ID).Scan(&paused); err != nil {
				return err
			}
			if paused {
				return fmt.Errorf("私聊已暂停，不能绕过停止要求")
			}
			return insertMessage(tx, message)
		})
		if err == nil {
			t.Hub.Publish(direct.ID)
			noteSentMessage(ctx, m.ID, c.ID, direct.ID, message.ID, false)
		}
		return map[string]string{"conversation_id": direct.ID, "message_id": message.ID, "message": message.Body}, err
	}
	return nil, fmt.Errorf("未知工具")
}

func (t *Toolbox) Schedule(ctx context.Context, c Conversation, m Member, source Work, instruction, reason string, due time.Time, materials ...workSourceRef) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if c.ResearchPaused {
		return nil, fmt.Errorf("研究已停止")
	}
	if strings.TrimSpace(instruction) == "" {
		return nil, fmt.Errorf("后台行动需要具体内容")
	}
	w := Work{ID: t.Store.ids.New("work"), ParentID: source.ID, ConversationID: c.ID, MemberID: m.ID, RootID: rootOf(source), Autonomous: autonomousWork(source), Kind: "research", Instruction: instruction, Reason: reason, SourceID: source.SourceID, Status: "pending", DueAt: due.UnixMilli(), CreatedAt: now()}
	w.ContextSources = materials
	err := t.Store.Guard(c.ID, c.Revision, func(tx *sql.Tx) error {
		return insertWork(tx, w)
	})
	return map[string]any{"work_id": w.ID, "due_at": w.DueAt, "status": "pending"}, err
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

func decode(s string, out any) { _ = json.Unmarshal([]byte(s), out) }

// 这些现有工具只读取数据；结果未落盘的读取可以重做。写入/发送不走这条路径。
func readOnlyTool(name string) bool {
	switch name {
	case "group_chat", "organize_context", "search", "read_page", "read_conversation", "recall", "read_work", "read_tool_result", "read_domain_profile":
		return true
	}
	return false
}
