package dropby

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"drop_by/internal/dropby/tools"
)

type ChatCard struct {
	Kind    string      `json:"kind"`
	Options []string    `json:"options,omitempty"`
	Reveal  string      `json:"reveal,omitempty"`
	Entries []CardEntry `json:"entries,omitempty"`
}
type CardEntry struct {
	ActorID string `json:"actor_id"`
	Option  *int   `json:"option,omitempty"`
	Text    string `json:"text,omitempty"`
}

var errVoteLocked = errors.New("这张卡已经投过票，提交后不能改选")

// chat_card 也能只查看旧卡；恢复这种读取时，结果反映此刻的投票或接龙。
func viewingCard(name, raw string) bool {
	var args cardArgs
	return name == "chat_card" && json.Unmarshal([]byte(raw), &args) == nil && args.MessageID != "" && args.Option == nil && args.Entry == ""
}

type cardArgs struct {
	Kind      string   `json:"kind"`
	Text      string   `json:"text"`
	Options   []string `json:"options"`
	Reveal    string   `json:"reveal"`
	MessageID string   `json:"message_id"`
	Option    *int     `json:"option"`
	Entry     string   `json:"entry"`
}

func chatCardDefinition() ToolDefinition {
	return tools.Define("chat_card", "在聊天中发起投票、接龙，或发布点击后揭晓的内容。普通闲聊不用发卡。要参与已有卡，填写 message_id 和自己的 option（从 0 开始）或 entry。要了解当前接龙或自己投票后的结果，可只填 message_id。", map[string]any{
		"kind": map[string]any{"type": "string", "enum": []string{"poll", "chain", "reveal"}},
		"text": tools.Text("新卡片的简短问题、邀请或描述"), "options": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		"reveal":     tools.Text("揭晓卡点开后显示的内容；投票可选填，投完才显示。支持 Markdown"),
		"message_id": tools.Text("已发布卡片的消息 ID；新建时省略"),
		"option":     map[string]any{"type": "integer", "minimum": 0, "description": "提交自己的最终选项，每人一票"},
		"entry":      tools.Text("自己想补充的一项接龙内容"),
	})
}

func (t *Toolbox) chatCard(ctx context.Context, c Conversation, m Member, w Work, id string, args cardArgs) (any, error) {
	sourceRoom := c.ID
	if c.ID == "" {
		var err error
		c, err = t.Store.CreateConversation(m.Name, "direct", []string{m.ID}, t.Config.ExploreInterval)
		if err != nil {
			return nil, err
		}
	}
	if args.MessageID != "" {
		card, err := t.Store.applyCardEntry(c.ID, args.MessageID, m.ID, args)
		if err == nil && (args.Option != nil || args.Entry != "") {
			t.Hub.Publish(c.ID)
		}
		return card, err
	}
	text := strings.TrimSpace(args.Text)
	card, err := newChatCard(args.Kind, text, args.Options, args.Reveal)
	if err != nil {
		return nil, err
	}
	msg := Message{ID: id, ConversationID: c.ID, AuthorID: m.ID, Body: text, Card: card, CreatedAt: now(), workID: w.ID}
	var exists bool
	err = t.Store.Guard(c.ID, c.Revision, func(tx *sql.Tx) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		// 旧版中断的调用可能撞上普通消息。只有这次工作、成员和卡片都匹配才算已发布；
		// 不相干的占号会使插入失败，不能把旧消息当作这次的新卡返回。
		var err error
		exists, err = cardWasPublished(tx, id, w.ID, m.ID, c.ID, card.Kind)
		if err != nil || exists {
			return err
		}
		if c.DiscussionPaused {
			return ErrStale
		}
		if err := publishMessage(tx, msg); err != nil {
			return err
		}
		return t.Store.wakeConversation(tx, msg, w)
	})
	if err == nil {
		// 只有发布卡片会产生聊天消息；参与、查看和更新接龙不增加投递数。
		noteSentMessage(ctx, m.ID, sourceRoom, c.ID, id, exists)
		t.Hub.Publish(c.ID)
	}
	return map[string]string{"message_id": id, "kind": card.Kind}, err
}

func cardWasPublished(db interface{ QueryRow(string, ...any) *sql.Row }, id, work, member, room, kind string) (bool, error) {
	var published bool
	err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM messages m JOIN message_cards c ON c.message_id=m.id
		WHERE m.id=? AND m.work_id=? AND m.author_id=? AND (?='' OR m.conversation_id=?) AND json_extract(c.card,'$.kind')=?)`,
		id, work, member, room, room, kind).Scan(&published)
	return published, err
}

// 角色工具和真人输入栏创建同一种消息，题目、选项与揭晓内容沿用同一套规则。
func newChatCard(kind, text string, options []string, reveal string) (*ChatCard, error) {
	card := &ChatCard{Kind: kind}
	if text == "" {
		return nil, fmt.Errorf("卡片缺少题目或说明")
	}
	switch card.Kind {
	case "poll":
		if err := validateQuestion(Question{Text: text, Options: options}, 2); err != nil {
			return nil, err
		}
		card.Options = options
		card.Reveal = strings.TrimSpace(reveal)
	case "chain":
	case "reveal":
		card.Reveal = strings.TrimSpace(reveal)
		if card.Reveal == "" {
			return nil, fmt.Errorf("还没有可揭晓的内容")
		}
	default:
		return nil, fmt.Errorf("请选择投票、接龙或揭晓")
	}
	return card, nil
}

func insertChatCard(tx *sql.Tx, m Message) error {
	if m.Card == nil {
		return nil
	}
	_, err := tx.Exec(`INSERT INTO message_cards(message_id,card) VALUES(?,?)`, m.ID, asJSON(m.Card))
	return err
}

func (s *Store) applyCardEntry(room, id, actor string, args cardArgs) (ChatCard, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return ChatCard{}, err
	}
	defer tx.Rollback()
	var raw string
	var card ChatCard
	err = tx.QueryRow(`SELECT c.card FROM message_cards c JOIN messages m ON m.id=c.message_id
	 WHERE m.conversation_id=? AND m.id=? AND (?='user' OR EXISTS(SELECT 1 FROM participants WHERE conversation_id=m.conversation_id AND member_id=?))`, room, id, actor, actor).Scan(&raw)
	if err != nil {
		return card, err
	}
	if err = json.Unmarshal([]byte(raw), &card); err != nil {
		return card, err
	}
	entry := CardEntry{ActorID: actor, Option: args.Option, Text: strings.TrimSpace(args.Entry)}
	if args.Option != nil || args.Entry != "" {
		switch card.Kind {
		case "poll":
			if entry.Option == nil || *entry.Option < 0 || *entry.Option >= len(card.Options) || entry.Text != "" {
				return card, fmt.Errorf("请选择卡片上已有的选项")
			}
		case "chain":
			if entry.Text == "" || entry.Option != nil {
				return card, fmt.Errorf("请写下你想补充的一项")
			}
		default:
			return card, fmt.Errorf("这张卡片不接收提交")
		}
		replaced := false
		for i, old := range card.Entries {
			if old.ActorID == actor {
				if card.Kind == "poll" {
					// 网络重送同一票可取回已提交的结果，另选一项不能覆盖旧票。
					if old.Option == nil || *old.Option != *entry.Option {
						return ChatCard{}, errVoteLocked
					}
					return card.visibleTo(actor), tx.Commit()
				}
				card.Entries[i] = entry
				replaced = true
				break
			}
		}
		if !replaced {
			card.Entries = append(card.Entries, entry)
		}
		if _, err = tx.Exec(`UPDATE message_cards SET card=? WHERE message_id=?`, asJSON(card), id); err != nil {
			return card, err
		}
	}
	return card.visibleTo(actor), tx.Commit()
}

// Poll votes are revealed to an actor only after that actor has voted.
func (card ChatCard) visibleTo(actor string) ChatCard {
	if card.Kind == "poll" {
		for _, entry := range card.Entries {
			if entry.ActorID == actor {
				return card
			}
		}
		card.Entries = nil
		card.Reveal = ""
	}
	return card
}

func (a *API) cardEntry(w http.ResponseWriter, r *http.Request) {
	var args cardArgs
	if !readBody(w, r, &args) {
		return
	}
	if args.Entry == "" && args.Option == nil {
		respond(w, 400, map[string]string{"error": "请先选择或填写内容"})
		return
	}
	card, err := a.engine.Store.applyCardEntry(r.PathValue("id"), r.PathValue("message"), "user", args)
	if err != nil {
		if errors.Is(err, errVoteLocked) {
			respond(w, http.StatusConflict, map[string]string{"error": err.Error()})
		} else if err == sql.ErrNoRows {
			respond(w, 404, map[string]string{"error": "找不到这张卡"})
		} else {
			respond(w, 400, map[string]string{"error": err.Error()})
		}
		return
	}
	a.engine.Hub.Publish(r.PathValue("id"))
	respond(w, 200, card)
}

// Chat history carries the question, not spoilers. The browser gets results for the person who voted.
func restoreVotedCards(messages []Message, actor string) {
	for i, msg := range messages {
		if msg.cardForViewer == nil {
			continue
		}
		visible := msg.cardForViewer.visibleTo(actor)
		messages[i].Card = &visible
	}
}

func (s *Store) visibleCards(room string, from, before int64) (map[string]ChatCard, error) {
	rows, err := s.db.Query(`SELECT m.id,c.card FROM messages m JOIN message_cards c ON c.message_id=m.id
		WHERE m.conversation_id=? AND m.seq>=? AND m.seq<?`, room, from, before)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cards := map[string]ChatCard{}
	for rows.Next() {
		var id, raw string
		var card ChatCard
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &card); err != nil {
			return nil, err
		}
		cards[id] = card.visibleTo("user")
	}
	return cards, rows.Err()
}
