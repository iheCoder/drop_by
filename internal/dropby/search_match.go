package dropby

import (
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/mozillazg/go-pinyin"
)

// 搜索位置始终按原文的 Unicode 字符计数，左闭右开。拼音只参与比较，
// 不会把命中的词改写成用户输入，也不让读音长度影响原文跳转。
type searchSpan struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

type searchQuery struct {
	raw    string
	terms  []searchTerm
	phrase searchTerm
}

type searchTerm struct {
	text        string
	sound, near string
	syllables   int
}

// 字典只保存字音，不缓存任何聊天内容。每个字的读音和近音只转换一次，
// 避免每次按键都为整段历史执行去声调和拼音转换。
type searchSound struct{ full, near string }

var searchReadings = sync.OnceValue(func() map[rune]searchSound {
	dict := make(map[rune]searchSound, len(pinyin.PinyinDict))
	for ch := range pinyin.PinyinDict {
		if py := pinyin.SinglePinyin(rune(ch), pinyin.Args{}); len(py) > 0 {
			dict[rune(ch)] = searchSound{full: py[0], near: searchNear.Replace(py[0])}
		}
	}
	return dict
})

var searchNear = strings.NewReplacer(
	"zh", "z", "ch", "c", "sh", "s",
	"ang", "an", "eng", "en", "ing", "in",
)

func makeSearchTerm(s string) searchTerm {
	word := searchTerm{text: s}
	// 单字只考虑原字，避免输入一个常用字时返回整页同音字。
	if utf8.RuneCountInString(s) < 2 {
		return word
	}
	var sound, near strings.Builder
	allHan := true
	for _, r := range s {
		if r >= 'a' && r <= 'z' {
			allHan = false
			sound.WriteRune(r)
			continue
		}
		p := searchReadings()[r]
		if p.full == "" {
			return word
		}
		sound.WriteString(p.full)
		near.WriteString(p.near)
	}
	word.sound = sound.String()
	word.near = searchNear.Replace(word.sound)
	if allHan {
		// 汉字有明确的音节边界，避免把“西安”拼成“先”，也避免跨字吞掉 g。
		word.near = near.String()
		word.syllables = utf8.RuneCountInString(s)
	}
	return word
}

func compileSearch(query string) searchQuery {
	q := searchQuery{raw: strings.ToLower(strings.TrimSpace(query))}
	parts := strings.Fields(q.raw)
	for _, part := range parts {
		q.terms = append(q.terms, makeSearchTerm(part))
	}
	// 全拼按音节空格输入，也应优先找到连在一起的人名。
	if len(parts) == 1 {
		q.phrase = q.terms[0]
	} else {
		q.phrase = makeSearchTerm(strings.Join(parts, ""))
	}
	return q
}

// 文字、分词、略字、同音、近音和首字母分档比较，档内再按距离和调用方的
// 标题权重排序。只返回最相关的一处，列表摘要和进入正文时使用同一组位置。
func (q searchQuery) match(text string, initials bool) (int, []searchSpan) {
	if len(q.terms) == 0 || text == "" {
		return 0, nil
	}
	lower := strings.ToLower(text)
	if i := strings.Index(lower, q.raw); i >= 0 {
		start := utf8.RuneCountInString(lower[:i])
		return 1000, []searchSpan{{start, start + utf8.RuneCountInString(q.raw)}}
	}
	body := []rune(lower)
	score := 0
	var spans []searchSpan
	if len(q.terms) > 1 {
		// 全拉丁输入要么是多个英文关键词，要么是用空格分开的整串拼音。
		// 不能把英文里的部分字母和文章里散落的同音单字拼出人名。
		missingLiteral := slices.ContainsFunc(q.terms, func(term searchTerm) bool { return !strings.Contains(lower, term.text) })
		if q.phrase.sound != q.phrase.text || !missingLiteral {
			score, spans = searchWords(body, q.terms, initials, false)
			if score >= searchLiteral {
				return score, spans
			}
		}
	} else if pieces := searchSegments(lower, q.raw); len(pieces) > 1 {
		if rank, hits := searchWords(body, pieces, false, true); rank > 0 {
			return rank, hits
		}
	}
	quality, hits := q.phrase.pronounced(body, initials)
	if quality > 0 && quality+100 > score {
		return quality + 100, hits[:1]
	}
	return score, spans
}

// 连写中文时，以原文中实际出现的最长片段切词，能跨标点、换序，也能跨
// 投票标题和选项。只在原句没有完整命中时执行，不依赖固定的业务词表。
func searchSegments(text, query string) []searchTerm {
	if utf8.RuneCountInString(query) < 3 || strings.IndexFunc(query, func(r rune) bool { return !unicode.Is(unicode.Han, r) }) >= 0 {
		return nil
	}
	var words []searchTerm
	for query != "" {
		n := 0
		for i, ch := range query {
			end := i + utf8.RuneLen(ch)
			if !strings.Contains(text, query[:end]) {
				break
			}
			n = end
		}
		if n == 0 {
			return nil
		}
		words = append(words, searchTerm{text: query[:n]})
		query = query[n:]
	}
	return words
}

// 每次匹配一个完整汉字的读音，不能把半截读音误当成完整匹配。
func searchPronunciationEnd(body []rune, start int, needle string, dict map[rune]searchSound, quality int) int {
	for j := start; j < len(body); j++ {
		p := dict[body[j]]
		if p.full == "" {
			break
		}
		part := p.full
		switch quality {
		case searchSimilarSound:
			part = p.near
		case searchInitial:
			part = p.full[:1]
		}
		if !strings.HasPrefix(needle, part) {
			break
		}
		needle = needle[len(part):]
		if needle == "" {
			return j + 1
		}
	}
	return 0
}

const (
	searchLiteral      = 800
	searchOmission     = 650
	searchSameSound    = 500
	searchSimilarSound = 350
	searchInitial      = 150
)

func (word searchTerm) pronounced(body []rune, initials bool) (int, []searchSpan) {
	if word.sound == "" {
		return 0, nil
	}
	dict := searchReadings()
	best := 0
	var hits []searchSpan
	for i, ch := range body {
		first := dict[ch]
		if first.full == "" || first.full[0] != word.sound[0] {
			continue
		}
		quality := searchSameSound
		end := searchPronunciationEnd(body, i, word.sound, dict, quality)
		if end == 0 && best <= searchSimilarSound {
			quality = searchSimilarSound
			end = searchPronunciationEnd(body, i, word.near, dict, quality)
		}
		if end == 0 && best <= searchInitial && initials && word.text == word.sound {
			quality = searchInitial
			end = searchPronunciationEnd(body, i, word.text, dict, quality)
		}
		if end > 0 && (word.syllables == 0 || end-i == word.syllables) {
			if quality > best {
				best = quality
				hits = hits[:0]
			}
			hits = append(hits, searchSpan{i, end})
		}
	}
	return best, hits
}

// 每个关键词都要命中。单个词先取文字出现位置，找不到再对这个词尝试
// 同音和近音，因此一个词记得准确、另一个词只记得读音也能一起查。
func searchWords(text []rune, terms []searchTerm, initials, implicit bool) (int, []searchSpan) {
	groups := make([][]searchSpan, len(terms))
	quality := searchLiteral
	for i, term := range terms {
		token := []rune(term.text)
		if implicit && len(token) == 1 {
			quality = searchOmission
		}
		for pos, r := range text {
			if r == token[0] && pos+len(token) <= len(text) && slices.Equal(text[pos:pos+len(token)], token) {
				groups[i] = append(groups[i], searchSpan{pos, pos + len(token)})
			}
		}
		if len(groups[i]) == 0 {
			rank, hits := term.pronounced(text, initials)
			if rank == 0 {
				return 0, nil
			}
			groups[i] = hits
			quality = min(quality, rank)
		}
	}

	// 每次推进最左边的词，寻找间距最小的一组。不能直接取每个词
	// 第一次出现的位置，否则长文章中会跳到离实际命中段落很远的地方。
	window := make([]searchSpan, len(groups))
	bestGap := len(text) + 1
	var hits []searchSpan
	for {
		left := 0
		inOrder := true
		for i, g := range groups {
			window[i] = g[0]
			if i > 0 && g[0].Start < window[i-1].End {
				inOrder = false
			}
			if g[0].Start < window[left].Start {
				left = i
			}
		}

		// 先按原文合并重叠范围，再只数范围之间未命中的字。比如“北京”和
		// “北京大学”共用的两个字只算一次，不能抵消它们到第三个词的间距。
		if !inOrder {
			slices.SortFunc(window, func(a, b searchSpan) int { return a.Start - b.Start })
		}
		distinct := window[:1]
		gap := 0
		for _, hit := range window[1:] {
			last := &distinct[len(distinct)-1]
			if hit.Start < last.End {
				last.End = max(last.End, hit.End)
			} else {
				gap += hit.Start - last.End
				distinct = append(distinct, hit)
			}
		}

		// 自动切出的单字只能作为短语中的略字匹配，顺序不能打乱，
		// 也不能把长文里相距很远的几个散字拼成一个词。
		covered := distinct[len(distinct)-1].End - distinct[0].Start - gap
		valid := quality != searchOmission || inOrder && gap <= covered
		if valid && gap < bestGap {
			bestGap = gap
			hits = append(hits[:0], distinct...)
			if gap == 0 {
				break
			}
		}
		groups[left] = groups[left][1:]
		if len(groups[left]) == 0 {
			break
		}
	}
	if len(hits) == 0 {
		return 0, nil
	}
	return quality + 100/(1+bestGap), hits
}
