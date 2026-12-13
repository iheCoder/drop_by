package discovery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestRankLexical(t *testing.T) {
	// 两个相似技能共用品牌词，两个工具都涉及聊天。核对细分用途和参数里的能力。
	docs := []Document{
		{ID: "skill:google-drive-comments", Name: "google-drive-comments", Description: "Read and reply to comments in Google Drive"},
		{ID: "skill:google-drive", Name: "google-drive", Aliases: []string{"云盘"}, Description: "Find files in Google Drive"},
		{ID: "tool:read_conversation", Name: "read_conversation", Description: "查看自己所在聊天的信息和最近消息。"},
		{ID: "tool:send_message", Name: "send_message", Description: "可发送多条聊天消息。", Details: "reply_to 将视频或音频地址单独放一行即可嵌入播放器。"},
	}
	for _, tc := range []struct {
		text string
		want []int
	}{
		{"查找Google Drive里的files", []int{1, 0}},
		{"google drive COMMENTS", []int{0, 1}},
		{"在云盘里找原文", []int{1}},
		{"查看最近消息", []int{2, 3}},
		{"直接把刚才那个视频放到我们的聊天里面吧。", []int{3, 2}},
		{"reply_to", []int{3, 0}},
		{"盘", []int{1}},
		{"重建星云", nil},
		{"   ", []int{0, 1, 2, 3}},
	} {
		got, err := Rank(t.Context(), docs, Query{Text: tc.text}, nil)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%q 排序 %v, %v，期望 %v", tc.text, got, err, tc.want)
		}
	}
}

func TestRankExactAndHybrid(t *testing.T) {
	// 两路各自第一名不同。未点名时两路同时靠前的候选胜出；
	// 即使名称、别名在语义排序中最后，也不能让近邻挤掉它。
	docs := []Document{
		{ID: "tool:translate", Name: "translate", Description: "翻译", Aliases: []string{"多语种"}},
		{ID: "skill:translate", Name: "translate", Description: "翻译和润色长文"},
		{ID: "skill:rewrite", Name: "rewrite", Aliases: []string{"长文润色"}, Description: "润色译稿"},
		{ID: "skill:other", Name: "other", Description: "写作"},
	}
	semantic := func(context.Context, string, []Document) ([]int, error) {
		return []int{2, 1, 3, 0}, nil
	}
	for _, tc := range []struct {
		text string
		want int
	}{
		{"翻译", 1},
		{"TOOL:translate", 0},
		{"/translate", 1},
		{"skill:translate", 1},
		{"用更好的措辞", 2},
		{"other", 3},
		{"长文润色", 2},
		{"多语种", 0},
	} {
		got, err := Rank(t.Context(), docs, Query{Text: tc.text}, semantic)
		if err != nil || len(got) != len(docs) || got[0] != tc.want {
			t.Errorf("%q 排序 %v, %v，期望第一名 %d", tc.text, got, err, tc.want)
		}
	}
}

func TestRankMultiIntentAndFallback(t *testing.T) {
	docs := []Document{
		{Name: "read_conversation", Description: "获取先前的聊天附件"},
		{Name: "send_message", Description: "在聊天中插入图片"},
		{Name: "save_artifact", Description: "保存作品"},
		{Name: "style", Description: "修饰图片"},
		{Name: "unrelated", Description: "投票"},
	}
	// 保留原句，分别检索两个子目标。后一次编码失败时，前面的语义偏好也不能残留。
	q := Query{Text: "保存作品", Hints: []string{"获取先前的聊天附件", "在聊天中插入图片", " ", "保存作品"}}
	failure := errors.New("编码不可用")
	var requests []string
	got, err := Rank(t.Context(), docs, q, func(_ context.Context, text string, candidates []Document) ([]int, error) {
		if len(candidates) != len(docs) {
			t.Fatalf("语义检索只收到了 %d 条", len(candidates))
		}
		requests = append(requests, text)
		if text == q.Hints[1] {
			return nil, failure
		}
		return []int{4, 3, 2, 1, 0}, nil
	})
	if !errors.Is(err, failure) || !slices.Equal(requests, []string{q.Text, q.Hints[0], q.Hints[1]}) || !slices.Equal(got, []int{2, 0, 1, 3}) {
		t.Fatalf("请求 %v，降级后 %v, %v", requests, got, err)
	}

	// 取消有独立含义，不能继续走词法并伪装成成功搜索。
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	got, err = Rank(ctx, docs, q, func(context.Context, string, []Document) ([]int, error) {
		cancel()
		return nil, failure
	})
	if got != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("取消后仍返回 %v, %v", got, err)
	}
}

func TestRankStableAcrossLargeCatalog(t *testing.T) {
	// 同名、同分且来源不同。大目录不能在排序层悄悄截断，说明尾部也可检索。
	docs := make([]Document, 201)
	want := make([]int, len(docs))
	for i := range docs {
		docs[i] = Document{ID: fmt.Sprint(i), Name: "index", Details: strings.Repeat("context ", 100) + "分页原文"}
		want[i] = i
	}
	for range 3 {
		got, err := Rank(t.Context(), docs, Query{Hints: []string{"分页原文", "index"}}, nil)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("同分顺序 %v, %v", got, err)
		}
	}
}
