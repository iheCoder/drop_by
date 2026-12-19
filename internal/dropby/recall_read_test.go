package dropby

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// 同一个词分散在六类内部资料的不同字段。通过真实工具执行，先查列表、再按 ID 复查，
// 最后用返回的字段路径与字符位置读回原词。短消息和工作结果无需先看结构。
func TestRecallMixedRecordsAndCoordinates(t *testing.T) {
	s, c, m := fixture(t)
	e := NewEngine(s, nil, testConfig())
	w := addWork(t, s, c, m, "research")
	other, err := s.CreateConversation("另一次聊天", "direct", []string{m.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	const token = "云帆+7"
	msg := userMessage(other, "🧭从南门走，口令是"+token)
	if err = s.Publish(msg, other.Revision); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec("UPDATE work SET status='done',reason=?,result='交付了三份校样' WHERE id=?", "核对"+token, w.ID); err != nil {
		t.Fatal(err)
	}
	saveTestExperience(t, e.Tools, c, m, w, memoryWrite{Body: "约定的标记叫" + token})
	if _, err = s.AddUserUnderstanding(t.Context(), "我喜欢"+token, true, UserUnderstandingTiming{}); err != nil {
		t.Fatal(err)
	}
	b := boardCall(t, e, c, m, w, map[string]any{"action": "create", "title": "共享计划", "content": "旧稿"})
	boardCall(t, e, c, m, w, map[string]any{"action": "edit", "id": b.ID, "version": 1, "status": "等待" + token})
	openingTool(t, e, c, m, w, toolCall("save_artifact", map[string]string{"title": "手记" + token, "content": "不含标记的校样"}))
	run := func(args map[string]any) json.RawMessage { return openingTool(t, e, c, m, w, toolCall("recall", args)) }
	var page struct{ Records []recallRecord }
	raw := run(map[string]any{"keyword": []string{"不存在的词", token}})
	if json.Unmarshal(raw, &page) != nil || len(page.Records) != 6 {
		t.Fatal(string(raw))
	}
	// 后台与成员共用同一组检索参数，整理者没有自己的成员 ID。
	// 六种命中都应能按编号回读，尤其是个人经历和真实工作记录。
	ctx := context.WithValue(t.Context(), modelSceneKey{}, sceneUserMemory)
	review := userMemoryReviewWindow{engine: e}
	lookup := func(args map[string]any) string {
		t.Helper()
		raw, err := review.recall(ctx, toolCall("recall", args))
		if err != nil || strings.Contains(raw, "\"error\"") {
			t.Fatal(raw, err)
		}
		return raw
	}
	mixed := lookup(map[string]any{"keyword": token})
	for _, r := range page.Records {
		if !strings.Contains(mixed, r.ID) || !strings.Contains(lookup(map[string]any{"id": r.ID}), r.ID) {
			t.Fatal(r, mixed)
		}
	}

	for _, record := range page.Records {
		if record.Position == nil || !strings.Contains(record.Match, token) {
			t.Fatal(record)
		}
		var match struct{ Matches []recallPosition }
		raw = run(map[string]any{"id": record.ID, "keyword": token})
		if json.Unmarshal(raw, &match) != nil || len(match.Matches) != 1 || match.Matches[0].Path != record.Path || match.Matches[0].Start != *record.Position {
			t.Fatal(record, string(raw))
		}
		text := run(map[string]any{"id": record.ID, "path": record.Path, "offset": *record.Position, "length": 4})
		if !strings.Contains(string(text), `"content":"云帆+7"`) {
			t.Fatal(string(text))
		}
	}
	for _, tc := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"types": []string{"message"}, "conversation_id": other.ID, "member_id": "user"}, msg.Body},
		{map[string]any{"id": w.ID}, "交付了三份校样"},
		{map[string]any{"work_kind": []string{"research"}, "status": "done"}, "交付了三份校样"},
		{map[string]any{"work_id": w.ID}, "不含标记的校样"},
		{map[string]any{"types": []string{"memory"}}, "约定的标记叫" + token},
		{map[string]any{"types": []string{"user_context"}}, "我喜欢" + token},
		{map[string]any{"id": b.ID, "history": true, "version": 1, "keyword": "旧稿"}, `"version":2`},
	} {
		raw := run(tc.args)
		if !strings.Contains(string(raw), tc.want) || strings.Contains(string(raw), `"structure"`) {
			t.Fatal(tc.args, string(raw))
		}
	}
}

// 同样一份带中文和换行的长文，分别作为聊天消息和工具结果中的数组元素。
// 区间用字符坐标，翻页用匹配序号，完整读取只出现一份原文。
func TestRecallDocumentOperations(t *testing.T) {
	s, c, m := fixture(t)
	e := NewEngine(s, nil, testConfig())
	w := addWork(t, s, c, m, "research")
	text := strings.Repeat("☀", 5000) + strings.Repeat("站点🙂\n", 100) + "尾注"
	msg := userMessage(c, text)
	if err := s.Publish(msg, c.Revision); err != nil {
		t.Fatal(err)
	}
	log := ToolRun{ID: newID("tool"), WorkID: w.ID, MemberID: m.ID, ConversationID: c.ID, CreatedAt: now(), Status: "failed", Name: "save_artifact", Arguments: json.RawMessage(`{"content":"站点"}`), Result: asJSON(map[string]any{"pages": []any{"导言", map[string]string{"文/本~": text}}})}
	if err := s.RecordTool(log); err != nil {
		t.Fatal(err)
	}
	type output struct {
		Content  string
		Matches  []recallPosition
		Segments []recallSegment
		Next     int  `json:"next_offset"`
		More     bool `json:"has_more"`
		Total    int  `json:"match_count"`
	}
	for _, tc := range []struct{ name, id, path string }{{"recall", msg.ID, "/body"}, {"external_recall", log.ID, "/result/pages/1/文~1本~0"}} {
		run := func(args map[string]any) output {
			t.Helper()
			args["id"], args["path"] = tc.id, tc.path
			raw := openingTool(t, e, c, m, w, toolCall(tc.name, args))
			var o output
			if err := json.Unmarshal(raw, &o); err != nil {
				t.Fatal(err)
			}
			return o
		}
		if o := run(map[string]any{}); len([]rune(o.Content)) != 3000 || !o.More || o.Next != 3000 {
			t.Fatal("默认页", tc.name)
		}
		if o := run(map[string]any{"offset": -6, "length": -1}); o.Content != "站点🙂\n尾注" {
			t.Fatal(tc.name, o)
		}
		o := run(map[string]any{"keyword": "站点", "limit": 3, "length": 2})
		if o.Total != 100 || len(o.Matches) != 3 || o.Next != 3 || !o.More || o.Matches[0].Start != 5000 {
			t.Fatal(tc.name, o)
		}
		o = run(map[string]any{"pattern": "(?m)^站点", "ranges": [][]int{{5000, 5100}, {5050, -1}}, "limit": 5, "offset": o.Next, "length": 2})
		if o.Total != 100 || len(o.Matches) != 5 || o.Matches[0].Start != 5012 || o.Next != 8 || len(o.Segments) != 5 {
			t.Fatal(tc.name, o)
		}
		o = run(map[string]any{"keyword": "站点", "ranges": [][]int{{5012, 5014}, {5396, -1}}})
		if o.Total != 2 || o.Matches[1].Start != 5396 {
			t.Fatal(tc.name, o)
		}
		o = run(map[string]any{"ranges": [][]int{{5012, 5014}, {5400, -1}}})
		if len(o.Segments) != 2 || o.Segments[0].Content != "站点" || o.Segments[1].Content != "尾注" {
			t.Fatal(tc.name, o)
		}
		o = run(map[string]any{"keyword": "站点", "limit": -1, "length": -1})
		if len(o.Matches) != 100 || len(o.Segments) != 1 || o.Segments[0].Content != text || o.More {
			t.Fatal("全文或匹配位置丢失", tc.name)
		}
	}
	// 同一次调用中，入参一处、结果一百处。只选择结果时，第一处应直接定位到解码后的字段。
	run := func(args map[string]any) string {
		return string(openingTool(t, e, c, m, w, toolCall("external_recall", args)))
	}
	if got := run(map[string]any{"id": log.ID, "keyword": "站点"}); !strings.Contains(got, `"match_count":101`) {
		t.Fatal(got)
	}
	if got := run(map[string]any{"id": log.ID, "structure": true, "path": "/result/pages", "offset": 1, "limit": 1}); !strings.Contains(got, `"path":"/result/pages/1"`) || strings.Contains(got, "站点") {
		t.Fatal(got)
	}
	if got := run(map[string]any{"tools": []string{log.Name}, "status": "failed", "path": "/result", "pattern": "站点🙂"}); !strings.Contains(got, `"position":5000`) || !strings.Contains(got, "/result/pages/1/文~1本~0") {
		t.Fatal(got)
	}
	if got := run(map[string]any{"id": log.ID, "path": "/arguments", "keyword": "站点"}); !strings.Contains(got, `"match_count":1,`) || strings.Contains(got, "☀") {
		t.Fatal(got)
	}
}

// 同一页既有大段短消息，也有不断新增的调用日志。验证显式要读的内容不会被
// 默认的同批预览重新截短，翻页能排除刚刚产生的查询日志。
func TestRecallDeliveryAndLogPaging(t *testing.T) {
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "chat")
	e := NewEngine(s, nil, testConfig())
	for i := 0; i < 16; i++ {
		if err := s.Publish(userMessage(c, strings.Repeat("原", 399)+"尾"), c.Revision); err != nil {
			t.Fatal(err)
		}
	}
	call := toolCall("recall", map[string]any{"types": []string{"message"}, "limit": 16, "length": 400})
	raw, err := e.Tools.Execute(t.Context(), c, m, w, call)
	if err != nil {
		t.Fatal(err)
	}
	out := []ChatMessage{{Role: "tool", Content: raw}}
	presentRecallBatch([]ToolCall{call}, out)
	if strings.Count(out[0].Content, "原尾") != 16 {
		t.Fatal("指定的 16 条原文未完整交付")
	}
	for _, id := range []string{"page_old", "page_new"} {
		err := s.RecordTool(ToolRun{ID: id, MemberID: m.ID, WorkID: w.ID, ConversationID: c.ID, CreatedAt: now(), Name: "sample", Status: "unconfirmed", Arguments: json.RawMessage(`{"值":"🙂","键/一":"内容"}`), Result: "[ERROR] 样本缺失"})
		if err != nil {
			t.Fatal(err)
		}
	}
	run := func(args map[string]any) json.RawMessage {
		return openingTool(t, e, c, m, w, toolCall("external_recall", args))
	}
	var first struct {
		End  string `json:"end_time"`
		Next int    `json:"next_offset"`
	}
	page := run(map[string]any{"keyword": "样本缺失", "limit": 1})
	if json.Unmarshal(page, &first) != nil || first.End == "" || first.Next != 1 || !strings.Contains(string(page), "page_new") {
		t.Fatal(string(page))
	}
	second := run(map[string]any{"keyword": "样本缺失", "limit": 1, "end_time": first.End, "offset": first.Next})
	if !strings.Contains(string(second), "page_old") || strings.Contains(string(second), "page_new") {
		t.Fatal(string(second))
	}
	// 已做过的查询确实可以找回。对键名的命中相对于整个 JSON，需能准确回到带中文和表情的原文。
	if got := run(map[string]any{"tools": []string{"external_recall"}, "keyword": "样本缺失"}); !strings.Contains(string(got), "external_recall") {
		t.Fatal(string(got))
	}
	var keys struct{ Matches []recallPosition }
	got := run(map[string]any{"id": "page_old", "keyword": "键/一"})
	if json.Unmarshal(got, &keys) != nil || len(keys.Matches) != 1 {
		t.Fatal(string(got))
	}
	k := keys.Matches[0]
	if part := run(map[string]any{"id": "page_old", "path": k.Path, "offset": k.Start, "length": k.End - k.Start}); !strings.Contains(string(part), `"content":"键/一"`) {
		t.Fatal(string(part))
	}
	// 有冲突的操作必须给出可修正的错误，不能悄悄忽略其中一个。
	for _, bad := range []map[string]any{{"keyword": "词", "pattern": "."}, {"id": "page_old", "ranges": [][]int{{1, 3}}, "length": 2}, {"structure": true}, {"pattern": "["}, {"id": "page_old", "path": "/result", "ranges": [][]int{{2}}}} {
		result, err := e.Tools.Execute(t.Context(), c, m, w, toolCall("external_recall", bad))
		if err != nil || !strings.Contains(result, `"status":"failed"`) {
			t.Fatal(bad, result, err)
		}
	}
}

// 数据库中的 UTC 时间会省掉末尾零，.12 秒发生在 .1 秒之后。两边都要先返回较晚的一项。
func TestRecallTimeOrderAcrossFractionalPrecision(t *testing.T) {
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "chat")
	e := NewEngine(s, nil, testConfig())
	for _, frac := range []string{"1", "12"} {
		stamp := "2026-12-10T00:00:00." + frac + "Z"
		if _, err := s.db.Exec("UPDATE work SET created_at=? WHERE id=?", stamp, w.ID); err != nil {
			t.Fatal(err)
		}
		if err := s.RecordTool(ToolRun{ID: "log_" + frac, WorkID: w.ID, MemberID: m.ID, ConversationID: c.ID, CreatedAt: stamp, Name: "sample", Arguments: json.RawMessage("{}"), Status: "succeeded", Result: "{}"}); err != nil {
			t.Fatal(err)
		}
		w = addWork(t, s, c, m, "chat")
	}
	for _, name := range []string{"recall", "external_recall"} {
		args := map[string]any{"limit": 1, "end_time": "2026-12-10T08:00:00.12+08:00"}
		if name == "recall" {
			args["types"] = []string{"work"}
		} else {
			args["tools"] = []string{"sample"}
		}
		raw := openingTool(t, e, c, m, w, toolCall(name, args))
		if !strings.Contains(string(raw), `"created_at":"2026-12-10T00:00:00.12Z"`) {
			t.Fatal(name, string(raw))
		}
	}
}
