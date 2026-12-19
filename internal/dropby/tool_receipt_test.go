package dropby

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// 个人探索跨天恢复。旧断点只有调用开始时间，新工具确实执行并返回错误。
// 从模拟供应商收到的正式请求核对两者，再从工具原件和重复调用核对同一时间。
func TestToolReceiptTimesReachModelOnResume(t *testing.T) {
	s, _, member := fixture(t)
	room, err := s.personalConversation(member.ID)
	if err != nil {
		t.Fatal(err)
	}
	work := addWork(t, s, room, member, "explore")
	oldCall := toolCall("search", map[string]string{"query": "老照片"})
	old := ToolRun{
		ID: "tool_old_search", WorkID: work.ID, MemberID: member.ID, CallID: oldCall.ID,
		Name: oldCall.Function.Name, Arguments: json.RawMessage(oldCall.Function.Arguments),
		Status: "failed", CreatedAt: "2026-10-10T08:30:00Z",
		Result: `{"status":"not_sent","previous_budget_rejection":"当时可用额度不足","reason":"上次额度不足，受阻的那次请求没有发出；请按当前情况重新决定。"}`,
	}
	if err := s.RecordTool(old); err != nil {
		t.Fatal(err)
	}
	legacy := asJSON(map[string]any{"tool_run_id": old.ID, "status": old.Status, "result": json.RawMessage(old.Result)})
	if err := s.saveAction(actionCheckpoint{ID: newID("msg"), WorkID: work.ID, MemberID: member.ID, Messages: []ChatMessage{
		{Role: "system", Content: "个人探索"},
		{Role: "assistant", ToolCalls: []ToolCall{oldCall}},
		{Role: "tool", ToolCallID: oldCall.ID, Content: legacy},
	}}); err != nil {
		t.Fatal(err)
	}

	var generations atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/responses/input_tokens" {
			fmt.Fprint(w, `{"input_tokens":800}`)
			return
		}
		if r.URL.Path != "/responses" {
			t.Errorf("意外的请求路径 %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		var req struct {
			Input []struct {
				Type   string
				CallID string `json:"call_id"`
				Output json.RawMessage
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		turn := generations.Add(1)
		var oldSeen, freshSeen bool
		for _, item := range req.Input {
			if item.Type != "function_call_output" {
				continue
			}
			// Responses 会把带缓存标记的回执装进 input_text，其余回执直接传字符串。
			var output string
			if json.Unmarshal(item.Output, &output) != nil {
				var parts []struct{ Text string }
				if json.Unmarshal(item.Output, &parts) != nil || len(parts) != 1 {
					t.Errorf("无法读取工具回执 %s", item.CallID)
					continue
				}
				output = parts[0].Text
			}
			var receipt toolReceipt
			if err := json.Unmarshal([]byte(output), &receipt); err != nil {
				t.Error(err)
				continue
			}
			switch item.CallID {
			case oldCall.ID:
				oldSeen = receipt.StartedAt == old.CreatedAt && strings.Contains(output, "当时可用额度不足") &&
					!strings.Contains(output, "重新决定") && !strings.Contains(output, "failed_at")
			case "fresh_read":
				var started, failed string
				err := s.db.QueryRow(`SELECT created_at,json_extract(result,'$.failed_at') FROM tool_runs WHERE id=?`, receipt.ID).Scan(&started, &failed)
				var failure struct {
					FailedAt string `json:"failed_at"`
					Error    string
				}
				begin, startErr := time.Parse(time.RFC3339Nano, started)
				end, endErr := time.Parse(time.RFC3339Nano, failed)
				freshSeen = err == nil && startErr == nil && endErr == nil && !end.Before(begin) &&
					json.Unmarshal(receipt.Result, &failure) == nil && receipt.StartedAt == started && failure.FailedAt == failed && failure.Error != ""
			}
		}
		if !oldSeen || (turn == 2 && !freshSeen) {
			t.Errorf("第 %d 次模型请求的实际时间信息不完整：旧回执=%v 新回执=%v", turn, oldSeen, freshSeen)
		}
		if turn == 1 {
			fmt.Fprint(w, `{"status":"completed","output":[{"type":"function_call","name":"external_recall","call_id":"fresh_read","arguments":"{\"id\":\"missing\"}"}],"usage":{"input_tokens":800,"output_tokens":20}}`)
			return
		}
		fmt.Fprint(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"{\"outcome\":\"已看完\"}"}]}],"usage":{"input_tokens":800,"output_tokens":10}}`)
	}))
	defer server.Close()
	cfg := testConfig()
	cfg.setModelEndpoint(server.URL)
	engine := NewEngine(s, &HTTPModel{Config: cfg, Store: s, Client: server.Client()}, cfg)
	if _, err := engine.memberAction(t.Context(), room, member, work); err != nil || generations.Load() != 2 {
		t.Fatalf("探索没有走完两个模型回合：%v 次，%v", generations.Load(), err)
	}

	// 重放原调用读取的是原动作时间。按 ID 主动回读时仍可核对当时保存的完整原件。
	replayed, err := engine.Tools.Execute(t.Context(), room, member, work, oldCall)
	if err != nil || !strings.Contains(replayed, old.CreatedAt) || strings.Contains(replayed, "重新决定") {
		t.Fatalf("重放改变了历史回执：%s %v", replayed, err)
	}
	page, err := engine.Tools.perform(t.Context(), room, member, work, toolCall("external_recall", map[string]any{"id": old.ID, "path": "/result"}))
	if err != nil || page.(map[string]any)["created_at"] != old.CreatedAt || page.(map[string]any)["content"] != old.Result {
		t.Fatalf("原件回读改变了操作时间或内容：%v %v", page, err)
	}
}

// 大段错误正文可能在窗口里缩成来源链接。时间应留在链接上，和原件一致。
func TestToolFailureReferenceKeepsTimes(t *testing.T) {
	const start = "2026-10-10T08:30:00Z"
	const failed = "2026-10-10T08:32:00Z"
	run := ToolRun{ID: "tool_timed_error", Status: "failed", CreatedAt: start,
		Result: asJSON(map[string]string{"error": strings.Repeat("资料读取失败。", 100), "failed_at": failed})}
	ref := toolResultReference(asJSON(run.receipt()), "archived")
	var fields map[string]string
	if err := json.Unmarshal([]byte(ref), &fields); err != nil || fields["delivery"] != "archived" ||
		fields["started_at"] != start || fields["failed_at"] != failed {
		t.Fatal("折叠历史丢失了原始时刻", ref, err)
	}
}

// 已保存的正文足以继续探索，只有补查旧时间的 SELECT 出错。
func TestHistoricalTimeLookupIsOptional(t *testing.T) {
	s, _, m := fixture(t)
	room, err := s.personalConversation(m.ID)
	if err != nil {
		t.Fatal(err)
	}
	work := addWork(t, s, room, m, "explore")
	call := toolCall("recall", map[string]string{"id": work.ID})
	old := ToolRun{ID: "old_read", WorkID: work.ID, MemberID: m.ID, CallID: call.ID, Name: "recall", Arguments: json.RawMessage(call.Function.Arguments), Result: `{"error":"当时读取失败"}`, Status: "failed", CreatedAt: "2026-11-09T16:48:28Z"}
	if err = s.RecordTool(old); err != nil {
		t.Fatal(err)
	}
	message := asJSON(toolReceipt{ID: old.ID, Status: old.Status, Result: json.RawMessage(old.Result)})
	if err = s.saveAction(actionCheckpoint{ID: newID("msg"), WorkID: work.ID, MemberID: m.ID, Messages: []ChatMessage{{Role: "system", Content: "个人探索"}, {Role: "assistant", ToolCalls: []ToolCall{call}}, {Role: "tool", ToolCallID: call.ID, Content: message}}}); err != nil {
		t.Fatal(err)
	}
	_, err = s.db.Exec(`CREATE TEMP VIEW tool_runs AS SELECT rowid AS rowid,id,work_id,member_id,conversation_id,name,arguments,result,status,
		CASE WHEN id='old_read' THEN abs(-9223372036854775808) ELSE created_at END AS created_at,call_id,reread_at FROM main.tool_runs`)
	if err != nil {
		t.Fatal(err)
	}
	var seen int
	engine := NewEngine(s, modelFunc(func(_ context.Context, h []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		for _, m := range h {
			if m.Role == "tool" && m.Content == message {
				seen++
			}
		}
		return jsonReply(Outcome{Outcome: "完成"}), nil
	}), testConfig())
	engine.dispatch(t.Context())
	engine.wg.Wait()
	var status, detail string
	if err = s.db.QueryRow("SELECT status,result FROM work WHERE id=?", work.ID).Scan(&status, &detail); err != nil || status != "done" || seen != 1 {
		t.Fatalf("恢复失败 status=%s 旧结果交付=%d 工作记录=%s err=%v", status, seen, detail, err)
	}
}

// 调用登记后中断，恢复时确实读取了修改后的工作。再改一次原工作，验证之后的
// 重放使用同一结果和两个原时刻，而不会重新把新内容贴到昨天。
func TestInterruptedReadKeepsObservationTime(t *testing.T) {
	s, room, m := fixture(t)
	work := addWork(t, s, room, m, "chat")
	call := toolCall("recall", map[string]string{"id": work.ID})
	old := ToolRun{ID: "interrupted_read", WorkID: work.ID, MemberID: m.ID, ConversationID: room.ID, CallID: call.ID, Name: "recall", Arguments: json.RawMessage(call.Function.Arguments), Status: "running", CreatedAt: "2026-01-01T08:00:00Z"}
	if err := s.RecordTool(old); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("UPDATE work SET instruction='田野调查改到室内' WHERE id=?", work.ID); err != nil {
		t.Fatal(err)
	}
	e := NewEngine(s, nil, testConfig())
	before := time.Now()
	fresh, err := e.Tools.Execute(t.Context(), room, m, work, call)
	if err != nil {
		t.Fatal(err)
	}
	var receipt toolReceipt
	if err = json.Unmarshal([]byte(fresh), &receipt); err != nil {
		t.Fatal(err)
	}
	read, err := time.Parse(time.RFC3339Nano, receipt.RereadAt)
	if err != nil || read.Before(before) || read.After(time.Now()) || receipt.StartedAt != old.CreatedAt || !strings.Contains(string(receipt.Result), "田野调查改到室内") {
		t.Fatalf("重新读取的时间或内容不对: %s %v", fresh, err)
	}
	if _, err = s.db.Exec("UPDATE work SET instruction='又一次变更' WHERE id=?", work.ID); err != nil {
		t.Fatal(err)
	}
	replay, err := e.Tools.Execute(t.Context(), room, m, work, call)
	if err != nil || replay != fresh {
		t.Fatalf("已保存的回执发生变化: %s %v", replay, err)
	}
	original, err := e.Tools.perform(t.Context(), room, m, work, toolCall("external_recall", map[string]string{"id": old.ID}))
	if err != nil || original.(map[string]any)["reread_at"] != receipt.RereadAt {
		t.Fatal("原件缺少重新读取的时刻", err)
	}
}
