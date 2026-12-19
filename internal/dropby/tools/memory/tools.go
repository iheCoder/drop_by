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
		"member_id":             tools.Text("按作者筛选，真人发言填 user。工作按执行者筛选，白板按该版修改者筛选。查对真人的了解时，user 包括本人要求和自述，system 表示推断。"),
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

func Remember() model.ToolDefinition {
	ids := func(desc string) any {
		return map[string]any{"type": "array", "items": map[string]string{"type": "string"}, "description": desc}
	}
	fields := map[string]any{
		"action":            map[string]any{"type": "string", "enum": []string{"upsert", "archive", "retire", "forget"}, "description": "upsert 新增或修订，能完善已有条目就更新它。archive 将过去成立、现在已结束的情况留作历史。retire 撤回原先就误解的判断，只有范围过宽时用 upsert 收窄。forget 按本人明确要求遗忘。"},
		"id":                tools.Text("要修改或移除的记忆条目 ID。新建时省略。"),
		"body":              tools.Text("新增或改写时写完整的认识，保留适用对象、场景和时间。经过和依据留在原记录里。仅补充依据时省略。"),
		"kind":              map[string]any{"type": "string", "enum": []string{"requested", "stated", "inferred"}, "description": "新建时填写，更新省略则沿用。requested 是本人明确要求记住或以后遵守的内容，stated 是本人直接陈述的情况，inferred 是从交流中推断的认识。"},
		"source_ids":        ids("支持这项认识的聊天消息或记忆条目 ID，可混用，默认追加。保留理解原意所需的上下文。填 requested 时，首项放本人提出要求的消息 ID。forget 时，首项放本人要求遗忘的消息 ID，后续只列本人明确要求整段撤出记忆依据的旧消息 ID。只撤原话时可省略 id。"),
		"remove_source_ids": ids("修订时移除的不再适用的依据 ID，其他依据保留。"),
		"merge_ids":         ids("用 upsert 把重复条目并入 id，合并依据并转移其他条目的引用。合并后如需改写，提供新正文，保留本人明确要求的原意和范围。"),
		"valid_until":       tools.Text("能确定截止时刻时填带时区的 RFC 3339 时间。省略沿用，空字符串清除。"),
		"reason":            tools.Text("撤回误解时说明错在哪里，方便以后重读相关材料时识别。"),
	}
	return tools.Define("remember", "维护对真人用户的长期了解。本人明确要求记住、订正或遗忘时当场处理，也可以主动记下值得长期保留的认识。本人限定了只记哪些，就只记这些。结合已有记忆判断，同一情境和时间范围内，本人的明确要求优先于本人陈述，陈述优先于推断。本人后来明确更正的，以更正为准。", map[string]any{
		"changes": map[string]any{"type": "array", "description": "一次提交一项或多项改动。同一条目的改动合在一项，涉及的其他判断也一起复查。", "items": map[string]any{"type": "object", "properties": fields, "required": []string{"action"}, "additionalProperties": false}},
	}, "changes")
}
