package dropby

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"

	"drop_by/internal/dropby/model"
)

// Keep binaries out of the working window. Only hydrate the latest human turn
// and its quoted message at the point where a provider request is assembled.
func (s *Store) attachVision(ordered []ChatMessage) ([]ChatMessage, error) {
	if s == nil {
		return ordered, nil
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
			images = append(images, model.InputImage{Label: fmt.Sprintf("消息 %s 的图片 %d：%s", msg.ID, i+1, im.Name), MIME: im.MIME, Data: data[i]})
		}
	}
	if len(images) == 0 {
		return ordered, nil
	}
	out := append([]ChatMessage(nil), ordered...)
	out[index].Images = images
	return out, nil
}

func modelTraceInput(raw []byte) string {
	if !hasVisionInput(raw) {
		return string(raw)
	} // The original image is available on its message, not as megabytes of encoded text in the trace.
	var body map[string]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil {
		return string(raw)
	}
	var modified bool
	for _, key := range []string{"input", "contents"} {
		var items []map[string]json.RawMessage
		if json.Unmarshal(body[key], &items) != nil {
			continue
		}
		field := "content"
		if key == "contents" {
			field = "parts"
		}
		var changed bool
		for _, item := range items {
			var parts []map[string]json.RawMessage
			if json.Unmarshal(item[field], &parts) != nil {
				continue
			}
			var itemChanged bool
			for _, part := range parts {
				if string(part["type"]) == `"input_image"` {
					if len(part["image_url"]) > 16 && string(part["image_url"][:11]) == `"data:image` {
						part["image_url"] = json.RawMessage(`"[图片附件，原图见聊天消息]"`)
						itemChanged = true
					}
				}
				if b, ok := part["inlineData"]; ok {
					var info map[string]json.RawMessage
					if json.Unmarshal(b, &info) == nil && info["data"] != nil {
						info["data"] = json.RawMessage(`"[图片附件，原图见聊天消息]"`)
						part["inlineData"], _ = json.Marshal(info)
						itemChanged = true
					}
				}
			}
			if itemChanged {
				item[field], _ = json.Marshal(parts)
				changed = true
			}
		}
		if changed {
			body[key], _ = json.Marshal(items)
			modified = true
		}
	}
	if !modified {
		return string(raw)
	}
	out, _ := json.Marshal(body)
	return string(out)
}

func visionInputCount(raw []byte) int {
	return bytes.Count(raw, []byte(`"type":"input_image"`)) + bytes.Count(raw, []byte(`"inlineData":{"data":`))
}
func hasVisionInput(raw []byte) bool { return visionInputCount(raw) > 0 }
