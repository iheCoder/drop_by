package model

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrInputTooLarge 表示生成服务明确拒绝了请求的输入容量。
var ErrInputTooLarge = errors.New("供应商输入容量超限")

type InputImage struct {
	Label, MIME string
	Data        []byte
}

type ChatMessage struct {
	Images          []InputImage      `json:"-"`
	ResponseItems   []json.RawMessage `json:"response_items,omitempty"` // 原生项目仅由相容的模型接入复用。
	ToolChange      *ToolChange       `json:"tool_change,omitempty"`    // 本地记录声明发生的位置，不作为聊天正文发送。
	LoadedTools     []string          `json:"loaded_tools,omitempty"`   // 已发现工具的索引；重建窗口时只恢复实际展开过的能力。
	NativeSource    string            `json:"native_source,omitempty"`
	OutputTokens    int               `json:"output_tokens,omitempty"` // 服务商报告的输出量；加密推理不能按 Base64 字节当作输入 token。
	Role            string            `json:"role"`
	Content         string            `json:"content"`
	ToolCalls       []ToolCall        `json:"tool_calls,omitempty"`
	ToolCallID      string            `json:"tool_call_id,omitempty"`
	PendingDelivery bool              `json:"pending_delivery,omitempty"` // 已进入断点、尚未交给正常生成的原话或工具回执。
	VisionRetired   bool              `json:"vision_retired,omitempty"`   // 已在先前完成的行动中看过，不再自动重复挂载图片像素。
}

// 声明在模型输入里有确定的位置，但本身并不是一段新的聊天或一次工具执行。
func (m ChatMessage) IsToolDeclaration() bool {
	return m.ToolChange != nil || (m.Role == "developer" && len(m.LoadedTools) > 0)
}

type ToolCall struct {
	// 供应商省略可选 ID 时，ID 仅用于本地执行与断点恢复；原生回执应省略它。
	// 老记录没有此标记，继续原样回传其已有的供应商 ID。
	LocalIDOnly bool `json:"local_id_only,omitempty"`
	// 原生搜索请求仍可调用本地 web 读页。续接时不能把旧的 query 误送给第二个模型。
	NativeWebSearch bool   `json:"native_web_search,omitempty"`
	ID              string `json:"id"`
	Type            string `json:"type"`
	Function        struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// 回执和持久化断点都按调用 ID 配对。允许省略原生 ID 的供应商会在适配器内
// 分配本地 ID；到了执行阶段，每次调用都必须能在这一批里唯一标识。
func ValidateToolCallIDs(calls []ToolCall) error {
	seen := make(map[string]bool, len(calls))
	for _, call := range calls {
		if strings.TrimSpace(call.ID) == "" {
			return fmt.Errorf("工具 %s 缺少调用 ID，无法配对执行结果", call.Function.Name)
		}
		if seen[call.ID] {
			return fmt.Errorf("同一响应内工具调用 ID %q 重复，无法配对执行结果", call.ID)
		}
		seen[call.ID] = true
	}
	return nil
}

type ToolDefinition struct {
	Type     string       `json:"type"`
	Function ToolFunction `json:"function"`
	// 支持原生发现的接入点只先展示分组简介，其他接入点用本地目录按需展开。
	Discovery *ToolGroup `json:"-"`
}
type ToolGroup struct{ Name, Description string }

// 第一次记录可直接调用的函数，此后只记录增改和撤回。随现有窗口、断点一起保存，
// 因而重试时能把原生追加放回同一位置，也不必每次在库里保存一份完整目录。
type ToolChange struct {
	Initial bool           `json:"initial,omitempty"`
	Added   []DeclaredTool `json:"added,omitempty"`
	Removed []string       `json:"removed,omitempty"`
	// 待发现目录只存有变化的版本摘要。空值表示已撤回，未展开的参数不会借此进入模型输入。
	Deferred map[string]string `json:"deferred,omitempty"`
}

type DeclaredTool struct {
	Name       string          `json:"name"`
	Definition json.RawMessage `json:"definition"` // 此次实际声明的快照，后续修改参数不会改写旧版。
}
type ToolFunction struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Parameters  any    `json:"parameters"`
}

type Result struct {
	ID               string
	Message          ChatMessage
	HasUsage         bool // 供应商给出完整且可信的用量，显式零也有意义。
	Usage            Tokens
	CostMicros       int64 // 按供应商模型费率估算，账本可直接结算。
	CostError        error // 用量有矛盾时保留预留，同时保留响应原文。
	DecodeError      error // 已收到完整响应，但本地无法解析。仍需结算本次用量。
	Incomplete       bool
	IncompleteReason string          // 供应商给出的未完成原因，例如输出上限或过滤。空串表示没有说明。
	CacheDiagnostic  json.RawMessage // 诊断详情只由所属的适配器解释。
	Raw              string          // 供应商原文，只给观测，不进入成员上下文。
}

// IncompleteError 保留供应商的未完成原因。没有原因时仍是原来的那一句，避免把空括号写进行动记录。
func IncompleteError(reason string) error {
	reason = strings.TrimSpace(reason)
	switch reason {
	case "MAX_TOKENS", "max_output_tokens":
		return fmt.Errorf("模型达到输出上限（%s）", reason)
	case "SAFETY", "content_filter":
		return fmt.Errorf("模型服务因内容过滤停止生成（%s）", reason)
	case "":
		return errors.New("模型本次未完成输出")
	}
	return fmt.Errorf("模型本次未完成输出（%s）", reason)
}

type Tokens struct {
	VoiceSeconds int64 `json:"voice_seconds,omitempty"` // 实时语音按最终回执秒数结算。
	// 生成中已执行的托管网页搜索，随同一张结算回执持久化。
	WebSearchCalls int `json:"web_search_calls,omitempty"`
	InputTokens    int `json:"input_tokens"`
	OutputTokens   int `json:"output_tokens"`
	InputDetails   struct {
		CachedTokens     int `json:"cached_tokens"`
		CacheWriteTokens int `json:"cache_write_tokens"`
	} `json:"input_tokens_details"`
	OutputDetails struct {
		ReasoningTokens *int `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
}

// Update 携带应用已经序列化的原话。供应商不需要了解聊天消息的存储结构。
type Update struct {
	ID   string
	Data json.RawMessage
}

func (u Update) MarshalJSON() ([]byte, error) { return u.Data, nil }

type SteeringInput struct {
	// 中途新增的附件正文无法在已发出的请求里重新压缩。追加时按本轮余量预估，
	// 放不下的消息留到常规窗口，由完整容量检查处理。
	RemainingInput *int
	Events         <-chan string
	Room           string
	Read           func() ([]Update, error)
	Applied        map[string]bool
}

type SteeringCall interface {
	Sending() error
	Start(body, parent string)
	Complete(Result, error) error
	Release() error
	Close()
}

type SteeringHooks struct {
	Reserve         func(inputTokens int) (SteeringCall, error)
	BeginConnection func(context.Context, int) (context.Context, func(error))
	SendUpdate      func(body string, err error) string
	FinishUpdate    func(id, status, detail string)
}

// OutputSchema 描述调用方实际消费的 JSON。各接入点将同一份定义装入各自的原生字段。
type OutputSchema struct {
	Name   string
	Schema json.RawMessage
}

type Session interface {
	Build(messages []ChatMessage, boundary int, tools []ToolDefinition, jsonOutput bool, schema *OutputSchema) ([]byte, error)
	Estimate([]ChatMessage, func([]ChatMessage) ([]byte, error)) (int, error)
	Generate(context.Context, []byte) (Result, error)
}

type InputCounter interface {
	CountBody([]byte) ([]byte, error)
	Count(context.Context, []byte) (int, string, error)
}

type CompactionSession interface {
	CompactBody([]byte) ([]byte, error)
	Compact(context.Context, []byte) (Result, error)
}

type ToolHistorySession interface {
	PrepareToolHistory([]ChatMessage, []ToolDefinition) ([]ChatMessage, error)
}

// 插话和长缓存取决于接入点。只有支持这些能力的会话才实现相应的接口。
type SteeringSession interface {
	Steer(context.Context, []byte, int, *SteeringInput, *[]ChatMessage, SteeringHooks) (Result, error)
}

type CacheSession interface {
	BeginCache(state any, workID string, at time.Time)
	FinishCache(Result) (state any, observation CacheObservation)
}

type CacheObservation struct {
	Message string
	Fields  []any
}
