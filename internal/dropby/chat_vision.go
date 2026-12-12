package dropby

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"

	"drop_by/internal/dropby/model"
	"drop_by/internal/observe"
)

// Keep binaries out of the working window. Only hydrate the latest human turn
// and its quoted message at the point where a provider request is assembled.
func (s *Store) attachVision(ordered []ChatMessage) ([]ChatMessage, error) {
	if s == nil {
		return ordered, nil
	}
	ordered, err := s.attachBrowserImages(ordered)
	if err != nil {
		return nil, err
	}
	index := -1
	var source Message
	for i := len(ordered) - 1; i >= 0 && index < 0; i-- {
		_, messages, _ := messageBlock(ordered[i])
		if len(messages) == 0 && ordered[i].Role == "user" && ordered[i].PendingDelivery {
			var decision struct {
				NewMessages []Message `json:"new_messages"`
			}
			if json.Unmarshal([]byte(ordered[i].Content), &decision) == nil {
				messages = decision.NewMessages
			}
		}
		for j := len(messages) - 1; j >= 0; j-- {
			if messages[j].AuthorID == "user" {
				source, index = messages[j], i
				break
			}
		}
	}
	if index < 0 {
		return ordered, nil
	}
	sources := []Message{source}
	if source.ReplyTo != "" {
		quoted, err := scanChatMessage(s.db.QueryRow(`SELECT `+chatMessageColumns+` FROM messages m LEFT JOIN message_questions q ON q.message_id=m.id WHERE m.conversation_id=? AND m.id=?`, source.ConversationID, source.ReplyTo))
		if err != nil && err != sql.ErrNoRows {
			return nil, err
		}
		if err == nil {
			sources = append(sources, quoted)
		}
	}
	var images []model.InputImage
	for _, msg := range sources {
		if len(msg.Images) == 0 {
			continue
		}
		data, err := s.chatImageData(msg)
		if err != nil {
			return nil, err
		}
		for i, im := range msg.Images {
			// 引用和旧窗口的正文可能没有附件地址。补在图片标签上，不改写历史。
			label := fmt.Sprintf("消息 %s 的图片 %d：%s", msg.ID, i+1, im.Name)
			// 标注图在附件首位。显式回复标注消息时，原消息可能已经离开当前窗口。
			if q := msg.ArtifactQuote; i == 0 && q != nil && q.Annotation != nil {
				if msg.ID != source.ID {
					label += " " + asJSON(q)
				} else {
					label += fmt.Sprintf("（作品 %s 第 %d 版的网页标注）", q.ArtifactID, q.Version)
				}
			}
			if msg.ID != source.ID || im.URL == "" {
				label += " " + chatImageURL(msg.ID, i)
			}
			images = append(images, model.InputImage{Label: label, MIME: im.MIME, Data: data[i]})
		}
	}
	if len(images) == 0 {
		return ordered, nil
	}
	out := append([]ChatMessage(nil), ordered...)
	out[index].Images = images
	return out, nil
}

func modelTraceInput(raw []byte) string { return observe.ModelTraceInput(raw) }

func visionInputCount(raw []byte) int {
	return bytes.Count(raw, []byte(`"type":"input_image"`)) + bytes.Count(raw, []byte(`"inlineData":{"data":`))
}
func hasVisionInput(raw []byte) bool { return visionInputCount(raw) > 0 }
