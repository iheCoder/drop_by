package dropby

import (
	"strings"
	"testing"
)

func TestWebCitationsDelivery(t *testing.T) {
	s, c, m := fixture(t)
	e := NewEngine(s, nil, testConfig())
	w := addWork(t, s, c, m, "chat")
	// 两个成员在同一工作中遇到同一编号，不能把别人的网址用作本人的引用。
	const marker = "citeturn463139search0turn463139search1"
	record := func(member, first string) {
		raw := asJSON(map[string]any{"provider": "openai", "results": []any{
			map[string]string{"snippet": "citeturn463139search0 材料", "url": first},
			map[string]string{"snippet": "citeturn463139search1 其他内容 citeturn463139search0", "url": "https://models.example/a(b)"},
		}})
		if err := s.RecordTool(ToolRun{ID: newID("tool"), MemberID: member, WorkID: w.ID, ConversationID: c.ID, Name: "web", Status: "succeeded", Result: raw, CreatedAt: now()}); err != nil {
			t.Fatal(err)
		}
	}
	record(m.ID, "https://a.example/q3")
	record("another", "https://wrong.example/")
	// 旧气泡仍保留原文。新发送走真实工具，包括首条不带引用的批量发送。
	old := Message{ID: newID("msg"), AuthorID: m.ID, ConversationID: c.ID, workID: w.ID, Body: "旧" + marker, CreatedAt: now()}
	if err := s.Publish(old, c.Revision); err != nil {
		t.Fatal(err)
	}
	run := func(call ToolCall) string {
		raw, err := e.Tools.Execute(t.Context(), c, m, w, call)
		if err != nil || !strings.Contains(raw, "succeeded") {
			t.Fatal(raw, err)
		}
		return raw
	}
	check := func(text string) {
		if strings.Contains(text, "") || strings.Contains(text, "wrong.example") || !strings.Contains(text, "https://a.example/q3") || !strings.Contains(text, "https://models.example/a%28b%29") {
			t.Fatalf("未正确交付网页链接 %s", text)
		}
	}
	call := toolCall("send_message", map[string]any{"messages": []string{"看这里", "新" + marker}})
	check(run(call))
	check(run(call))
	check(run(toolCall("read_conversation", map[string]string{"conversation_id": c.ID})))
	msgs, err := s.Messages(c.ID, 0, -1)
	if err != nil || len(msgs) != 3 {
		t.Fatal(len(msgs), err)
	}
	check(msgs[0].Body)
	check(msgs[2].Body)
	var original, args string
	if err := s.db.QueryRow("select body from messages where id=?", old.ID).Scan(&original); err != nil || original != old.Body {
		t.Fatal("旧消息被改写", err)
	}
	if err := s.db.QueryRow("select arguments from tool_runs where call_id=?", call.ID).Scan(&args); err != nil || !strings.Contains(args, marker) {
		t.Fatal("原始调用丢失", err)
	}
	// 缺失、歧义或非网页地址不能得到错误的可点击链接。
	bad := linksFromResults(asJSON([][]map[string]string{{{"snippet": "citeturn463139search0", "url": "javascript:void(0)"}}}))
	if got := bad.render(marker); strings.Contains(got, "") || strings.Contains(got, "](") {
		t.Fatal(got)
	}
}
