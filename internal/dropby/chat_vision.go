package dropby

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"strconv"

	"drop_by/internal/dropby/model"
	"drop_by/internal/observe"
)

// Keep binaries out of the working window. Hydrate images only when assembling a
// provider request: active incoming message blocks (both human and peer messages,
// plus quoted messages) and the latest human turn for in-flight tool loops.
func (s *Store) attachVision(ordered []ChatMessage) ([]ChatMessage, error) {
	if s == nil {
		return ordered, nil
	}
	ordered, err := s.attachBrowserImages(ordered)
	if err != nil {
		return nil, err
	}

	// 找到最后一个聊天消息块及其之前最近的 assistant 位置：
	// 该区间内的消息属于本轮新到达的交流（含真人发图和同伴发出的生成图）。
	lastBlock := -1
	for i := len(ordered) - 1; i >= 0; i-- {
		if _, msgs, ok := messageBlock(ordered[i]); ok && len(msgs) > 0 {
			lastBlock = i
			break
		}
	}
	prevAssistant := -1
	if lastBlock >= 0 {
		for i := lastBlock - 1; i >= 0; i-- {
			if ordered[i].Role == "assistant" {
				prevAssistant = i
				break
			}
		}
	}

	type targetBlock struct {
		index    int
		messages []Message
	}
	var targets []targetBlock
	hasUserInActive := false
	if lastBlock >= 0 {
		for i := prevAssistant + 1; i <= lastBlock; i++ {
			if _, msgs, ok := messageBlock(ordered[i]); ok && len(msgs) > 0 {
				targets = append(targets, targetBlock{index: i, messages: msgs})
				for _, m := range msgs {
					if m.AuthorID == "user" {
						hasUserInActive = true
					}
				}
			}
		}
	}
	// 若本轮最新块不含真人消息，仍保留最近一条真人消息及其引用的视觉挂载，保持原有工具循环兼容。
	if !hasUserInActive {
		for i := len(ordered) - 1; i >= 0; i-- {
			_, messages, ok := messageBlock(ordered[i])
			if !ok {
				continue
			}
			for j := len(messages) - 1; j >= 0; j-- {
				if messages[j].AuthorID == "user" {
					targets = append([]targetBlock{{index: i, messages: []Message{messages[j]}}}, targets...)
					goto hydrate
				}
			}
		}
	}

hydrate:
	if len(targets) == 0 {
		return ordered, nil
	}
	copied := false
	for _, target := range targets {
		images, err := s.hydrateMessagesVision(target.messages)
		if err != nil {
			return nil, err
		}
		if len(images) == 0 {
			continue
		}
		if !copied {
			ordered = append([]ChatMessage(nil), ordered...)
			copied = true
		}
		ordered[target.index].Images = append(append([]model.InputImage(nil), ordered[target.index].Images...), images...)
	}
	return ordered, nil
}

func (s *Store) hydrateMessagesVision(batch []Message) ([]model.InputImage, error) {
	seenMsg := make(map[string]bool, len(batch)*2)
	seenImg := make(map[string]bool)
	var sources []struct {
		msg    Message
		quoted bool
	}
	addMsg := func(m Message, quoted bool) {
		key := m.ID
		if key == "" {
			key = m.ConversationID + ":" + m.AuthorID + ":" + m.Body
		}
		if seenMsg[key] {
			return
		}
		seenMsg[key] = true
		sources = append(sources, struct {
			msg    Message
			quoted bool
		}{msg: m, quoted: quoted})
	}
	for _, m := range batch {
		addMsg(m, false)
		if m.ReplyTo != "" && m.ConversationID != "" {
			quoted, err := scanChatMessage(s.db.QueryRow(`SELECT `+chatMessageColumns+` FROM messages m LEFT JOIN message_questions q ON q.message_id=m.id WHERE m.conversation_id=? AND m.id=?`, m.ConversationID, m.ReplyTo))
			if err != nil && err != sql.ErrNoRows {
				return nil, err
			}
			if err == nil {
				addMsg(quoted, true)
			}
		}
	}

	var images []model.InputImage
	for _, src := range sources {
		msg := src.msg
		if len(msg.Images) > 0 {
			data, err := s.chatImageData(msg)
			if err != nil {
				return nil, err
			}
			for i, im := range msg.Images {
				url := chatImageURL(msg.ID, i)
				if seenImg[url] {
					continue
				}
				seenImg[url] = true
				// 引用和旧窗口的正文可能没有附件地址。补在图片标签上，不改写历史。
				label := fmt.Sprintf("消息 %s 的图片 %d：%s", msg.ID, i+1, im.Name)
				// 标注图在附件首位。显式回复标注消息时，原消息可能已经离开当前窗口。
				if q := msg.ArtifactQuote; i == 0 && q != nil && q.Annotation != nil {
					if src.quoted {
						label += " " + asJSON(q)
					} else {
						label += fmt.Sprintf("（作品 %s 第 %d 版的网页标注）", q.ArtifactID, q.Version)
					}
				}
				if src.quoted || im.URL == "" {
					label += " " + url
				}
				images = append(images, model.InputImage{Label: label, MIME: im.MIME, Data: data[i]})
			}
		}
		// 识别消息正文中嵌入的站内生成图，让同伴和回复者真实看见成员发出的图。
		for _, ref := range extractGeneratedImageRefs(msg.Body) {
			if seenImg[ref.URL] {
				continue
			}
			im, err := s.loadGeneratedImageForMessage(context.Background(), msg.ConversationID, msg.AuthorID, ref.RunID, ref.Position)
			if err == sql.ErrNoRows {
				continue
			}
			if err != nil {
				return nil, err
			}
			seenImg[ref.URL] = true
			label := fmt.Sprintf("消息 %s 中的生成图片：%s（%d×%d）", msg.ID, ref.URL, im.Width, im.Height)
			images = append(images, model.InputImage{Label: label, MIME: im.MIME, Data: im.Data})
		}
		// 若成员在正文里直接引用了同群的聊天上传图链接，同样按当前房间校验后挂载。
		for _, m := range chatImagePathRE.FindAllStringSubmatch(msg.Body, -1) {
			refMsgID := m[1]
			if refMsgID == "" {
				refMsgID = m[2]
			}
			pos, err := strconv.Atoi(m[3])
			if err != nil || pos < 0 || msg.ConversationID == "" {
				continue
			}
			url := chatImageURL(refMsgID, pos)
			if seenImg[url] {
				continue
			}
			var name, mimeType string
			var data []byte
			err = s.db.QueryRow(`SELECT i.name,i.mime,i.data FROM message_images i
				JOIN messages m ON m.id=i.message_id
				WHERE m.conversation_id=? AND i.message_id=? AND i.position=?`,
				msg.ConversationID, refMsgID, pos).Scan(&name, &mimeType, &data)
			if err == sql.ErrNoRows {
				continue
			}
			if err != nil {
				return nil, err
			}
			seenImg[url] = true
			label := fmt.Sprintf("消息 %s 引用的图片：%s %s", msg.ID, name, url)
			images = append(images, model.InputImage{Label: label, MIME: mimeType, Data: data})
		}
	}
	return images, nil
}

func modelTraceInput(raw []byte) string { return observe.ModelTraceInput(raw) }

func visionInputCount(raw []byte) int {
	return bytes.Count(raw, []byte(`"type":"input_image"`)) + bytes.Count(raw, []byte(`"inlineData":{"data":`))
}
func hasVisionInput(raw []byte) bool { return visionInputCount(raw) > 0 }
