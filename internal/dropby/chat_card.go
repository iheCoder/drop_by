package dropby

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"drop_by/internal/dropby/tools/chat"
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

type cardArgs = chat.CardArgs

func (t *Toolbox) chatCard(ctx context.Context, c Conversation, m Member, w Work, id string, args cardArgs) (any, error) {
	if args.MessageID != "" {
		room, err := t.resolveDeliveryRoom(c, m, "", false)
		if err != nil {
			return nil, err
		}
		card, err := t.Store.applyCardEntry(room.ID, args.MessageID, m.ID, args)
		if err == nil && (args.Option != nil || args.Entry != "") && t.Hub != nil {
			t.Hub.Publish(room.ID)
		}
		return card, err
	}
	targetRoom := ""
	if args.Kind == "question" {
		targetRoom = args.ConversationID
	}
	destination, err := t.resolveDeliveryRoom(c, m, targetRoom, false)
	if err != nil {
		return nil, err
	}
	msg := Message{ID: id, ConversationID: destination.ID, AuthorID: m.ID, CreatedAt: now(), workID: w.ID}
	if args.Kind == "question" {
		if destination.DiscussionPaused {
			return nil, fmt.Errorf("目标聊天已暂停发言")
		}
		if err := validateQuestion(Question{Text: args.Text, Options: args.Options}, 2); err != nil {
			return nil, err
		}
		msg.Body = args.Text
		msg.Question = &Question{Text: args.Text, Options: args.Options}
	} else {
		text := strings.TrimSpace(args.Text)
		card, err := newChatCard(args.Kind, text, args.Options, args.Reveal)
		if err != nil {
			return nil, err
		}
		msg.Body = text
		msg.Card = card
	}
	plan := deliveryPlan{
		source:      c,
		destination: destination,
		member:      m,
		work:        w,
		wake:        true,
	}
	err = t.deliver(ctx, plan, func(tx *sql.Tx, emit func(Message) error, reuse func(string)) error {
		// 旧版中断的调用可能撞上普通消息。只有这次工作、成员和卡片类型都匹配才算已发布；
		// 不相干的占号会使插入失败，不能把旧消息当作这次的新卡返回。
		published, err := cardWasPublished(tx, id, w.ID, m.ID, destination.ID, args.Kind)
		if err != nil {
			return err
		}
		if published {
			reuse(id)
			return nil
		}
		if args.Kind != "question" && destination.DiscussionPaused {
			return ErrStale
		}
		return emit(msg)
	})
	if err != nil {
		return nil, err
	}
	if args.Kind == "question" {
		return msg, nil
	}
	return map[string]string{"message_id": id, "kind": args.Kind}, nil
}

func cardWasPublished(db interface{ QueryRow(string, ...any) *sql.Row }, id, work, member, room, kind string) (bool, error) {
	var published bool
	if kind == "question" {
		err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM messages m JOIN message_questions q ON q.message_id=m.id
			WHERE m.id=? AND m.work_id=? AND m.author_id=? AND (?='' OR m.conversation_id=?))`,
			id, work, member, room, room).Scan(&published)
		return published, err
	}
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
