package dropby

import (
	"slices"
	"strings"
	"testing"
)

func TestSearchMatchTextAndPronunciation(t *testing.T) {
	// 输入里可能只有几个词、漏字或记错的读音。逐个取出位置对应的原文，
	// 验证列表高亮和跳转不会收到拼音长度、字节长度或搜索词本身。
	tests := []struct {
		query, text string
		initials    bool
		want        string
	}{
		{"  grok mvp  ", "🎉 发布 MVP 的 Grok 演示", false, "MVP|Grok"},
		{"豆芽素面", "三点半的豆芽，和四类人的素面", false, "豆芽|素面"},
		{"素面豆芽", "三点半的豆芽，和四类人的素面", false, "豆芽|素面"},
		{"最后一局投降", "最后一局，不许投降", false, "最后一局|投降"},
		{"八卦群", "八卦闲聊群", true, "八卦|群"},
		{"朝霞 云海", "云海。前面谈天气的一些文字。朝霞和云海。", false, "朝霞|云海"},
		{"元旦 迪斯尼", "元旦去哪里？\n香港\n迪士尼等公园", false, "元旦|迪士尼"},
		{"元蛋 迪斯尼", "元旦去哪里？\n香港\n迪士尼等公园", false, "元旦|迪士尼"},
		{"备用散", "🎒记得带备用伞", false, "备用伞"},
		{"平凡之鹿", "朴树《平凡之路》", false, "平凡之路"},
		{"良夜", "梁野", true, "梁野"},
		{"林之薇", "林知微", true, "林知微"},
		{"linzhiwei", "林知微", false, "林知微"},
		{"lin zhi wei", "林知微", false, "林知微"},
		{"LZW", "林知微", true, "林知微"},
		{"陈望", "程望", true, "程望"},
		{"chenwang", "程望", true, "程望"},
		{"西安", "🗺️西安", false, "西安"},
		{"fanxing", "繁星", false, "繁星"},
		{"fanxin", "繁星", false, "繁星"},
		{"zhuanwan", "车子转弯", false, "转弯"},
		{"zuanwang", "车子转弯", false, "转弯"},
		{"lianguo", "一连过了三天", false, "连过"},
		{"前端 网站 产品", "产品和网站像前端", false, "产品|网站|前端"},
	}
	for _, tc := range tests {
		t.Run(tc.query, func(t *testing.T) {
			score, hits := compileSearch(tc.query).match(tc.text, tc.initials)
			source := []rune(tc.text)
			var parts []string
			prev := 0
			for _, h := range hits {
				if h.Start < prev || h.End <= h.Start || h.End > len(source) {
					t.Fatalf("原文 %q 命中范围无效 %+v", tc.text, hits)
				}
				parts = append(parts, string(source[h.Start:h.End]))
				prev = h.End
			}
			if score <= 0 || strings.Join(parts, "|") != tc.want {
				t.Errorf("原文 %q 命中 %q，得分 %d，期望 %q", tc.text, parts, score, tc.want)
			}
		})
	}
}

func TestSearchMatchOverlappingKeywords(t *testing.T) {
	// 一个词可能包含另一个词，也可能只共用首尾的几个字。每个词都命中时
	// 应得到紧邻的分数，且高亮仅覆盖一次原文，不能重复或截掉较长的词。
	for _, tc := range []struct {
		query, text string
		want        searchSpan
	}{
		{"Go Golang", "Golang 后端", searchSpan{0, 6}},
		{"Redis redis-py", "redis-py 5.2.1", searchSpan{0, 8}},
		{"北京 北京大学", "北京大学", searchSpan{0, 4}},
		{"半导体 导体材料", "半导体材料", searchSpan{0, 5}},
		{"材料 半导体材料 导体", "📌半导体材料", searchSpan{1, 6}},
	} {
		score, hits := compileSearch(tc.query).match(tc.text, false)
		if score != searchLiteral+100 || !slices.Equal(hits, []searchSpan{tc.want}) {
			t.Errorf("%q 搜索 %q 得分 %d，范围 %+v，期望无间距且范围为 %+v", tc.query, tc.text, score, hits, tc.want)
		}
	}

	// 两处都有重叠命中，第二处离第三个关键词更近。不能简单把负间距截成零，
	// 否则两处会被误判为同样紧密，定位也会错误地停在第一处。
	text := "北京大学今年招生。今天，北京大学正招生"
	score, hits := compileSearch("北京 北京大学 招生").match(text, false)
	want := []searchSpan{{12, 16}, {17, 19}}
	sameGap, _ := compileSearch("北京大学 招生").match(text, false)
	if score != sameGap || !slices.Equal(hits, want) {
		t.Errorf("重叠词得分 %d，范围 %+v，期望与不含重复部分的查询同分 %d 且命中 %+v", score, hits, sameGap, want)
	}
}

func TestSearchMatchRejectsUnrelatedWords(t *testing.T) {
	// 单个字、半个音节、正文中碰巧相同的首字母、长文中几个零散的字
	// 都不应把用户带到无关的位置。多个明确关键词也不能缺词。
	for _, tc := range [][2]string{
		{"  ", "正文"},
		{"程", "城市"},
		{"A城", "一座城"},
		{"lzw", "林知微"},
		{"linzh", "林知微"},
		{"lin zhi wei", "online 讨论一支乐队和一位歌手"},
		{"lin zhi wei", "森林里有只松鼠，微风吹来"},
		{"西安", "先"},
		{"云海 落日", "清晨云海"},
		{"苹果树", "树下有苹果"},
		{"苹果树", "苹果" + strings.Repeat("味道不错", 60) + "树"},
	} {
		score, hits := compileSearch(tc[0]).match(tc[1], false)
		if score != 0 || len(hits) != 0 {
			t.Errorf("%q 不应命中 %q，得分 %d，范围 %+v", tc[0], tc[1], score, hits)
		}
	}
}

func TestSearchMatchRankingAndClosestPassage(t *testing.T) {
	// 多处命中时选择最接近的一组，不能跳到文首偶然出现的同一个词。
	q := compileSearch("花园 小路")
	closeScore, got := q.match("花园还有许多故事。🌿花园的小路", false)
	if want := []searchSpan{{10, 12}, {13, 15}}; !slices.Equal(got, want) {
		t.Fatalf("位置 %+v，期望 %+v", got, want)
	}
	exact, _ := q.match("花园 小路", false)
	far, _ := q.match("花园还有许多故事。🌿小路", false)
	same, _ := q.match("花园和小鹿", false)
	near, _ := q.match("花园和小路", false)
	if !(exact > closeScore && closeScore > far && far > same && same > 0 && near == closeScore) {
		t.Fatalf("全文 %d，紧邻 %d，分散 %d，同音 %d，同样间距 %d", exact, closeScore, far, same, near)
	}
	name := compileSearch("陈望")
	homophone, _ := name.match("晨望", true)
	similar, _ := name.match("程望", true)
	if !(homophone > similar && similar > 0) {
		t.Fatalf("同音 %d，近音 %d", homophone, similar)
	}
}

// 用约三十万字、多条聊天和长文本模拟一次搜索，计时排除测试数据准备。
func BenchmarkSearchMatch(b *testing.B) {
	text := strings.Repeat("出发前，在清晨空荡的街道上听见第一班车的声音。", 13)
	docs := slices.Repeat([]string{text}, 1000)
	docs[len(docs)-1] += "元旦去迪士尼等公园。"
	for _, query := range []string{"第一班车", "元蛋 迪斯尼", "linzhiwei", "元旦公园"} {
		b.Run(query, func(b *testing.B) {
			q := compileSearch(query)
			for b.Loop() {
				for _, doc := range docs {
					q.match(doc, false)
				}
			}
		})
	}
}
