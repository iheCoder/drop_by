package dropby

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// path 始终相对于单条记录。字符串使用解码后的字符，容器按保存时的 JSON 原文读取。
type recallField struct{ path, kind, text string }

func textField(path, text string) recallField { return recallField{path, "string", text} }
func jsonField(path, raw string) recallField {
	f := recallField{path, "string", raw}
	if strings.TrimSpace(raw) == "" {
		return f
	}
	switch strings.TrimSpace(raw)[0] {
	case '{':
		f.kind = "object"
	case '[':
		f.kind = "array"
	case '"':
		_ = json.Unmarshal([]byte(raw), &f.text)
	case 't', 'f':
		f.kind = "boolean"
	case 'n':
		f.kind = "null"
	default:
		f.kind = "number"
	}
	return f
}

func selectRecallFields(fields []recallField, path string) ([]recallField, error) {
	if path == "" {
		return fields, nil
	}
	for _, f := range fields {
		if path == f.path {
			return []recallField{f}, nil
		}
		if strings.HasPrefix(path, f.path+"/") && f.container() {
			// 用生成路径的同一套规则逐层定位，键中的斜线和波浪线不会被误拆。
			for _, part := range strings.Split(path[len(f.path)+1:], "/") {
				target := f.path + "/" + part
				var child recallField
				if f.container() {
					f.children(func(candidate recallField, _, _ int) bool {
						if candidate.path != target {
							return false
						}
						child = candidate
						return true
					})
				}
				if child.path == "" {
					return nil, fmt.Errorf("字段路径不存在：%s", path)
				}
				f = child
			}
			return []recallField{f}, nil
		}
	}
	return nil, fmt.Errorf("字段路径不存在：%s", path)
}

func (f recallField) container() bool { return f.kind == "array" || f.kind == "object" }

var pointerEscapes = strings.NewReplacer("~", "~0", "/", "~1")

// 按 JSON 原顺序遍历一层，保留数组下标、原始数值与字段名出现的位置。
func (f recallField) children(visit func(recallField, int, int) bool) {
	d := json.NewDecoder(strings.NewReader(f.text))
	if _, err := d.Token(); err != nil {
		return
	}
	for i := 0; d.More(); i++ {
		key := strconv.Itoa(i)
		start, end := 0, 0
		if f.kind == "object" {
			// More 将游标停在逗号或键名之前。Token 后的游标正好越过闭引号。
			pos := int(d.InputOffset())
			start = pos + strings.IndexByte(f.text[pos:], '"') + 1
			k, err := d.Token()
			if err != nil {
				return
			}
			var ok bool
			if key, ok = k.(string); !ok {
				return
			}
			end = int(d.InputOffset()) - 1
		}
		var raw json.RawMessage
		if d.Decode(&raw) != nil {
			return
		}
		if visit(jsonField(f.path+"/"+pointerEscapes.Replace(key), string(raw)), start, end) {
			return
		}
	}
}

func fieldSummary(f recallField) map[string]any {
	info := map[string]any{"path": f.path, "type": f.kind}
	if f.container() {
		n := 0
		f.children(func(recallField, int, int) bool { n++; return false })
		info["count"] = n
	} else {
		info["total_chars"] = utf8.RuneCountInString(f.text)
	}
	return info
}

func (p recallPlan) describe(fields []recallField, out map[string]any) {
	// 结构查看只列一层。即使数组很长也只保留请求页的子项。
	items := []map[string]any{}
	total := 0
	collect := func(child recallField, _, _ int) bool {
		if total >= p.q.Offset && (p.limit < 0 || len(items) < p.limit) {
			items = append(items, fieldSummary(child))
		}
		total++
		return false
	}
	if p.q.Path == "" {
		for _, f := range fields {
			collect(f, 0, 0)
		}
	} else if f := fields[0]; f.container() {
		f.children(collect)
		out["node"] = map[string]any{"path": f.path, "type": f.kind, "count": total}
	} else {
		out["node"] = fieldSummary(f)
	}
	p.page(total, out)
	out["structure"], out["total_items"] = items, total
}

// 搜索叶子值时返回可直接复用的字段路径。键名也是工具记录中的原始信息，
// 命中键名时位置相对其所在的 JSON 对象，不能把它当成对应值的字符位置。
func (h *recallHits) walk(p recallPlan, f recallField) bool {
	if !f.container() || len(p.q.Ranges) > 0 {
		return h.search(p, f)
	}
	if p.q.Pattern == "" && !strings.Contains(f.text, "\\") && !p.re.MatchString(f.text) {
		return false
	}
	found := false
	fullObject := false
	bytePos, charPos := 0, 0
	f.children(func(child recallField, start, end int) bool {
		if end > start && p.re.MatchString(f.text[start:end]) {
			charPos += utf8.RuneCountInString(f.text[bytePos:start])
			bytePos = start
			a, b := len(h.positions), len(h.segments)
			found = h.search(p, textField(f.path, f.text[start:end]))
			if found {
				h.totalChars = utf8.RuneCountInString(f.text)
			}
			for i := a; i < len(h.positions); i++ {
				h.positions[i].Start += charPos
				h.positions[i].End += charPos
			}
			// 命中键名且要求全文时，仅附一次该键所在的对象。
			if p.q.Length == -1 && len(h.segments) > b {
				h.segments = h.segments[:b]
				if !fullObject {
					h.segments = append(h.segments, recallSegment{recallPosition{f.path, 0, utf8.RuneCountInString(f.text)}, f.text})
					fullObject = true
				}
			} else {
				for i := b; i < len(h.segments); i++ {
					s := &h.segments[i]
					s.Start += charPos
					s.End += charPos
				}
			}
		}
		found = found || h.walk(p, child)
		return found
	})
	return found
}

func (p recallPlan) find(fields []recallField) recallHits {
	h := recallHits{positions: []recallPosition{}, segments: []recallSegment{}}
	for _, f := range fields {
		if h.walk(p, f) {
			break
		}
	}
	return h
}

// 仅处理选定记录的阅读。保留原工具回执上的来源、实际版本和状态。
func (p recallPlan) open(fields []recallField, primary recallField, out map[string]any) error {
	if p.q.Path != "" {
		out["path"] = p.q.Path
		primary = fields[0]
	}
	switch {
	case p.q.Structure:
		p.describe(fields, out)
	case p.re != nil:
		h := p.find(fields)
		out["found"], out["match_count"] = h.count > 0, h.count
		out["matches"], out["segments"] = h.positions, h.segments
		p.page(h.count, out)
	case len(p.q.Ranges) > 0:
		return readRanges(primary.path, primary.text, p.q.Ranges, out)
	default:
		text, err := readRecallText(primary.text, p.q.Offset, p.q.Length, out)
		if err != nil {
			return err
		}
		out["content"] = text
	}
	return nil
}

// 列表与打开后共用同一个字段目录。第一个字段是直接阅读的默认原文。
// 只纳入本条记录自身的内容，来源编号指向的记录不在这里递归展开。
func (r recallRecord) fields() []recallField {
	switch r.Kind {
	case "work":
		path := "/result"
		if r.Status == "failed" || r.Status == "waiting_budget" {
			path = "/error"
		}
		return []recallField{textField(path, r.body), textField("/instruction", r.Title), textField("/reason", r.Reason), textField("/status", r.Status), textField("/kind", r.WorkKind)}
	case "whiteboard":
		return []recallField{textField("/content", r.body), textField("/title", r.Title), textField("/phase", r.Phase), textField("/status", r.Status)}
	case "artifact":
		return []recallField{textField("/content", r.body), textField("/title", r.Title)}
	case recallContextKind:
		fields := []recallField{textField("/body", r.body)}
		if r.Context.Reason != "" {
			fields = append(fields, textField("/reason", r.Context.Reason))
		}
		if r.Context.TimeScope != "" {
			fields = append(fields, textField("/time_scope", r.Context.TimeScope))
		}
		return fields
	case "message":
		fields := []recallField{textField("/body", r.body)}
		if r.question != "" {
			fields = append(fields, jsonField("/question", r.question))
		}
		if r.card != "" {
			fields = append(fields, jsonField("/card", r.card))
		}
		return fields
	}
	return []recallField{textField("/body", r.body)}
}

func previewText(s string, length int) string {
	if length < 0 {
		return s
	}
	if length == 0 {
		length = 200
	}
	for i := range s {
		if length == 0 {
			return s[:i]
		}
		length--
	}
	return s
}

// 选择字段之后再搜索和排序，避免同一记录的其他字段干扰限定范围的语义搜索。
func (p recallPlan) candidates(rows []recallRecord) []recallRecord {
	selected := rows[:0]
	for _, r := range rows {
		fields, err := selectRecallFields(r.fields(), p.q.Path)
		if err != nil {
			continue
		}
		r.Path = p.q.Path
		if r.Path != "" {
			r.body = fields[0].text
			n := utf8.RuneCountInString(r.body)
			r.TotalChars = &n
		}
		if p.re != nil {
			hits := p.find(fields)
			if len(hits.positions) == 0 {
				continue
			}
			hit := hits.positions[0]
			r.Path, r.Position, r.Match = hit.Path, &hit.Start, hits.segments[0].Content
			r.TotalChars = &hits.totalChars
		}
		selected = append(selected, r)
	}
	return selected
}
