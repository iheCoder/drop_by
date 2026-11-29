package dropby

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

// 人为占用本次调用的前 16 位。新调用须延长，两个气泡均使用最终分配的号。
// 重开数据库后模拟回执丢失，恢复只能认领这次发送，不能复用碰撞记录或重复发言。
func TestShortToolIDCollisionAndRestart(t *testing.T) {
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "chat")
	call := toolCall("send_message", map[string]any{"messages": []string{"第一条", "第二条"}})
	hash := callDigest(w.ID, m.ID, call.ID)
	occupied := "tool_" + hash[:16]
	if err := s.RecordTool(ToolRun{ID: occupied, WorkID: w.ID, MemberID: m.ID, CallID: "different-origin", ConversationID: c.ID, Name: "search", Status: "succeeded", Result: `{"older":true}`, CreatedAt: now()}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(s.path)
	s.Close()
	active, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer active.Close()
	e := NewEngine(active, nil, testConfig())
	raw, err := e.Tools.Execute(t.Context(), c, m, w, call)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		ID     string `json:"tool_run_id"`
		Result sendReceipt
	}
	if err = json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	base := "msg_" + hash[:20]
	if result.ID != "tool_"+hash[:20] || len(result.Result.MessageIDs) != 2 || result.Result.MessageIDs[0] != base || result.Result.MessageIDs[1] != base+"_2" {
		t.Fatal(raw)
	}
	if _, err = active.db.Exec("UPDATE tool_runs SET status='running',result='' WHERE id=?", result.ID); err != nil {
		t.Fatal(err)
	}
	active.Close()
	reopened, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	e = NewEngine(reopened, nil, testConfig())
	history, err := e.resumeReceipts([]ChatMessage{{Role: "assistant", ToolCalls: []ToolCall{call}}}, w, m)
	if err != nil || len(sentContextMessages(history)) != 2 {
		t.Fatal(history, err)
	}
	if _, err = e.Tools.Execute(t.Context(), c, m, w, call); err != nil {
		t.Fatal(err)
	}
	rows, err := reopened.Messages(c.ID, 0, -1)
	if err != nil || len(rows) != 2 {
		t.Fatal(rows, err)
	}
	var prior string
	if err = reopened.db.QueryRow("SELECT result FROM tool_runs WHERE id=?", occupied).Scan(&prior); err != nil || prior != `{"older":true}` {
		t.Fatal(prior, err)
	}
}
