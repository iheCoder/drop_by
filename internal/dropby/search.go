package dropby

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// 一条结果指向一个可打开的对象。作品由 ID 和版次共同定位，
// 消息和卡片再带上具体命中字段及其前后文，供渲染后的正文消歧。
type searchHit struct {
	Type    string         `json:"type"`
	ID      string         `json:"id"`
	Room    string         `json:"room,omitempty"`
	Kind    string         `json:"kind,omitempty"`
	Author  string         `json:"author,omitempty"`
	At      string         `json:"at"`
	Title   string         `json:"title,omitempty"`
	Version int            `json:"version,omitempty"`
	Excerpt string         `json:"excerpt,omitempty"`
	Targets []searchTarget `json:"targets,omitempty"`
	score   int
}

type searchTarget struct {
	Field  string `json:"field"`
	Key    string `json:"key,omitempty"`
	Text   string `json:"text"`
	Offset int    `json:"offset"`
	Before string `json:"before"`
	After  string `json:"after"`
}

// 同一条结果里的多个词可以分别落在题目与选项上。匹配后再映射回
// 各自的原文，不把拼音、忽略的标点或整段 HTML 源码当作跳转位置。
func (d searchDocument) match(q searchQuery, browse bool) searchHit {
	hit := d.hit
	var text strings.Builder
	for i, f := range d.fields {
		if i > 0 {
			text.WriteByte('\n')
		}
		text.WriteString(f.text)
	}
	var spans []searchSpan
	if !browse {
		hit.score, spans = q.match(text.String(), false)
		// 首字母只参与人名、聊天名匹配，避免长正文中的偶然缩写。
		if hit.Type == "chat" || hit.Type == "friend" {
			if score, nameSpans := q.match(hit.Title, true); score > hit.score {
				hit.score, spans = score, nameSpans
			}
		}
		if hit.score == 0 {
			return hit
		}
		titleLen := utf8.RuneCountInString(hit.Title)
		if len(spans) > 0 && spans[0].Start < titleLen {
			hit.score += 40
			if spans[0].Start == 0 && spans[len(spans)-1].End == titleLen {
				hit.score += 40
			}
		}
	}
	offset := 0
	for _, f := range d.fields {
		original := []rune(f.text)
		for _, span := range spans {
			start, end := max(0, span.Start-offset), min(len(original), span.End-offset)
			if start >= end {
				continue
			}
			// 浏览器在去除排版空白后的 UTF-16 文本上定位。相同前后文
			// 重复出现时，保留最接近这次命中位置的那一段。
			position := 0
			for _, ch := range original[:start] {
				if !unicode.IsSpace(ch) {
					position += utf16.RuneLen(ch)
				}
			}
			hit.Targets = append(hit.Targets, searchTarget{Field: f.name, Key: f.key, Offset: position,
				Text: string(original[start:end]), Before: string(original[max(0, start-20):start]),
				After: string(original[end:min(len(original), end+20)])})
		}
		if hit.Excerpt == "" && f.name != "title" {
			hit.Excerpt = string(original[:min(len(original), 100)])
		}
		offset += len(original) + 1
	}
	return hit
}

func (s *Store) search(ctx context.Context, query, filter string) ([]searchHit, error) {
	q := compileSearch(query)
	browse := query == ""
	hits := []searchHit{}
	add := func(d searchDocument) {
		hit := d.match(q, browse)
		if browse || hit.score > 0 {
			hits = append(hits, hit)
		}
	}

	if filter == "" || filter == "chat" || filter == "friend" {
		members, err := s.Members()
		if err != nil {
			return nil, err
		}
		names := make(map[string]string, len(members))
		for _, m := range members {
			names[m.ID] = m.Name
			if filter == "chat" {
				continue
			}
			d := searchDocument{hit: searchHit{Type: "friend", ID: m.ID, Title: m.Name, At: m.CreatedAt}}
			d.add("title", "", m.Name)
			d.add("profile", "", m.Profile)
			add(d)
		}
		if filter != "friend" {
			rooms, err := s.Conversations()
			if err != nil {
				return nil, err
			}
			for _, room := range rooms {
				d := searchDocument{hit: searchHit{Type: "chat", ID: room.ID, Room: room.ID, Kind: room.Kind, Title: room.Name, At: room.UpdatedAt}}
				d.add("title", "", room.Name)
				for _, id := range room.MemberIDs {
					if names[id] != room.Name {
						d.add("member", id, names[id])
					}
				}
				add(d)
			}
		}
	}

	if filter == "" || filter == "message" || filter == "product" {
		messages, err := s.searchMessages(ctx, filter)
		if err != nil {
			return nil, err
		}
		for _, m := range messages {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			add(messageSearchDocument(m))
		}
	}
	if filter == "" || filter == "product" {
		works, err := s.searchArtifacts(ctx)
		if err != nil {
			return nil, err
		}
		// 同一作品只出现一次。若只有旧版含有关键词，则保留旧版的打开位置；
		// 同分时优先新版，不能按最新版摘要覆盖实际命中的文字。
		best := map[string]searchHit{}
		for _, a := range works {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			d := searchDocument{hit: searchHit{Type: "product", ID: a.ID, Room: a.ConversationID, Title: a.Title,
				Author: a.MemberID, Version: a.Version, At: a.CreatedAt, Kind: a.Format}}
			d.add("title", "", a.Title)
			d.prose("body", a.Content, a.Format == "html")
			hit := d.match(q, browse)
			previous := best[a.ID]
			if (browse || hit.score > 0) && (hit.score > previous.score || hit.score == previous.score && hit.Version > previous.Version) {
				best[a.ID] = hit
			}
		}
		for _, hit := range best {
			hits = append(hits, hit)
		}
	}
	slices.SortFunc(hits, func(a, b searchHit) int {
		return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(b.At, a.At), cmp.Compare(a.Type, b.Type), cmp.Compare(a.ID, b.ID))
	})
	return hits, nil
}

func (a *API) search(w http.ResponseWriter, r *http.Request) {
	params := r.URL.Query()
	hits, err := a.engine.Store.search(r.Context(), strings.TrimSpace(params.Get("q")), params.Get("type"))
	if err != nil {
		if r.Context().Err() == nil {
			a.fail(w, err)
		}
		return
	}
	// 按相关度排好再分页。仅限制一次传输的行数，后续结果仍可继续向下浏览。
	const pageSize = 60
	offset, _ := strconv.Atoi(params.Get("offset"))
	offset = min(len(hits), max(0, offset))
	respond(w, 200, map[string]any{"results": hits[offset:min(len(hits), offset+pageSize)], "total": len(hits)})
}
