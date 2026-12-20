package dropby

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"drop_by/internal/dropby/tools/chat"
)

func archiveReq(method, path, body string) *http.Request {
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, "http://127.0.0.1:8090"+path, strings.NewReader(body))
	} else {
		r = httptest.NewRequest(method, "http://127.0.0.1:8090"+path, nil)
	}
	if method != http.MethodGet && method != http.MethodHead {
		r.Header.Set("Content-Type", "application/json")
	}
	r.RemoteAddr = "127.0.0.1:12345"
	return r
}

func TestArchiveGroupStopsWorkBlocksWakeupAndRestoresOnUnarchive(t *testing.T) {
	s, c, m := fixture(t)
	e := NewEngine(s, nil, testConfig())
	h := NewHandler(e)

	// 准备历史消息、运行中的工作与工具，以及已到期的自主探索时间。
	msg := userMessage(c, "一条历史消息")
	if err := s.Publish(msg, c.Revision); err != nil {
		t.Fatal(err)
	}
	w := addWork(t, s, c, m, "reply")
	toolCtx, doneTool := s.watchTool(context.Background(), w.ID)
	defer doneTool()
	if _, err := s.db.Exec(`UPDATE personal_activity SET next_at=? WHERE member_id=?`, time.Now().Add(-time.Minute).UnixMilli(), m.ID); err != nil {
		t.Fatal(err)
	}

	// 模拟该群及另一活跃群各自有登记中的执行上下文；归档只取消本群执行，不影响其他群。
	otherGroup, err := s.CreateConversation("另一活跃群", "group", []string{m.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	roomCtx, roomCancel := context.WithCancel(context.Background())
	defer roomCancel()
	otherCtx, otherCancel := context.WithCancel(context.Background())
	defer otherCancel()
	e.mu.Lock()
	e.running[c.ID] = &runningWork{id: w.ID, room: c.ID, kind: "reply", cancel: roomCancel}
	e.running[otherGroup.ID] = &runningWork{id: newID("work"), room: otherGroup.ID, kind: "reply", cancel: otherCancel}
	e.mu.Unlock()

	// 归档群聊。
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, archiveReq(http.MethodPatch, "/api/conversations/"+c.ID+"/archive", `{"archived":true}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("归档群聊失败: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var archived Conversation
	if err := json.Unmarshal(rec.Body.Bytes(), &archived); err != nil {
		t.Fatal(err)
	}
	if !archived.Archived() || archived.Revision <= c.Revision {
		t.Fatalf("归档状态或版本号未更新: %+v", archived)
	}

	// 进行中的工具与本群执行上下文都被取消，另一活跃群的执行不受影响。
	select {
	case <-toolCtx.Done():
	default:
		t.Fatal("归档群聊后，进行中的工具未被取消")
	}
	select {
	case <-roomCtx.Done():
	default:
		t.Fatal("归档群聊后，本群登记中的执行上下文未被取消")
	}
	select {
	case <-otherCtx.Done():
		t.Fatal("归档群聊不应取消其他活跃群的执行上下文")
	default:
	}
	var status string
	if err := s.db.QueryRow(`SELECT status FROM work WHERE id=?`, w.ID).Scan(&status); err != nil || status != "stopped" {
		t.Fatalf("归档后工作应已停止: status=%q err=%v", status, err)
	}
	var msgCount int
	if err := s.db.QueryRow(`SELECT count(*) FROM messages WHERE conversation_id=?`, c.ID).Scan(&msgCount); err != nil || msgCount != 1 {
		t.Fatalf("归档不应删除历史消息: count=%d err=%v", msgCount, err)
	}

	// 成员的个人活动目标房间列表不得包含已归档群（只剩另一活跃群）。
	rooms, err := s.memberRooms(m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rooms) != 1 || rooms[0].ID != otherGroup.ID {
		t.Fatalf("已归档群不应出现在成员可进入的聊天列表中: %+v", rooms)
	}

	// 跨群发送普通消息、提问卡均在共用 publishMessage 事务中被拦截，且不写入消息或唤醒新任务。
	box := &Toolbox{Store: s, Config: testConfig(), Hub: e.Hub}
	if _, err := box.sendMessage(context.Background(), otherGroup, m, w, newID("msg"), chat.SendArgs{
		ConversationID: archived.ID,
		Messages:       []string{"我还想说一句"},
	}); err == nil {
		t.Fatal("AI 工具不应能向已归档群发送消息")
	}
	if _, err := box.chatCard(context.Background(), otherGroup, m, w, newID("msg"), cardArgs{
		Kind:           "question",
		ConversationID: archived.ID,
		Text:           "要继续讨论吗？",
		Options:        []string{"要", "不要"},
	}); err == nil {
		t.Fatal("AI 工具不应能向已归档群发送提问卡")
	}
	var pendingAfter int
	if err := s.db.QueryRow(`SELECT count(*) FROM work WHERE conversation_id=? AND status='pending'`, c.ID).Scan(&pendingAfter); err != nil || pendingAfter != 0 {
		t.Fatalf("提问卡/发消息被拦后不应新增待执行任务: count=%d err=%v", pendingAfter, err)
	}
	if err := s.db.QueryRow(`SELECT count(*) FROM messages WHERE conversation_id=?`, c.ID).Scan(&msgCount); err != nil || msgCount != 1 {
		t.Fatalf("被拦截后归档群不应新增消息: count=%d err=%v", msgCount, err)
	}

	// 模拟归档与真人发消息并发撞车：直接进入写入事务 addUserMessage 也必须被拒绝。
	if err := s.AddUserMessage(userMessage(archived, "并发穿插消息"), time.Hour); err == nil {
		t.Fatal("并发写入事务中向已归档群发消息应被拒绝")
	}

	// 若成员仅剩已归档群，自主探索也不得调度该成员。
	if _, err := e.SetGroupArchived(otherGroup.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := s.ScheduleExploration(); err != nil {
		t.Fatal(err)
	}
	var exploreWork int
	if err := s.db.QueryRow(`SELECT count(*) FROM work WHERE member_id=? AND kind='explore'`, m.ID).Scan(&exploreWork); err != nil || exploreWork != 0 {
		t.Fatalf("仅剩已归档群时不应调度自主探索: count=%d err=%v", exploreWork, err)
	}

	// 已归档群聊必须仍可正常打开查阅历史消息。
	readRec := httptest.NewRecorder()
	h.ServeHTTP(readRec, archiveReq(http.MethodGet, "/api/conversations/"+c.ID+"?activity=paged", ""))
	if readRec.Code != http.StatusOK {
		t.Fatalf("打开已归档群聊应返回 200，实际 %d body=%s", readRec.Code, readRec.Body.String())
	}

	// 真人发消息与编辑群聊均被拦截。
	sendRec := httptest.NewRecorder()
	h.ServeHTTP(sendRec, archiveReq(http.MethodPost, "/api/conversations/"+c.ID+"/messages", `{"body":"你好"}`))
	if sendRec.Code != http.StatusConflict {
		t.Fatalf("向已归档群发消息应返回 409，实际 %d body=%s", sendRec.Code, sendRec.Body.String())
	}
	editRec := httptest.NewRecorder()
	h.ServeHTTP(editRec, archiveReq(http.MethodPatch, "/api/conversations/"+c.ID, `{"name":"改名","member_ids":["member_wei"],"revision":`+string(rune('0'+archived.Revision))+`}`))
	if editRec.Code != http.StatusBadRequest {
		t.Fatalf("编辑已归档群应返回 400，实际 %d body=%s", editRec.Code, editRec.Body.String())
	}

	// 私聊不支持归档。
	direct, err := s.CreateConversation(m.Name, "direct", []string{m.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	directRec := httptest.NewRecorder()
	h.ServeHTTP(directRec, archiveReq(http.MethodPatch, "/api/conversations/"+direct.ID+"/archive", `{"archived":true}`))
	if directRec.Code != http.StatusBadRequest {
		t.Fatalf("归档私聊应返回 400，实际 %d body=%s", directRec.Code, directRec.Body.String())
	}

	// 取消归档后，恢复可见并可正常发消息。
	unarchiveRec := httptest.NewRecorder()
	h.ServeHTTP(unarchiveRec, archiveReq(http.MethodPatch, "/api/conversations/"+c.ID+"/archive", `{"archived":false}`))
	if unarchiveRec.Code != http.StatusOK {
		t.Fatalf("取消归档失败: status=%d body=%s", unarchiveRec.Code, unarchiveRec.Body.String())
	}
	var restored Conversation
	if err := json.Unmarshal(unarchiveRec.Body.Bytes(), &restored); err != nil {
		t.Fatal(err)
	}
	if restored.Archived() {
		t.Fatalf("取消归档后 archived_at 应为空: %+v", restored)
	}
	sendRec2 := httptest.NewRecorder()
	h.ServeHTTP(sendRec2, archiveReq(http.MethodPost, "/api/conversations/"+c.ID+"/messages", `{"body":"我回来了"}`))
	if sendRec2.Code != http.StatusCreated && sendRec2.Code != http.StatusOK {
		t.Fatalf("取消归档后应能正常发消息，实际 %d body=%s", sendRec2.Code, sendRec2.Body.String())
	}
}
