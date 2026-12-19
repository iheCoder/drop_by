package dropby

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"unicode/utf8"

	"drop_by/internal/dropby/model"
	"drop_by/internal/dropby/upstream"
)

const pagedReviewPrompt = userMemoryReviewPrompt + `
目录有下一页时可用 {"read_index_offset":下一页位置,"page_note":"待核对的条目与问题"} 翻页。`

const memoryNotePrompt = "\nsource_note 是同一轮整理的分段阅读笔记，需要核对原话时可用 recall。"

const memoryReadingPrompt = `你在分段读同一次后台整理的材料。结合本段修订阅读笔记，保留与用户有关的原意、归属、时态、相关编号和必要的精确引文。后文可能纠正前文。返回 JSON {"note":"简短的累计笔记"}，没有线索可留空。`

type userMemoryIndexPage struct {
	Offset  int  `json:"offset"`
	Next    int  `json:"next_offset"`
	Total   int  `json:"total"`
	HasMore bool `json:"has_more"`
}

// 笔记只活在本轮整理中。每次写入后更新档案版本，消息进度留到本轮结束时确认。
type userMemoryReviewWindow struct {
	engine               *Engine
	epoch                int64
	notes                []storedMemoryCorrection
	paged                bool
	offset, pageSize     int
	pageNote, sourceNote string
	folded               bool
}

func memoryCapacity(err error) bool {
	var response *upstream.Failure
	return errors.Is(err, ErrContextCapacity) || errors.Is(err, model.ErrInputTooLarge) ||
		(errors.As(err, &response) && (response.Status == http.StatusRequestEntityTooLarge ||
			response.Status == http.StatusBadRequest && response.Code == "context_length_exceeded"))
}

func memoryReviewRequest(ctx context.Context, m Model, prompt string, input any) (ChatMessage, error) {
	return m.Complete(ctx, []ChatMessage{{Role: "system", Content: prompt},
		{Role: "user", Content: asJSON(input), PendingDelivery: true}}, nil, true)
}

func (w *userMemoryReviewWindow) complete(ctx context.Context, m Model, in userMemoryReviewInput) (ChatMessage, error) {
	if !w.paged {
		reply, err := w.request(ctx, m, userMemoryReviewPrompt, in)
		if !memoryCapacity(err) {
			return reply, err
		}
		w.paged = true
		w.pageSize = (len(in.Index) + 1) / 2
		// 没有可拆的目录时，避免原样重发已经被拒绝的请求。
		if len(in.Index) <= 1 {
			if err := w.readBase(ctx, m, in); err != nil {
				return ChatMessage{}, err
			}
			w.folded = true
		}
	}
	for {
		view := in
		end := w.offset + min(w.pageSize, len(in.Index)-w.offset)
		view.Index = in.Index[w.offset:end]
		if len(in.Index) > 0 {
			view.IndexPage = &userMemoryIndexPage{w.offset, end, len(in.Index), end < len(in.Index)}
		}
		view.PageNote, view.SourceNote = w.pageNote, w.sourceNote
		if w.folded {
			view.Chats, view.Events, view.Corrections = nil, nil, nil
		}
		reply, err := w.request(ctx, m, pagedReviewPrompt, view)
		if !memoryCapacity(err) {
			return reply, err
		}
		// 目录分页仍不足以容纳本轮新交流时，跨聊天累积同一份临时笔记。
		// 全部材料读完后才做一次最终判断，不在分段边界提前形成长期记忆。
		if !w.folded && len(view.Index) <= 1 {
			if err := w.readBase(ctx, m, in); err != nil {
				return ChatMessage{}, err
			}
			w.folded = true
			w.pageSize = len(in.Index)
			continue
		}
		if len(view.Index) > 1 {
			w.pageSize = (len(view.Index) + 1) / 2
			continue
		}
		var parts []memoryReadingPart
		for _, u := range view.Index {
			parts = append(parts, readingPart("entry_index", u.ID, "", asJSON(u)))
		}
		if view.PageNote != "" {
			parts = append(parts, readingPart("page_note", "", "", view.PageNote))
		}
		view.SourceNote, err = readMemoryParts(ctx, m, view.SourceNote, parts)
		if err != nil {
			return ChatMessage{}, err
		}
		view.Index, view.PageNote = nil, ""
		for {
			reply, err = w.request(ctx, m, pagedReviewPrompt, view)
			if !memoryCapacity(err) || view.SourceNote == "" {
				return reply, err
			}
			view.SourceNote, err = shortenMemoryReading(ctx, m, view.SourceNote)
			if err != nil {
				return ChatMessage{}, err
			}
		}
	}
}

type memoryReadingPart struct {
	Kind   string `json:"kind"`
	ID     string `json:"id,omitempty"`
	Author string `json:"author_id,omitempty"`
	Offset int    `json:"offset"`
	Total  int    `json:"total_characters"`
	Text   string `json:"text"`
}

func readingPart(kind, id, author, text string) memoryReadingPart {
	return memoryReadingPart{Kind: kind, ID: id, Author: author, Total: utf8.RuneCountInString(text), Text: text}
}

func appendMemoryReading(parts []memoryReadingPart, kind string, messages []userMemoryMessage) []memoryReadingPart {
	for _, msg := range messages {
		body := msg.Text
		msg.Text = ""
		// 元数据与正文分开。每段正文的 offset 都直接对应数据库原话，包括中文和 emoji。
		parts = append(parts, readingPart(kind+"_metadata", msg.ID, msg.Author, asJSON(msg)),
			readingPart(kind, msg.ID, msg.Author, body))
	}
	return parts
}

func (w *userMemoryReviewWindow) readBase(ctx context.Context, m Model, in userMemoryReviewInput) error {
	var parts []memoryReadingPart
	for _, chat := range in.Chats {
		parts = append(parts, readingPart("room", chat.Room.ID, "", asJSON(chat.Room)))
		parts = appendMemoryReading(parts, "earlier_context", chat.Before)
		parts = appendMemoryReading(parts, "source_message", chat.Sources)
		parts = appendMemoryReading(parts, "new_message", chat.New)
	}
	for _, event := range in.Events {
		parts = append(parts, readingPart("entry_change", event.ID, event.By, asJSON(event)))
	}
	for _, c := range in.Corrections {
		parts = append(parts, readingPart("prior_correction", c.ID, "", asJSON(c)))
	}
	note, err := readMemoryParts(ctx, m, w.sourceNote, parts)
	if err == nil {
		w.sourceNote = note
	}
	return err
}

func requestMemoryReading(ctx context.Context, m Model, prompt string, input any) (string, error) {
	reply, err := memoryReviewRequest(ctx, m, prompt, input)
	if err != nil {
		return "", err
	}
	var answer struct {
		Note *string `json:"note"`
	}
	if err := parseJSON(reply.Content, &answer); err != nil {
		return "", err
	}
	if answer.Note == nil {
		return "", fmt.Errorf("分段阅读缺少 note，未移动整理位置")
	}
	return *answer.Note, nil
}

func shortenMemoryReading(ctx context.Context, m Model, note string) (string, error) {
	short, err := requestMemoryReading(ctx, m, `将阅读笔记压短，保留影响判断的限定、编号与必要引文，返回 JSON {"note":"..."}。`, note)
	if err == nil && len(short) >= len(note) {
		return "", fmt.Errorf("%w：分段笔记仍超出可用窗口", ErrContextCapacity)
	}
	return short, err
}

// 真实容量拒绝才缩小范围。左右两段按顺序合并阅读笔记；任一段失败，本批可从原文重试。
func readMemoryParts(ctx context.Context, m Model, note string, parts []memoryReadingPart) (string, error) {
	if len(parts) == 0 {
		return note, nil
	}
	read := func(prior string, page []memoryReadingPart) (string, error) {
		return requestMemoryReading(ctx, m, memoryReadingPrompt, map[string]any{"previous_note": prior, "parts": page})
	}
	updated, err := read(note, parts)
	if !memoryCapacity(err) {
		return updated, err
	}
	if len(parts) == 1 {
		// 后续段沿用已经能送达的大小，避免对同一长消息的每一半重复探测容量。
		part := parts[0]
		chars := []rune(part.Text)
		start, size := 0, len(chars)
		for {
			if memoryCapacity(err) {
				if size > 1 {
					size = (size + 1) / 2
				} else {
					if note == "" {
						return "", err
					}
					note, err = shortenMemoryReading(ctx, m, note)
					if err != nil {
						return "", err
					}
				}
			} else {
				if err != nil {
					return "", err
				}
				note, start = updated, start+size
				if start == len(chars) {
					return note, nil
				}
				size = min(size, len(chars)-start)
			}
			part.Text, part.Offset = string(chars[start:start+size]), parts[0].Offset+start
			updated, err = read(note, []memoryReadingPart{part})
		}
	}
	mid := len(parts) / 2
	note, err = readMemoryParts(ctx, m, note, parts[:mid])
	if err != nil {
		return "", err
	}
	return readMemoryParts(ctx, m, note, parts[mid:])
}
