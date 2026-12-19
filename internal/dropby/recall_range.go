package dropby

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

type recallPeriod struct{ start, end time.Time }

func recallTimes(start, end string) (recallPeriod, error) {
	var p recallPeriod
	var err error
	if start != "" {
		p.start, err = time.Parse(time.RFC3339, start)
		if err != nil {
			return p, fmt.Errorf("start_time 需要带时区的 RFC 3339 时间：%w", err)
		}
	}
	if end != "" {
		p.end, err = time.Parse(time.RFC3339, end)
		if err != nil {
			return p, fmt.Errorf("end_time 需要带时区的 RFC 3339 时间：%w", err)
		}
	}
	return p, nil
}

func (p recallPeriod) contains(at time.Time) bool {
	if p.start.IsZero() && p.end.IsZero() {
		return true
	}
	return !at.IsZero() && (p.start.IsZero() || !at.Before(p.start)) && (p.end.IsZero() || !at.After(p.end))
}

// 列表按记录分页，打开记录后才对匹配处或结构子项分页。连续阅读的 offset 只表示字符位置。
type recallPlan struct {
	q     recallRequest
	re    *regexp.Regexp
	limit int
}

func planRecall(q recallRequest) (recallPlan, error) {
	p := recallPlan{q: q, limit: q.Limit}
	if p.limit == 0 {
		p.limit = 12
	}
	if q.Limit < -1 || q.Length < -1 {
		return p, fmt.Errorf("limit 和 length 只能是正整数或 -1")
	}
	if q.Path != "" && !strings.HasPrefix(q.Path, "/") {
		return p, fmt.Errorf("path 应以 / 开头")
	}
	var words []string
	for _, word := range q.Keyword {
		if word != "" {
			words = append(words, regexp.QuoteMeta(word))
		}
	}
	pattern := q.Pattern
	if len(words) > 0 {
		if pattern != "" {
			return p, fmt.Errorf("keyword 和 pattern 请选择一种")
		}
		pattern = strings.Join(words, "|")
	}
	if pattern != "" {
		var err error
		p.re, err = regexp.Compile(pattern)
		if err != nil {
			return p, fmt.Errorf("查找表达式无效：%w", err)
		}
	}
	if q.Query != "" && (p.re != nil || q.ID != "") {
		return p, fmt.Errorf("query 与 keyword、pattern、id 分开使用")
	}
	if q.ID == "" && (q.Structure || len(q.Ranges) > 0) {
		return p, fmt.Errorf("structure 和 ranges 需要指定 id")
	}
	if q.Structure && (p.re != nil || q.Length != 0 || len(q.Ranges) > 0) {
		return p, fmt.Errorf("structure 查看字段结构，搜索或阅读内容请去掉 structure")
	}
	if q.ID == "" || p.re != nil || q.Structure {
		if q.Offset < 0 {
			return p, fmt.Errorf("分页的 offset 不能为负，倒数阅读请指定 id 直接读取")
		}
	} else {
		if q.Limit != 0 {
			return p, fmt.Errorf("直接阅读用 length 指定字符数，limit 用于结果分页")
		}
		if len(q.Ranges) > 0 && (q.Offset != 0 || q.Length != 0) {
			return p, fmt.Errorf("直接阅读请选择 ranges 或 offset 和 length")
		}
	}
	for _, r := range q.Ranges {
		if len(r) != 2 || r[0] < 0 || (r[1] != -1 && r[1] < r[0]) {
			return p, fmt.Errorf("ranges 每项应为 [起点,终点)，终点 -1 表示到末尾")
		}
	}
	return p, nil
}

func (p recallPlan) page(total int, out map[string]any) {
	start := min(p.q.Offset, total)
	end := total
	if p.limit > 0 {
		end = start + min(p.limit, total-start)
	}
	out["count"], out["next_offset"], out["has_more"] = end-start, end, end < total
}

func readRecallText(text string, offset, length int, page map[string]any) (string, error) {
	chars := []rune(text)
	page["total_chars"] = len(chars)
	if offset < 0 {
		offset = max(0, len(chars)+offset)
	}
	if offset > len(chars) {
		return "", fmt.Errorf("offset 超出读取范围，共 %d 个字符", len(chars))
	}
	if length == 0 {
		length = 3000
	}
	end := len(chars)
	if length > 0 {
		end = offset + min(length, end-offset)
	}
	page["offset"], page["next_offset"], page["has_more"] = offset, end, end < len(chars)
	return string(chars[offset:end]), nil
}

type recallPosition struct {
	Path  string `json:"path"`
	Start int    `json:"start"`
	End   int    `json:"end"`
}
type recallSegment struct {
	recallPosition
	Content string `json:"content"`
}

func readRanges(path, text string, ranges [][]int, out map[string]any) error {
	chars := []rune(text)
	parts := []recallSegment{}
	for _, r := range ranges {
		start, end := r[0], r[1]
		if start > len(chars) {
			return fmt.Errorf("区间起点 %d 超出内容长度 %d", start, len(chars))
		}
		if end == -1 || end > len(chars) {
			end = len(chars)
		}
		parts = append(parts, recallSegment{recallPosition{path, start, end}, string(chars[start:end])})
	}
	out["segments"], out["total_chars"] = parts, len(chars)
	return nil
}

// 检索范围按原文位置取并集。相交的区间只查一次，分离的区间不拼接，避免跨段造出匹配。
func searchSpans(ranges [][]int, n int) [][2]int {
	if len(ranges) == 0 {
		return [][2]int{{0, n}}
	}
	var spans [][2]int
	for _, r := range ranges {
		if r[0] > n {
			continue
		}
		end := r[1]
		if end == -1 || end > n {
			end = n
		}
		spans = append(spans, [2]int{r[0], end})
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i][0] < spans[j][0] })
	merged := spans[:0]
	for _, r := range spans {
		i := len(merged) - 1
		if i >= 0 && merged[i][1] >= r[0] {
			merged[i][1] = max(merged[i][1], r[1])
		} else {
			merged = append(merged, r)
		}
	}
	return merged
}

// 短记录直接给全。显式指定长度时从命中开始读，默认片段则保留前文。
func excerptBounds(start, end, at, length int) (int, int) {
	if length == -1 {
		return start, end
	}
	if length == 0 {
		length = 200
		at = max(start, min(at-60, end-length))
	}
	return at, at + min(length, end-at)
}

type recallHits struct {
	count      int
	totalChars int
	positions  []recallPosition
	segments   []recallSegment
}

// 只保存本页的匹配和片段。计数、分页与片段合并彼此独立，length 不会改变匹配总数。
func (h *recallHits) search(p recallPlan, f recallField) bool {
	if p.q.ID == "" {
		loc := p.re.FindStringIndex(f.text)
		if loc == nil {
			return false
		}
		start := utf8.RuneCountInString(f.text[:loc[0]])
		end := start + utf8.RuneCountInString(f.text[loc[0]:loc[1]])
		chars := []rune(f.text)
		h.totalChars = len(chars)
		a, b := excerptBounds(0, len(chars), start, p.q.Length)
		h.positions = append(h.positions, recallPosition{f.path, start, end})
		h.segments = append(h.segments, recallSegment{recallPosition{f.path, a, b}, string(chars[a:b])})
		return true
	}
	chars := []rune(f.text)
	for _, span := range searchSpans(p.q.Ranges, len(chars)) {
		text := string(chars[span[0]:span[1]])
		// RE2 返回 UTF-8 字节位置，沿匹配顺序换算为字段内的字符位置。
		cursor, at := 0, span[0]
		var windows [][2]int
		for _, loc := range p.re.FindAllStringIndex(text, -1) {
			h.count++
			if h.count <= p.q.Offset || (p.limit > 0 && len(h.positions) >= p.limit) {
				continue
			}
			at += utf8.RuneCountInString(text[cursor:loc[0]])
			cursor = loc[0]
			end := at + utf8.RuneCountInString(text[loc[0]:loc[1]])
			h.positions = append(h.positions, recallPosition{f.path, at, end})
			a, b := excerptBounds(span[0], span[1], at, p.q.Length)
			i := len(windows) - 1
			if i >= 0 && a <= windows[i][1] {
				windows[i][1] = max(windows[i][1], b)
			} else {
				windows = append(windows, [2]int{a, b})
			}
		}
		for _, w := range windows {
			h.segments = append(h.segments, recallSegment{recallPosition{f.path, w[0], w[1]}, string(chars[w[0]:w[1]])})
		}
	}
	return false
}
