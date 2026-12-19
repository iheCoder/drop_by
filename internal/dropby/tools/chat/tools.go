package chat

import (
	"encoding/json"

	"drop_by/internal/dropby/model"
	"drop_by/internal/dropby/tools"
)

const Guidance = `从你的人格、相关领域画像和当前状态出发，尽可能带来群里还没说过的东西。换作你，有什么不同的看法、偏好或做法？

即使认同，也别停在认同上。顺着你在意的地方想下去，已经知道的这些东西里，还有什么没被注意到、没想透的？补上没说到的，把绕的话说透，或放开去联想。值得深究的就追下去，善用工具，必要时切换模式。

只有尽了心思，仍然完全认同、也没什么可补充时，才简短接一句、用表情，或不接。用你平时在群里聊天的口气，前面说过的不用再讲，说到点上就停，不用拿问题收尾。`

// 发送目标是当前群时才结束本轮排队。查阅旧卡不会发送，参数无法解析时也无需再等。
func ReleasesTurn(name, raw, room string) bool {
	if name != "send_message" && name != "ask_question" && name != "chat_card" {
		return false
	}
	var target struct {
		Reaction  json.RawMessage `json:"reaction"`
		Target    string
		Room      string `json:"conversation_id"`
		MessageID string `json:"message_id"`
	}
	return json.Unmarshal([]byte(raw), &target) != nil || (target.Target != "private" && len(target.Reaction) == 0 && target.MessageID == "" && (target.Room == "" || target.Room == room))
}

const messageMediaGuide = "正文支持 Markdown。聊天附件可直接用 images 或 media 中的 url，缺少地址时可用 read_conversation 回读。用 ![说明](图片地址) 插图，同段相邻图片组成图集。将 YouTube 链接、视频或音频地址单独放一行即可嵌入播放器，也可写成 [标题](地址)，说明文字可放在上下行。行内链接可悬停预览，网页链接单独成段显示预览卡片。"

type SendArgs struct {
	Whiteboards    []string `json:"whiteboards,omitempty"`
	Target         string
	Reaction       json.RawMessage
	ConversationID string   `json:"conversation_id"`
	Messages       []string `json:"messages"`
	ReplyTo        string   `json:"reply_to"`
	Evidence       []string `json:"evidence"`
	Inline         bool     `json:"inline"`
	Notify         bool     `json:"notify"`
}

func Send() model.ToolDefinition {
	faces := make([]string, 0, len(ReactionPalette))
	for _, face := range ReactionPalette {
		faces = append(faces, face.Emoji)
	}
	return tools.Define("send_message", "填 messages 发消息，可通过 whiteboards 引用群白板，或单独填 reaction 回应或撤回表情（不发新消息）。可发一条或多条，每项是一条独立消息。发送后可继续行动。可发到自己所在的聊天；个人活动省略目的地时发给真人私聊。", map[string]any{
		"target": map[string]any{"type": "string", "enum": []string{"private"}, "description": "发给真人私聊，自动找到或创建会话"},
		"reaction": map[string]any{"type": "object", "properties": map[string]any{
			"message_id": tools.Text("本人参与聊天中的实际消息 ID"),
			"emoji":      map[string]any{"type": "string", "enum": faces},
			"present":    map[string]any{"type": "boolean", "description": "true 添加，false 撤回自己的回应"},
		}, "required": []string{"message_id", "emoji", "present"}},
		"conversation_id": tools.Text("目的聊天 ID，普通聊天省略则发在当前聊天"),
		"messages":        map[string]any{"type": "array", "items": map[string]string{"type": "string"}, "description": "按发送顺序排列的消息。" + messageMediaGuide},
		"reply_to":        tools.Text("平常接话直接发，默认不填。需要让读者知道你特指哪一条消息时，再填那条消息的 ID。"),
		"whiteboards":     map[string]any{"type": "array", "items": map[string]string{"type": "string"}, "description": "引用目标群里的白板，按顺序填白板 ID。多条消息时附在最后一条，也可以只发白板。"},
		"evidence":        map[string]any{"type": "array", "items": map[string]string{"type": "string"}, "description": "分享作品时，填写保存该版本时返回的 tool_run_id，或查找已有作品时得到的 save_run_id。"},
		"inline":          map[string]any{"type": "boolean", "description": "适合在聊天中直接操作时，设为 true 内嵌 evidence 中的 HTML。默认显示普通卡片，多条消息仅最后一条内嵌。"},
		"notify":          map[string]any{"type": "boolean", "description": "额外系统通知，默认 false"},
	})
}

type ReadArgs struct {
	IncludeMembers bool   `json:"include_members"`
	ConversationID string `json:"conversation_id"`
	AfterMessageID string `json:"after_message_id"`
	Limit          int
}

func Read() model.ToolDefinition {
	return tools.Define("read_conversation", "查看聊天和成员目录，或读取指定聊天的信息与消息。", map[string]any{"conversation_id": tools.Text("填写聊天 ID 读取该聊天。省略时只列出聊天和成员的名称、ID 及对应关系。"),
		"limit":            map[string]any{"type": "integer", "minimum": 1, "description": "读取的消息条数，默认 16。"},
		"include_members":  map[string]any{"type": "boolean", "description": "同时查看群成员的公开人物设定和工具，方便商量分工"},
		"after_message_id": tools.Text("只看这个聊天里某条消息之后的新发言。用上次看到的最后一条消息 ID 接着读；省略则看最近消息。"),
	})
}

const ReactionName = "react_to_message"

// 浏览器和成员工具使用同一套表情，避免同一个字形的不同编码被计为两种回应。
var ReactionPalette = []struct {
	Emoji string `json:"emoji"`
	Label string `json:"label"`
}{
	{"👍", "赞"}, {"❤️", "喜欢"}, {"😂", "大笑"}, {"🙌", "击掌"},
	{"🤔", "思考"}, {"🎉", "庆祝"}, {"😊", "微笑"}, {"👀", "关注"},
}

type CardArgs struct {
	ConversationID string   `json:"conversation_id"`
	Kind           string   `json:"kind"`
	Text           string   `json:"text"`
	Options        []string `json:"options"`
	Reveal         string   `json:"reveal"`
	MessageID      string   `json:"message_id"`
	Option         *int     `json:"option"`
	Entry          string   `json:"entry"`
}

// chat_card 也能只查看旧卡；恢复这种读取时，结果反映此刻的投票或接龙。
func ViewingCard(name, raw string) bool {
	var args CardArgs
	return name == "chat_card" && json.Unmarshal([]byte(raw), &args) == nil && args.MessageID != "" && args.Option == nil && args.Entry == ""
}

func Card() model.ToolDefinition {
	return tools.Deferred(tools.Define("chat_card", "question 发布可自由回答的选择题（text 和至少两个 options）。也可在聊天中发起投票、接龙，或发布点击后揭晓的内容。普通闲聊不用发卡。要参与已有卡，填写 message_id 和自己的 option（从 0 开始）或 entry。要了解当前接龙或自己投票后的结果，可只填 message_id。", map[string]any{
		"kind":            map[string]any{"type": "string", "enum": []string{"question", "poll", "chain", "reveal"}},
		"conversation_id": tools.Text("question 可指定本人参与的聊天"),
		"text":            tools.Text("新卡片的简短问题、邀请或描述"), "options": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		"reveal":     tools.Text("揭晓卡点开后显示的内容；投票可选填，投完才显示。支持 Markdown"),
		"message_id": tools.Text("已发布卡片的消息 ID；新建时省略"),
		"option":     map[string]any{"type": "integer", "minimum": 0, "description": "提交自己的最终选项，每人一票"},
		"entry":      tools.Text("自己想补充的一项接龙内容"),
	}), "chat_extras", "发布选择题，发起或参与投票、接龙、猜谜揭晓等互动卡片")
}
