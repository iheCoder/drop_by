package dropby

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// 同一调用恢复时，已落库气泡保留原记录。回执、聊天历史和整理后的行动都按气泡区分，
// 即使两条正文完全相同，也不能把其中一条合并或再发一遍。
func TestSendMessageBatchReplay(t *testing.T) {
	s, room, m := fixture(t)
	engine := NewEngine(s, nil, testConfig())
	work := addWork(t, s, room, m, "chat")
	source := userMessage(room, "你怎么看？")
	if err := s.Publish(source, room.Revision); err != nil {
		t.Fatal(err)
	}
	work.SourceID = source.ID
	bodies := []string{"先说我的判断。", "这个细节让我改了主意。", "这个细节让我改了主意。"}
	call := toolCall("send_message", map[string]any{"messages": bodies, "reply_to": source.ID})
	first := sentMessageID(work, m, call)
	run := "tool_" + first[4:]
	if err := s.RecordTool(ToolRun{ID: run, CallID: call.ID, WorkID: work.ID, MemberID: m.ID, ConversationID: room.ID,
		Name: "send_message", Arguments: json.RawMessage(call.Function.Arguments), Status: "running", CreatedAt: now()}); err != nil {
		t.Fatal(err)
	}
	if err := s.Publish(Message{ID: first, ConversationID: room.ID, AuthorID: m.ID, ReplyTo: source.ID, Body: bodies[0], CreatedAt: now()}, room.Revision); err != nil {
		t.Fatal(err)
	}
	before, err := s.Messages(room.ID, 0, -1)
	if err != nil || len(before) != 2 {
		t.Fatal(before, err)
	}
	for range 2 {
		raw, err := engine.Tools.Execute(t.Context(), room, m, work, call)
		var receipt struct {
			Status string
			Result sendReceipt
		}
		if err != nil || json.Unmarshal([]byte(raw), &receipt) != nil || receipt.Status != "succeeded" {
			t.Fatal(raw, err)
		}
		rows, err := s.Messages(room.ID, 0, -1)
		if err != nil || len(rows) != 4 || rows[1].Seq != before[1].Seq {
			t.Fatal("重放增加了气泡，或替换了第一条", rows, err)
		}
		ids := make([]string, 0, len(bodies))
		for i, msg := range rows[1:] {
			if msg.Body != bodies[i] || msg.ReplyTo != source.ID {
				t.Fatal("正文顺序或回复关联错误", msg)
			}
			ids = append(ids, msg.ID)
		}
		if !slices.Equal(ids, receipt.Result.MessageIDs) {
			t.Fatal("回执没有对应每个气泡", receipt)
		}
		organized, err := s.organizedChatAction(work, m.ID, nil)
		if err != nil || !strings.Contains(organized.Content, asJSON(ids)) {
			t.Fatal("整理遗漏了发出的消息", organized, err)
		}
	}

	// 整批已提交但进程没来得及写工具回执。若有新现场，恢复只读入实际消息，
	// 给下一次模型请求配回完整回执，再由成员决定是否补充。
	if _, err := s.db.Exec(`UPDATE tool_runs SET status='running',result='' WHERE id=?`, run); err != nil {
		t.Fatal(err)
	}
	history, err := engine.resumeReceipts([]ChatMessage{{Role: "assistant", ToolCalls: []ToolCall{call}}}, work, m)
	if err != nil || len(sentContextMessages(history)) != len(bodies) {
		t.Fatal("恢复窗口没有确认完整一批", history, err)
	}
}

// 历史调用能回读，仍使用旧字段发起的新调用则不能发布气泡。
func TestNewSendRequiresMessages(t *testing.T) {
	s, c, m := fixture(t)
	e := NewEngine(s, nil, testConfig())
	w := addWork(t, s, c, m, "chat")
	raw, err := e.Tools.Execute(t.Context(), c, m, w, toolCall("send_message", map[string]string{"message": "旧格式新调用"}))
	var receipt struct{ Status string }
	if err != nil || json.Unmarshal([]byte(raw), &receipt) != nil || receipt.Status != "failed" {
		t.Fatal("旧字段仍能发起新发送", raw, err)
	}
	if rows, err := s.Messages(c.ID, 0, -1); err != nil || len(rows) != 0 {
		t.Fatal("旧字段产生了消息", rows, err)
	}
}
