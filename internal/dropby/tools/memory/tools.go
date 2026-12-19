package memory

import (
	"encoding/json"
	"strings"

	"drop_by/internal/dropby/model"
	"drop_by/internal/dropby/tools"
)

const UserContext = "user_context"

type Query struct {
	SQL                   string
	Keyword               tools.Keywords
	Pattern               string
	Structure             bool
	Ranges                [][]int
	Path                  string
	StartTime             string   `json:"start_time"`
	EndTime               string   `json:"end_time"`
	WorkID                string   `json:"work_id"`
	WorkKind              []string `json:"work_kind"`
	Status                string
	History               bool
	AfterSeq              *int64 `json:"after_seq"`
	Query                 string
	Types                 []string
	Room                  string `json:"conversation_id"`
	Author                string `json:"member_id"`
	ID                    string
	Version               int
	Revision              *int
	IncludeHistory        bool  `json:"include_history"`
	SourceBodies          bool  `json:"include_source_bodies"`
	BeforeSeq             int64 `json:"before_seq"`
	Offset, Limit, Length int
}

func Recall() model.ToolDefinition {
	return tools.Define("recall", "检索聊天消息、作品、白板、记忆和工作记录。可以组合筛选条件浏览最近的记录，也可以按原词、正则表达式或大意查找。找到记录后，可以查看结构、在其中搜索或分段阅读。", tools.RecallFields(map[string]any{
		"query":                 tools.Text("用想弄清的问题或记得的大意做本地语义搜索，按相关程度排序。与 keyword、pattern、id 分开使用。"),
		"types":                 map[string]any{"description": "可多选，省略时混合查找。artifact 是作品，message 是聊天消息，memory 是个人经历，user_context 是对真人的了解，work 是工作记录，whiteboard 是白板。", "type": "array", "items": map[string]any{"type": "string", "enum": []string{"artifact", "message", "memory", "user_context", "work", "whiteboard"}}},
		"conversation_id":       tools.Text("查指定聊天的记录，包括在这里分享的作品版本。省略时跨聊天和个人活动查找。"),
		"member_id":             tools.Text("按作者筛选，真人发言填 user。工作按执行者筛选，白板按该版修改者筛选。查对真人的了解时，user 表示真人自述，system 表示推断。"),
		"start_time":            tools.Text("从这个时刻起查，含起点。填带时区的 RFC 3339 时间。消息按发送时间，工作按创建时间，作品按该版保存时间，白板和个人经历按更新时间，对真人的了解按观察时间。"),
		"end_time":              tools.Text("查到这个时刻，含终点。时间格式和各类记录的时间含义同 start_time。"),
		"before_seq":            map[string]any{"description": "只查 seq 小于这个值的聊天消息。用本页最早一条的 seq 往前翻。", "type": "integer", "minimum": 1},
		"after_seq":             map[string]any{"description": "只查 seq 大于这个值的聊天消息。与 before_seq 同用时查两者之间的消息，不含两端。", "type": "integer", "minimum": 0},
		"work_kind":             map[string]any{"description": "按工作种类查，可多选。explore 是自由探索，research 是研究或制作，revisit 是预约回访，chat 是聊天，followup 是接话，share 是分享，旧记录中的 reflect 是人物整理。", "type": "array", "items": map[string]any{"type": "string"}},
		"status":                map[string]any{"description": "按工作状态查。pending 待执行，running 进行中，done 已完成，failed 失败，stopped 已停止，superseded 已被替代，paused 暂停，waiting_budget 等待额度。", "type": "string", "enum": []string{"pending", "running", "done", "failed", "stopped", "superseded", "paused", "waiting_budget"}},
		"work_id":               tools.Text("查这次工作中发出的消息和保存的作品版本。"),
		"id":                    tools.Text("打开一条记录。填工作 ID 可看当时做了什么、工作状态、已留下的阶段进展和结果。"),
		"path":                  tools.Text("用 JSON Pointer 选择要查找或读取的字段。可直接使用检索结果或结构中返回的路径，如 /title、/content、/instruction、/result。省略时搜索整条记录，直接阅读时打开该记录的主要内容。"),
		"version":               map[string]any{"description": "指定作品或白板的版本号。按 id 打开时省略则读最新版。", "type": "integer", "minimum": 1},
		"history":               map[string]any{"description": "按 id 打开作品或白板时，传 true 同时列出各版的版本号、时间和作者或修改者。", "type": "boolean"},
		"revision":              map[string]any{"description": "按 id 读取个人经历的指定修订版，或核对一条用户了解的当前修订号。", "type": "integer", "minimum": 1},
		"include_history":       map[string]any{"description": "对真人的了解默认只查当前情况。传 true 也查已经过时的了解。", "type": "boolean"},
		"include_source_bodies": map[string]any{"description": "按 id 读取记忆时展开来源原文。个人经历可展开所引用的消息、工具结果和工作记录。对真人的了解可展开直接引用的消息。", "type": "boolean"},
	}))
}

// 检索表达式拒绝未声明字段，避免按调用者没有要求的范围检索。
func ParseQuery(raw string) (Query, error) {
	var q Query
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	err := dec.Decode(&q)
	return q, err
}

type Write struct {
	ID              string    `json:"id"`
	Revision        *int      `json:"revision"`
	Scope           string    `json:"scope"`
	Body            string    `json:"body"`
	SubjectIDs      *[]string `json:"subject_ids"`
	SourceIDs       []string  `json:"source_ids"`
	NextExploration *bool     `json:"next_exploration"`
}

func Remember() model.ToolDefinition {
	return tools.Define("remember", "按自己的视角保存个人经历。真人明确托你记住或订正某件事，用 scope=user 当场写入「关于我」。只写这次托付的部分，同一条消息里顺带聊起的事和旧聊天留给后台。更新带 id 和 revision，正文为空时删除指定条目。", map[string]any{
		"id": tools.Text("更新已有笔记的 ID；新建省略"), "revision": map[string]any{"type": "integer", "minimum": 1, "description": "更新/删除时填写读到的 revision；发生冲突先重新读取"},
		"scope":            map[string]any{"type": "string", "enum": []string{"conversation", "member", "user"}, "description": "个人经历新建默认 conversation，更新沿用原范围，member 可跨聊天使用。新建或修改「关于我」填 user"},
		"body":             tools.Text("要记下的完整内容"),
		"subject_ids":      map[string]any{"type": "array", "items": map[string]string{"type": "string"}, "description": "相关人的真实 ID，不限当前聊天成员"},
		"source_ids":       map[string]any{"type": "array", "items": map[string]string{"type": "string"}, "description": "个人经历可引用消息或行动。关于我以首个 ID 指向真人要求保存的消息，可附其他聊天依据。省略用本次触发消息"},
		"time_scope":       tools.Text("关于我：本人所说的适用时间，省略沿用"),
		"valid_until":      tools.Text("关于我：能从发言时间确定的截止时刻（RFC3339），空字符串清除"),
		"next_exploration": map[string]any{"type": "boolean", "description": "如果你希望下次自己有空时还能想起这段经历，可以把它留给那次活动。true 带上，false 撤回这次选择，省略沿用原选择。"},
		"conversation_id":  tools.Room(),
	}, "body")
}
