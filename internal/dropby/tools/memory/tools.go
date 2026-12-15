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
	Full                  bool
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

// SQL 查原文与分享，query 按大意找，id 按版本精读。每种方式沿用相同的数据归属。
func Recall() model.ToolDefinition {
	return tools.Define("recall", "回顾自己可见的作品、聊天原话、个人经历和对真人的了解。用 query 按想弄清的问题找候选，用 sql 按原词、日期和条件查，或按 id 读原件与依据。长结果默认展示原文预览，可用 full 要求完整返回。分享作品可把对应版本的 save_run_id 放进 send_message.evidence。", map[string]any{
		"sql":                   tools.Text("只读 SQLite 查询，条件、排序和分页直接写在 SQL 中。records(kind: artifact/message/memory, id, version, revision, seq, title, body, author_id, mine, conversation_id, created_at, local_time, save_run_id)，mine=1 表示本人，local_time 是服务本地时间。shares(message_id, conversation_id, conversation_name, artifact_id, version, save_run_id) 是聊天实际引用的作品版本。user_context(id,body,kind,observed_at,time_scope,valid_until,historical,revision,reason,source_ids,based_on) 是可见的用户了解，kind 为 stated 或 inferred，末两列是 JSON 编号数组，可联查 records 中的原话。"),
		"query":                 tools.Text("用整句大意做本地向量搜索，候选按相关程度排序。省略查询可按时间浏览。sql、query、id 三选一"),
		"full":                  map[string]any{"type": "boolean", "description": "完整交付本次结果。按 id 可通读整条记录；语义搜索可读取本页候选的正文。默认长结果仅展示原文预览，完整结果可按 tool_run_id 回读。"},
		"types":                 map[string]any{"type": "array", "description": "memory 是成员自己的经历，user_context 是对真人的了解。省略则混合查找。", "items": map[string]any{"type": "string", "enum": []string{"artifact", "message", "memory", UserContext}}},
		"conversation_id":       tools.Text("只看这个聊天里的记录与分享；省略时跨本人可见的场景"),
		"member_id":             tools.Text("只看这位作者的记录；用户了解中 user 表示真人自述，system 表示推断"),
		"id":                    tools.Text("打开记录 ID，也可以直接填工作 ID 查看实际工作和结果"),
		"version":               map[string]any{"type": "integer", "minimum": 1, "description": "作品版本；按 ID 省略时读最新可见版"},
		"revision":              map[string]any{"type": "integer", "minimum": 1, "description": "个人经历可读指定修订版；用户了解可核对当前修订号"},
		"include_history":       map[string]any{"type": "boolean", "description": "用户了解默认只查当前情况；true 也查历史，含 SQL 的 user_context 表"},
		"include_source_bodies": map[string]any{"type": "boolean", "description": "读取记忆时展开来源的完整正文"},
		"offset":                map[string]any{"type": "integer", "minimum": 0, "description": "搜索结果偏移，或打开作品、消息的正文字符位置"},
		"before_seq":            map[string]any{"type": "integer", "minimum": 1, "description": "仅查序号更早的聊天消息，排除其他类型；用结果的 seq 连续向前翻页"},
		"limit":                 map[string]any{"type": "integer", "minimum": 1, "description": "每页候选数，默认 12"},
		"length":                map[string]any{"type": "integer", "minimum": 1, "description": "打开作品或消息时明确要读的字符数"},
	})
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
