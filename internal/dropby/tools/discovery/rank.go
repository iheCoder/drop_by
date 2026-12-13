package discovery

import (
	"cmp"
	"context"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Document 只收当前场景可见的目录信息。Details 可含参数名、参数说明等，
// 这样即使工具本身只叫「发消息」，也能从用法中找到嵌入视频的能力。
type Document struct {
	ID, Name, Description, Details string
	Aliases                        []string
}

type Query struct {
	Text  string
	Hints []string
}

// Rank 返回 docs 的下标。原话和每条假想技能描述分别检索，最后轮流取候选。
// semantic 按相关性从高到低返回同一批文档的下标，传 nil 时只查词法。
// 语义不可用时整次回退到词法排序，连同错误一起交付，让调用者能够说明降级。
func Rank(ctx context.Context, docs []Document, q Query, semantic func(context.Context, string, []Document) ([]int, error)) ([]int, error) {
	if err := ctx.Err(); err != nil || len(docs) == 0 {
		return nil, err
	}
	var queries []string
	for _, text := range append([]string{q.Text}, q.Hints...) {
		if text = strings.TrimSpace(text); text != "" && !slices.Contains(queries, text) {
			queries = append(queries, text)
		}
	}
	if len(queries) == 0 {
		order := make([]int, len(docs))
		for i := range docs {
			order[i] = i
		}
		return order, nil
	}

	var semanticErr error
	vectors := make([][]int, len(queries))
	if semantic != nil {
		for i, query := range queries {
			vectors[i], semanticErr = semantic(ctx, query, docs)
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if semanticErr != nil {
				clear(vectors)
				break
			}
		}
	}

	index := buildIndex(docs)
	lanes := make([][]int, len(queries))
	for i, query := range queries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		lanes[i] = fuse(docs, query, index.search(query), vectors[i])
	}
	// 同名的工具和技能仍可各自出现。同一条记录被多种说法命中只占一个位置。
	var result []int
	seen := make([]bool, len(docs))
	for rank := range docs {
		for _, lane := range lanes {
			if rank < len(lane) && !seen[lane[rank]] {
				seen[lane[rank]] = true
				result = append(result, lane[rank])
			}
		}
	}
	return result, semanticErr
}

// BM25 的词频分和向量相似度不能直接相加。RRF 只合并两路名次，
// 使用常见的平滑常数 60，不限制候选数。完整标识、名称或别名命中优先。
func fuse(docs []Document, query string, lexical, semantic []int) []int {
	scores := make([]float64, len(docs))
	for _, lane := range [][]int{lexical, semantic} {
		for rank, i := range lane {
			scores[i] += 1 / float64(60+rank+1)
		}
	}
	key := strings.TrimPrefix(query, "/")
	if key == "" {
		return byScore(scores)
	}
	for i, d := range docs {
		switch {
		case strings.EqualFold(key, d.ID):
			scores[i] += 3
		case strings.EqualFold(key, d.Name):
			scores[i] += 2
		case slices.ContainsFunc(d.Aliases, func(s string) bool { return strings.EqualFold(key, s) }):
			scores[i]++
		}
	}
	return byScore(scores)
}

var (
	han        = regexp.MustCompile(`\p{Han}+`)
	identifier = regexp.MustCompile(`[\p{Latin}\p{N}]+(?:[-_][\p{Latin}\p{N}]+)+`)
)

// 连续汉字按相邻两字检索，英文和参数名按词拆分。额外为单字查询建索引，
// 不让长句里每个单独的「的」「了」都参与投票。中英文直接相连也各自成词。
func terms(text string, document bool) []string {
	text = strings.ToLower(text)
	out := strings.FieldsFunc(text, func(r rune) bool {
		return unicode.Is(unicode.Han, r) || !(unicode.IsLetter(r) || unicode.IsDigit(r))
	})
	// reply_to 可用 reply 查到，同时保留整个标识，区别于自然语言中的 reply to。
	out = append(out, identifier.FindAllString(text, -1)...)
	for _, run := range han.FindAllString(text, -1) {
		chars := []rune(run)
		for i, r := range chars {
			if document || len(chars) == 1 {
				out = append(out, string(r))
			}
			if i > 0 {
				out = append(out, string(chars[i-1:i+1]))
			}
		}
	}
	return out
}

type lexicalIndex struct {
	frequency map[string]map[int]int
	length    []int
	average   float64
}

func buildIndex(docs []Document) lexicalIndex {
	idx := lexicalIndex{frequency: map[string]map[int]int{}, length: make([]int, len(docs))}
	total := 0
	for i, d := range docs {
		raw := strings.Join([]string{d.Name, strings.Join(d.Aliases, " "), d.Description, d.Details}, " ")
		words := terms(raw, true)
		idx.length[i] = len(words)
		total += len(words)
		for _, word := range words {
			if idx.frequency[word] == nil {
				idx.frequency[word] = map[int]int{}
			}
			idx.frequency[word][i]++
		}
	}
	idx.average = float64(total) / float64(len(docs))
	return idx
}

// 同一次检索的各个子目标共用词频统计。
func (idx lexicalIndex) search(query string) []int {
	// 参数说明比技能标题长很多，适度降低文档长度对匹配分的影响。
	const k1, b = 1.2, 0.5
	scores := make([]float64, len(idx.length))
	words := terms(query, false)
	slices.Sort(words)
	for _, word := range slices.Compact(words) {
		hits := idx.frequency[word]
		idf := math.Log(1 + (float64(len(scores)-len(hits))+0.5)/(float64(len(hits))+0.5))
		for i, count := range hits {
			tf := float64(count)
			norm := 1 - b + b*float64(idx.length[i])/idx.average
			scores[i] += idf * tf * (k1 + 1) / (tf + k1*norm)
		}
	}
	return byScore(scores)
}

// 先按原目录顺序收集正分候选，同分时保持该顺序，避免翻页时因 map 遍历顺序变化漏项或重复。
func byScore(scores []float64) []int {
	var order []int
	for i, score := range scores {
		if score > 0 {
			order = append(order, i)
		}
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(scores[b], scores[a]) })
	return order
}
