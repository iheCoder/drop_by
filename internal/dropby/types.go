package dropby

import (
	"encoding/json"
	"errors"
	"time"
)

// 这里的结构只描述真实记录和执行边界。性格、兴趣、关系与经历保留为自然语言，
// 不把朋友的变化压成分数，也不把每句话都转换成一个待办。
type Member struct {
	ID              string          `json:"id"`
	Name            string          `json:"name"`
	Direction       string          `json:"direction"`
	Profile         string          `json:"profile"`
	DomainProfiles  []DomainProfile `json:"domain_profiles,omitempty"`
	ProfileRevision int             `json:"profile_revision"` // 人格正文和领域画像共用一个编辑版本。
	Color           string          `json:"color"`
	Avatar          string          `json:"avatar,omitempty"`
	AvatarIcon      string          `json:"avatar_icon,omitempty"`
	Voice           string          `json:"voice,omitempty"` // 下次接通时使用，不参与人格版本。
	Questions       []Question      `json:"questions"`
	Answers         []string        `json:"answers"`
	Tools           []string        `json:"tools"`
	CreatedAt       string          `json:"created_at"`
}

// 领域名来自真人设定。正文保留该领域的具体品味和判断标准。
type DomainProfile struct {
	Domain  string `json:"domain"`
	Profile string `json:"profile"`
}

type Question struct {
	Text    string   `json:"text"`
	Options []string `json:"options"`
}

type Conversation struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	Kind             string   `json:"kind"`
	MemberIDs        []string `json:"member_ids"`
	Avatar           string   `json:"avatar,omitempty"`
	Revision         int64    `json:"revision"`
	DiscussionPaused bool     `json:"discussion_paused"`
	ResearchPaused   bool     `json:"research_paused"`
	Guidance         string   `json:"guidance"`
	UpdatedAt        string   `json:"updated_at"`
	ArchivedAt       string   `json:"archived_at,omitempty"`
	LastMessage      string   `json:"last_message"`
	LastSeq          int64    `json:"last_seq"`
}

func (c Conversation) Archived() bool {
	return c.ArchivedAt != ""
}

type Message struct {
	// 同一次通话的原话有各自编号。来电记录只作为已经发生的交流，不触发文字回复。
	VoiceCall      int64      `json:"voice_call,omitempty"`
	VoiceTime      *voiceTime `json:"voice_time,omitempty"` // 只供聊天页展开转写
	voiceClean     string
	voiceRequest   string   // 挂断补发保留原委托，普通消息写入时读取工作当前的委托。
	workID         string   // Only set at delivery; never exposed as part of a chat message.
	inlineHTML     bool     // 随消息写入，读取时映射到该条消息分享的 HTML 上。
	Seq            int64    `json:"seq"`
	ID             string   `json:"id"`
	ConversationID string   `json:"conversation_id"`
	AuthorID       string   `json:"author_id"`
	Body           string   `json:"body"`
	ReplyTo        string   `json:"reply_to,omitempty"`
	Mentions       []string `json:"mentions"`
	Evidence       []string `json:"evidence"`
	Notify         bool     `json:"notify"`
	CreatedAt      string   `json:"created_at"`
	// 可选问题是聊天消息的一部分；问题关闭后正文仍留在原位置，不能变成弹窗或必答表单。
	Question       *Question      `json:"question,omitempty"`
	QuestionStatus string         `json:"question_status,omitempty"`
	Media          []ChatMedia    `json:"media,omitempty"`
	Images         []ChatImage    `json:"images,omitempty"`
	Card           *ChatCard      `json:"card,omitempty"`
	Whiteboards    []boardQuote   `json:"whiteboards,omitempty"`
	ArtifactQuote  *ArtifactQuote `json:"artifact_quote,omitempty"`
	imageData      [][]byte
	cardForViewer  *ChatCard
	// 仅从这条公开消息的真实工具引用派生；保存作品本身不等于向群里分享。
	Artifacts []Artifact        `json:"artifacts,omitempty"`
	Reactions []MessageReaction `json:"reactions,omitempty"`
	// 仅在超限请求的窗口副本里标出正文回读入口。聊天库仍保存原话。
	BodyReference string `json:"body_reference,omitempty"`
	// 真人点名的技能只随这次行动的消息副本交付。聊天原话、引用和历史读取不附正文。
	RequestedSkills []requestedSkill `json:"requested_skills,omitempty"`
}

type requestedSkill struct {
	Name    string `json:"name"`
	Content string `json:"content,omitempty"`
	Issue   string `json:"issue,omitempty"`
}

type Memory struct {
	ID             string `json:"id"`
	MemberID       string `json:"member_id"`
	ConversationID string `json:"conversation_id"`
	Body           string `json:"body"`
	UpdatedAt      string `json:"updated_at"`
	// 正文始终是这位成员的理解，不是共享的人物定论。少量元数据只负责
	// 找回适用经历、核对原始依据和防止旧写入覆盖新纠正，不给人格打分。
	Revision   int      `json:"revision"`
	SubjectIDs []string `json:"subject_ids,omitempty"`
	SourceIDs  []string `json:"source_ids,omitempty"`
}

// Work 是可以真正执行和恢复的工作，不代表兴趣的生命周期。
// chat/explore 是一次事件触发的交流机会；research 是已安排的后台行动。
type Work struct {
	voiceCall        int64            // 本轮答复的目的地。
	voiceRequest     string           // 这次交代的工作号，一次委托可以继续多项旧工作。
	Display          *ActivitySummary `json:"display,omitempty"` // 仅 HTTP 展示派生，不写入数据库或模型上下文。
	BudgetRequired   int64            `json:"-"`
	ParentID         string           `json:"parent_id,omitempty"`
	ContextSources   []workSourceRef  `json:"context_sources,omitempty"`
	OriginalSourceID string           `json:"original_source_id,omitempty"` // 改约后仍能定位最初那次交代。
	FirstSpeakers    []string         `json:"first_speakers,omitempty"`
	// 历史工作保留当时的委托者。
	AssignedBy     string `json:"assigned_by,omitempty"`
	Autonomous     bool   `json:"autonomous,omitempty"` // 工作来源。自主探索及其续接计入探索额度，不表示单人配额。
	RootID         string `json:"root_id,omitempty"`    // 同一事项的来源关联，不用它累计消息或行动配额。
	ID             string `json:"id"`
	ConversationID string `json:"conversation_id"`
	MemberID       string `json:"member_id"`
	Kind           string `json:"kind"`
	Instruction    string `json:"instruction"`
	Reason         string `json:"reason"`
	SourceID       string `json:"source_id"`
	Status         string `json:"status"`
	DueAt          int64  `json:"due_at"`
	Attempts       int    `json:"attempts"`
	Result         string `json:"result"`
	CreatedAt      string `json:"created_at"`
}

type ToolRun struct {
	CallID         string           `json:"-"` // 与原调用配对，角色回读时只使用记录号。
	Display        *ActivitySummary `json:"display,omitempty"`
	ID             string           `json:"id"`
	WorkID         string           `json:"work_id"`
	ConversationID string           `json:"conversation_id"`
	MemberID       string           `json:"member_id"`
	Name           string           `json:"name"`
	Arguments      json.RawMessage  `json:"arguments"`
	Result         string           `json:"result"`
	Status         string           `json:"status"`
	CreatedAt      string           `json:"created_at"`
	RereadAt       string           `json:"reread_at,omitempty"` // 仅当一次中断的读取实际重新执行时记录。
}

// Activity 是进程此刻真实执行的动作；Participation 是可回看的一次参与判断。
// 判断记录解释这次为何参与或安静，不把成员的性格固化成活跃度分数。
type Activity struct {
	Kind           string `json:"kind"`
	WorkID         string `json:"work_id,omitempty"`
	ConversationID string `json:"conversation_id"`
	MemberID       string `json:"member_id"`
	Label          string `json:"label"`
}
type Participation struct {
	WorkID    string `json:"work_id"`
	MemberID  string `json:"member_id"`
	Action    string `json:"action"`
	Reason    string `json:"reason"`
	Selected  bool   `json:"selected"`
	CreatedAt string `json:"created_at"`
}

type Artifact struct {
	// 同一版作品可以在不同消息中分别内嵌或显示卡片。原稿和成果列表不带此字段。
	Inline bool `json:"inline,omitempty"`
	// 每个版本保存自己的格式，避免修改 HTML 时悄悄变成 Markdown。
	Format         string `json:"format"`
	ID             string `json:"id"`
	ConversationID string `json:"conversation_id"`
	MemberID       string `json:"member_id"`
	Title          string `json:"title"`
	Content        string `json:"content"`
	Version        int    `json:"version"`
	SourceID       string `json:"source_id"`
	CreatedAt      string `json:"created_at"`
}

// 引用和用户自己写的话分别保存。Start 是该版渲染正文中的 DOM 文本偏移（UTF-16），
// 用于区分同一版本里重复出现的原句；只引用整篇作品时 Text 为空。
type ArtifactQuote struct {
	// 同一程序可开多局。空字符串明确指默认局，旧版引用和普通文稿没有这个字段。
	Instance *string `json:"instance,omitempty"`
	// 带编号的画面走同一条消息的图片附件，引用里只放可随正文回读的定位线索。
	Annotation *ArtifactAnnotation  `json:"annotation,omitempty"`
	ArtifactID string               `json:"artifact_id"`
	Version    int                  `json:"version"`
	Title      string               `json:"title"`
	Text       string               `json:"text,omitempty"`
	Start      int                  `json:"start,omitempty"`
	Source     *ArtifactQuoteSource `json:"source,omitempty"`
}

// Source 固定在引用的 Markdown 版本。offset 和 length 与 recall 一样按 Unicode 码点计数，
// old_text 和 occurrence 则可直接交给 save_artifact，避免把渲染文字当作原稿。
type ArtifactQuoteSource struct {
	Offset     int    `json:"offset"`
	Length     int    `json:"length"`
	OldText    string `json:"old_text"`
	Occurrence int    `json:"occurrence,omitempty"`
}

type ArtifactAnnotation struct {
	Width  int            `json:"width"`
	Height int            `json:"height"`
	Marks  []ArtifactMark `json:"marks"`
}

type ArtifactMark struct {
	Number   int        `json:"number"`
	Selector string     `json:"selector"`
	Label    string     `json:"label,omitempty"`
	Rect     [4]float64 `json:"rect_xywh"`
	Freehand bool       `json:"freehand,omitempty"`
}

var (
	ErrContextCapacity = errors.New("上下文需要整理后继续")
	ErrStale           = errors.New("用户已补充新消息，本次结果不再适用")
	ErrBudget          = errors.New("本周运行预算不足，未完工作已保留")
	ErrUnavailable     = errors.New("场景的模型服务尚未配置，请检查 config.yaml 中的供应商配置")
)

func now() string         { return time.Now().UTC().Format(time.RFC3339Nano) }
func asJSON(v any) string { b, _ := json.Marshal(v); return string(b) }
func clip(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "\n[内容截断]"
	}
	return s
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
