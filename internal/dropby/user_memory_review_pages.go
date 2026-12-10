package dropby

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"unicode/utf8"

	"drop_by/internal/dropby/model"
	"drop_by/internal/dropby/upstream"
)

const pagedReviewPrompt = userMemoryReviewPrompt + `
目录有下一页时可用 {"read_index_offset":下一页位置,"page_note":"待核对的条目与问题"} 翻页。source_note 是分段阅读笔记；要核原话可用 {"read_source_range":{"id":"消息ID","offset":字符位置,"length":字符数}}，按摘录的 next_offset 接读。`

const memoryReadingPrompt = `你在分段读同一次后台整理的材料。结合本段修订阅读笔记，保留与用户有关的原意、归属、时态、相关编号和必要的精确引文。后文可能纠正前文。返回 JSON {"note":"简短的累计笔记"}，没有线索可留空。`

type userMemoryIndexPage struct {
	Offset  int  `json:"offset"`
	Next    int  `json:"next_offset"`
	Total   int  `json:"total"`
	HasMore bool `json:"has_more"`
}

// 笔记只活在本批调用里。直到模型读完材料并提交最终 changes，消息位置和档案均不移动。
type userMemoryReviewWindow struct {
	paged, folded, baseRead  bool
	offset, pageSize         int
	readSources, readEntries int
	pageNote, sourceNote     string
	corrections              []userMemoryCorrection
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

func (w *userMemoryReviewWindow) complete(ctx context.Context, m Model, in userMemoryReviewInput, notes []storedMemoryCorrection, entries map[string]UserUnderstanding, canPage bool) (ChatMessage, error) {
	if !w.paged {
		w.corrections = in.relatedCorrections(notes, entries)
		in.Corrections = w.corrections
		reply, err := memoryReviewRequest(ctx, m, userMemoryReviewPrompt, in)
		if !canPage || !memoryCapacity(err) {
			return reply, err
		}
		w.paged = true
		w.pageSize = (len(in.Index) + 1) / 2
		w.folded = len(in.Index) <= 1 // 同一页刚刚超限，不再把它原样重发。
	}
	for {
		view := in
		end := w.offset + min(w.pageSize, len(in.Index)-w.offset)
		view.Index = in.Index[w.offset:end]
		if len(in.Index) > 0 {
			view.IndexPage = &userMemoryIndexPage{w.offset, end, len(in.Index), end < len(in.Index)}
		}
		view.PageNote = w.pageNote
		w.corrections = view.relatedCorrections(notes, entries)
		view.Corrections = w.corrections
		// 整理者已索取的条目会在详情或分段笔记中交付；目录保留编号，
		// 避免一个很长的条目在同一次回读里以两种形式再次占满窗口。
		if len(in.Entries) > 0 && len(view.Index) > 0 {
			loaded := understandingIndex(in.Entries)
			view.Index = slices.Clone(view.Index)
			for i, row := range view.Index {
				if _, ok := loaded[row.ID]; ok {
					view.Index[i] = userMemoryEntryIndex{ID: row.ID, Kind: row.Kind}
				}
			}
		}

		if w.folded {
			if err := w.readBase(ctx, m, in); err != nil {
				return ChatMessage{}, err
			}
			// 保留新消息的身份，原文始终可按编号和字符位置回读。
			msg := in.New[0]
			view.New = []userMemoryMessage{{ID: msg.ID, Seq: msg.Seq, Room: msg.Room, Author: msg.Author, At: msg.At}}
			view.Room = userMemoryRoom{ID: in.Room.ID}
			view.Entries, view.Before, view.Sources = nil, nil, nil
			view.SourceNote = w.sourceNote
		}
		reply, err := memoryReviewRequest(ctx, m, pagedReviewPrompt, view)
		if !memoryCapacity(err) {
			return reply, err
		}
		if len(view.Index) > 1 {
			w.pageSize = (len(view.Index) + 1) / 2
			continue
		}
		if !w.folded {
			w.folded = true
			continue
		}

		// 单个目录条目或所选详情也可能很长。只分段处理当前页；后续翻页沿用
		// 已读的新消息笔记，既不反复扫同一篇长文，也不提前扫描无关的旧档案。
		var parts []memoryReadingPart
		for _, u := range view.Index {
			parts = append(parts, readingPart("entry_index", u.ID, "", asJSON(u)))
		}
		for _, c := range view.Corrections {
			parts = append(parts, readingPart("prior_correction", c.ID, "", asJSON(c)))
		}
		if view.PageNote != "" {
			parts = append(parts, readingPart("page_note", "", "", view.PageNote))
		}
		view.SourceNote, err = readMemoryParts(ctx, m, view.SourceNote, parts)
		if err != nil {
			return ChatMessage{}, err
		}
		view.Index, view.Corrections, view.PageNote = nil, nil, ""
		for {
			reply, err = memoryReviewRequest(ctx, m, pagedReviewPrompt, view)
			if !memoryCapacity(err) {
				return reply, err
			}
			// 主动核对引文时交付原文。摘录本身放不下，明确给出实际读到的位置供接读。
			if view.Excerpt != nil {
				chars := []rune(view.Excerpt.Text)
				if len(chars) > 1 {
					part := *view.Excerpt
					part.Text = string(chars[:(len(chars)+1)/2])
					part.NextOffset = part.Offset + (len(chars)+1)/2
					view.Excerpt = &part
					continue
				}
			}
			if view.SourceNote == "" {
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
	Kind       string `json:"kind"`
	ID         string `json:"id,omitempty"`
	Author     string `json:"author_id,omitempty"`
	Offset     int    `json:"offset"`
	NextOffset int    `json:"next_offset,omitempty"`
	Total      int    `json:"total_characters"`
	Text       string `json:"text"`
}

type memorySourceRange struct {
	ID     string `json:"id"`
	Offset int    `json:"offset"`
	Length int    `json:"length"`
}

// 摘录保留原编号和字符位置。回读一段不会把尚未整条交付的旧来源标成完整已读。
func (s *Store) memorySourceExcerpt(ctx context.Context, r memorySourceRange) (*memoryReadingPart, error) {
	messages, err := s.userMemoryMessages(ctx, "m.id=?", r.ID)
	if err != nil {
		return nil, err
	}
	if len(messages) == 0 {
		return nil, ErrUserMemoryConflict
	}
	msg := messages[0]
	chars := []rune(msg.Text)
	if r.Offset < 0 || r.Offset > len(chars) || r.Length <= 0 {
		return nil, fmt.Errorf("回读原话的位置或长度无效")
	}
	end := r.Offset + min(r.Length, len(chars)-r.Offset)
	return &memoryReadingPart{Kind: "source_excerpt", ID: msg.ID, Author: msg.Author, Offset: r.Offset, NextOffset: end, Total: len(chars), Text: string(chars[r.Offset:end])}, nil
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
	if !w.baseRead {
		parts = append(parts, readingPart("room", in.Room.ID, "", asJSON(in.Room)))
		parts = appendMemoryReading(parts, "earlier_context", in.Before)
		parts = appendMemoryReading(parts, "new_message", in.New)
	}
	parts = appendMemoryReading(parts, "source_message", in.Sources[w.readSources:])
	for _, u := range in.Entries[w.readEntries:] {
		parts = append(parts, readingPart("entry_detail", u.ID, "", asJSON(u)))
	}
	note, err := readMemoryParts(ctx, m, w.sourceNote, parts)
	if err == nil {
		w.baseRead, w.readSources, w.readEntries, w.sourceNote = true, len(in.Sources), len(in.Entries), note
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
