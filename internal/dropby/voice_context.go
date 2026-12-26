package dropby

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/tiktoken-go/tokenizer/codec"
)

// GPT-Live 的启动历史与系统指令分开计数。只从私聊取实际说过的话，
// 不把工作窗口里的工具协议和回执当成对话，也不改变文字聊天的已读位置。
// https://developers.openai.com/api/docs/guides/live-conversations
const (
	liveHistoryTokens   = 8192
	liveHistoryMessages = 128
	liveAppendTokens    = 500
)

type liveText struct {
	Type string `json:"type"`
	Text string `json:"text"`
}
type liveMessage struct {
	Type    string     `json:"type"`
	Role    string     `json:"role"`
	Content []liveText `json:"content"`
}

func voiceMessage(role, body string) liveMessage {
	kind := "input_text"
	if role == "assistant" {
		kind = "output_text"
	}
	return liveMessage{"message", role, []liveText{{kind, body}}}
}

func (s *Store) voiceHistory(room string, m Member) ([]liveMessage, error) {
	if err := s.syncRoomVoice(room, ""); err != nil {
		return nil, err
	}
	focus, err := s.personalActivity(m.ID)
	if err != nil {
		return nil, err
	}
	window, err := s.loadWorkingContext(room, m.ID)
	if err != nil {
		return nil, err
	}
	start, err := s.contextStart(room, m.ID)
	if err != nil {
		return nil, err
	}

	// 本人主动整理过时，尊重已保留的原话和便笺。将旧窗口里确认发送的消息也
	// 算进去，但始终以本私聊的数据库原件为准，不能靠工具参数推测成功发言。
	var note string
	var kept []string
	after := max(int64(0), start-1)
	for _, item := range window.Messages {
		if raw, ok := strings.CutPrefix(item.Content, organizedContextPrefix); ok && item.Role == "user" {
			var organized struct {
				Note string `json:"note"`
			}
			if json.Unmarshal([]byte(raw), &organized) == nil {
				note = organized.Note
				after = window.Seen
				for id := range contextMessages(window.Messages) {
					kept = append(kept, id)
				}
				break
			}
		}
	}
	rows, err := s.db.Query(`SELECT m.author_id,coalesce(v.clean,m.body) FROM messages m
 LEFT JOIN voice_turns v ON v.message_id=m.id
 WHERE m.conversation_id=? AND m.author_id IN ('user',?) AND m.body<>''
 AND (m.seq>? OR m.id IN (SELECT value FROM json_each(?))) ORDER BY rtrim(m.created_at,'Z') DESC,m.seq DESC LIMIT ?`, room, m.ID, after, asJSON(kept), liveHistoryMessages)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	enc := codec.NewO200kBase()
	remaining := liveHistoryTokens
	var history, preface []liveMessage
	add := func(dst *[]liveMessage, role, text string) bool {
		if len(history)+len(preface) >= liveHistoryMessages || strings.TrimSpace(text) == "" {
			return false
		}
		n, err := enc.Count(text)
		// 给每条消息的角色和内容封装留余量；不切半句，不用付费请求试探窗口。
		if err != nil || n+8 > remaining {
			return false
		}
		remaining -= n + 8
		*dst = append(*dst, voiceMessage(role, text))
		return true
	}
	// 刚聊到的最后一句优先。便笺和关注作为有出处的背景，避免升格成长期人格。
	var background []string
	if focus.Body != "" {
		background = append(background, "你最近关注的事："+focus.Body)
	}
	if note != "" {
		background = append(background, "你为这段交流留下的便笺："+note)
	}
	addBackground := func() {
		for _, text := range background {
			add(&preface, "developer", text)
		}
	}
	for rows.Next() {
		var speaker, body string
		if err = rows.Scan(&speaker, &body); err != nil {
			return nil, err
		}
		role := "user"
		if speaker == m.ID {
			role = "assistant"
		}
		if add(&history, role, body) && len(history) == 1 {
			addBackground()
		}
		if len(preface)+len(history) >= liveHistoryMessages {
			break
		}
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(history) == 0 {
		addBackground()
	}
	slices.Reverse(history)
	return append(preface, history...), nil
}
