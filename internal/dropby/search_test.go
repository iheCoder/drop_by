package dropby

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"testing"
)

func readSearch(t *testing.T, h http.Handler, q, filter string, offset int) ([]searchHit, int) {
	t.Helper()
	path := fmt.Sprintf("/api/search?q=%s&type=%s&offset=%d", url.QueryEscape(q), filter, offset)
	var page struct {
		Results []searchHit
		Total   int
	}
	if err := json.Unmarshal(requestChat(t, h, "GET", path, "", 200).Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	return page.Results, page.Total
}

func TestGlobalSearchResults(t *testing.T) {
	// 相同词可以出现在朋友名、群成员、消息和产物里。先比较匹配度，
	// 名字完整命中应排在碰巧提到名字的长消息之前，所有类型都要能单独浏览。
	s, c, m := fixture(t)
	h := NewHandler(NewEngine(s, nil, testConfig()))
	poll, chain := userMessage(c, "元旦去哪玩"), userMessage(c, "阿苇的歌单")
	poll.Card = &ChatCard{Kind: "poll", Options: []string{"迪士尼", "冰雪大世界"}, Reveal: "暗号红枫"}
	chain.Card = &ChatCard{Kind: "chain", Entries: []CardEntry{{ActorID: m.ID, Text: "朴树《平凡之路》"}}}
	hidden := Message{ID: "budget_hidden", AuthorID: "system", Body: "旧提示", ConversationID: c.ID, CreatedAt: now()}
	old := userMessage(c, "阿苇！🎵 [海边的**灯塔**](https://example.org/lighthouse) 亮起来了")
	if err := s.Guard(c.ID, c.Revision, func(tx *sql.Tx) error {
		for _, msg := range []Message{poll, chain, hidden, old} {
			if err := insertMessage(tx, msg); err != nil {
				return err
			}
		}
		for i := range 80 {
			if err := insertMessage(tx, userMessage(c, fmt.Sprintf("夜幕 %d", i))); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	hits, total := readSearch(t, h, "阿苇", "", 0)
	if total != 4 || hits[0].Type != "friend" || hits[0].ID != m.ID {
		t.Fatalf("综合排序 %+v", hits)
	}
	for _, tc := range []struct{ query, filter, id, field, key, text string }{
		{"原始材料", "friend", m.ID, "profile", "", "原始材料"},
		{"阿苇", "chat", c.ID, "member", m.ID, "阿苇"},
		{"灯塔", "message", old.ID, "body", "", "灯塔"},
		{"lighthouse", "message", old.ID, "url", "https://example.org/lighthouse", "lighthouse"},
		{"元蛋 迪斯尼", "product", poll.ID, "option", "0", "迪士尼"},
		{"平凡之鹿", "product", chain.ID, "entry", m.ID, "平凡之路"},
	} {
		hits, total = readSearch(t, h, tc.query, tc.filter, 0)
		if total != 1 || hits[0].ID != tc.id || hits[0].Type != tc.filter || len(hits[0].Targets) == 0 {
			t.Fatalf("%s 缺少命中 %+v", tc.query, hits)
		}
		hit := hits[0]
		if v := hit.Targets[len(hit.Targets)-1]; v.Field != tc.field || v.Key != tc.key || v.Text != tc.text {
			t.Fatalf("%s 落点错误 %+v", tc.query, hit)
		}
	}
	// 空关键词按时间分页。卡片只算一次，隐藏提示不参与，也不能提前看到答案。
	if hits, total = readSearch(t, h, "", "message", 60); total != 81 || len(hits) != 21 || hits[20].ID != old.ID {
		t.Fatalf("分页 %d %+v", total, hits)
	}
	if _, total = readSearch(t, h, "", "product", 0); total != 2 {
		t.Fatalf("产物数 %d", total)
	}
	if hits, total = readSearch(t, h, "暗号红枫", "", 0); total != 0 {
		t.Fatalf("未投票提前看到结果 %+v", hits)
	}
	requestChat(t, h, "PUT", "/api/conversations/"+c.ID+"/messages/"+poll.ID+"/card-entry", `{"option":1}`, 200)
	if hits, total = readSearch(t, h, "暗号红枫", "", 0); total != 1 || hits[0].Targets[0].Field != "reveal" {
		t.Fatalf("投票后未找到结果 %+v", hits)
	}
}

func TestGlobalSearchArtifactVersions(t *testing.T) {
	// 同时有共同作品、跨版重写和只分享第一版的个人作品。只有聊天成果架里
	// 能回读的版本可以入选，不能因为作者公开了某一版就暴露后来的个人草稿。
	s, c, m := fixture(t)
	h := NewHandler(NewEngine(s, nil, testConfig()))
	work := addWork(t, s, c, m, "research")
	if err := s.Guard(c.ID, c.Revision, func(tx *sql.Tx) error {
		for _, a := range []Artifact{
			{ID: "article", ConversationID: c.ID, Title: "随笔", Content: "海浪。\n\n🎈暮色里，海**浪**与晨钟。", Version: 1, Format: "markdown"},
			{ID: "article", ConversationID: c.ID, Title: "随笔", Content: "<style>隐形样式</style><script>无效脚本</script><p hidden>隐形段落</p><a href=\"https://example.org/invisible\" hidden>隐藏链接</a><p>最新的<em>潮汐</em></p>", Version: 2, Format: "html"},
			{ID: "own", Title: "自己的作品", Content: "共享原文", Version: 1, Format: "markdown"},
			{ID: "own", Title: "自己的作品", Content: "未公开的手稿", Version: 2, Format: "markdown"},
		} {
			a.MemberID = m.ID
			a.CreatedAt = now()
			if err := insertArtifact(tx, a); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	run := ToolRun{ID: newID("tool"), WorkID: work.ID, MemberID: m.ID, Name: "save_artifact", Status: "succeeded", Result: `{"artifact_id":"own","version":1}`, CreatedAt: now()}
	if err := s.RecordTool(run); err != nil {
		t.Fatal(err)
	}
	shared := Message{ID: newID("msg"), AuthorID: m.ID, ConversationID: c.ID, Body: "来看看", Evidence: []string{run.ID}, CreatedAt: now()}
	if err := s.Publish(shared, c.Revision); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		query, id string
		version   int
	}{
		{"随笔", "article", 2}, {"最新的潮汐", "article", 2}, {"海浪 晨钟", "article", 1}, {"共享原文", "own", 1},
	} {
		hits, total := readSearch(t, h, tc.query, "product", 0)
		if total != 1 || hits[0].Room != c.ID || hits[0].ID != tc.id || hits[0].Version != tc.version {
			t.Fatalf("版本不符 %s %+v", tc.query, hits)
		}
		if tc.query == "海浪 晨钟" && (hits[0].Targets[0].After != "与晨钟。" || hits[0].Targets[0].Offset != 9) {
			t.Fatalf("没有定位到第二处海浪 %+v", hits[0])
		}
	}
	for _, q := range []string{"隐形样式", "无效脚本", "隐形段落", "invisible", "未公开的手稿"} {
		if hits, total := readSearch(t, h, q, "", 0); total != 0 {
			t.Fatalf("错误地返回了 %s %+v", q, hits)
		}
	}
}

// 可选问题关闭后，已经消失的快捷选项不能继续充当命中位置。
func TestSearchOpenChoicesAndCardAttachments(t *testing.T) {
	msg := Message{Question: &Question{Text: "何时见面", Options: []string{"午后", "傍晚"}}, QuestionStatus: "open"}
	q := compileSearch("傍晚")
	if h := messageSearchDocument(msg).match(q, false); len(h.Targets) != 1 || h.Targets[0].Field != "choice" || h.Targets[0].Key != "1" {
		t.Fatalf("缺少选项 %+v", h)
	}
	msg.QuestionStatus = "answered"
	if h := messageSearchDocument(msg).match(q, false); h.score != 0 {
		t.Fatal("已关闭的选项仍可搜索")
	}
	msg = Message{Body: "讨论安排", Card: &ChatCard{Kind: "poll"}, Images: []ChatImage{{Name: "邀请函.png"}}}
	if h := messageSearchDocument(msg).match(compileSearch("邀请函"), false); h.Type != "product" || len(h.Targets) != 1 || h.Targets[0].Field != "attachment" {
		t.Fatalf("卡片引用的附件丢失 %+v", h)
	}
}
