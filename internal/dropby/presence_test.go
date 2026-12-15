package dropby

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// 两个执行区间可以交叠。新接入的浏览器要拿到当前完整快照；旧操作结束或重复收尾
// 都只移除它自己。纯展示通知不能进入负责群聊调度的消息通道。
func TestPresenceStreamSnapshotAndIndependentCompletion(t *testing.T) {
	s, room, m := fixture(t)
	e := NewEngine(s, nil, testConfig())
	changes, release := e.Hub.Subscribe()
	defer release()
	personal := Activity{MemberID: m.ID, Kind: "explore", Label: "正在自由探索"}
	reading := Activity{MemberID: m.ID, ConversationID: room.ID, Kind: "read", Label: "正在读群里的新消息"}
	endPersonal, endRead := e.beginActivity(personal), e.beginActivity(reading)

	server := httptest.NewServer(NewHandler(e))
	defer server.Close()
	client := server.Client()
	client.Timeout = 4 * time.Second
	response, err := client.Get(server.URL + "/api/events")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	lines := bufio.NewScanner(response.Body)
	next := func() []Activity {
		t.Helper()
		for lines.Scan() {
			if lines.Text() != "event: presence" {
				continue
			}
			if !lines.Scan() {
				break
			}
			var active []Activity
			if err := json.Unmarshal([]byte(strings.TrimPrefix(lines.Text(), "data: ")), &active); err != nil {
				t.Fatal(err)
			}
			return active
		}
		t.Fatalf("未收到活动快照: %v", lines.Err())
		return nil
	}
	if active := next(); len(active) != 2 || !slices.Contains(active, personal) || !slices.Contains(active, reading) {
		t.Fatal(active)
	}
	endRead()
	endRead()
	if active := next(); !slices.Equal(active, []Activity{personal}) {
		t.Fatal(active)
	}
	endPersonal()
	if active := next(); len(active) != 0 {
		t.Fatal(active)
	}
	select {
	case change := <-changes:
		t.Fatalf("活动触发了消息通知 %q", change)
	default:
	}
}

// 使用真实的成员执行循环与工具入口。目标会话可以和发起行动的会话不同；
// 即使模型中断，或成员决定旁听，头像都要回到安静状态。
func TestPresenceUsesActualOperationAndDestination(t *testing.T) {
	s, group, m := fixture(t)
	direct, err := s.CreateConversation(m.Name, "direct", []string{m.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	cfg := testConfig()
	e := NewEngine(s, nil, cfg)
	for _, scene := range []struct {
		room Conversation
		work Work
		kind string
	}{{direct, Work{Kind: "chat"}, "think"}, {Conversation{Kind: "personal", MemberIDs: []string{m.ID}}, Work{Kind: "explore"}, "explore"}} {
		called := false
		stop := errors.New("验收时在模型执行中断开")
		e.Model = modelFunc(func(context.Context, []ChatMessage, []ToolDefinition, bool) (ChatMessage, error) {
			called = true
			active := e.currentActivities()
			if len(active) != 1 || active[0].Kind != scene.kind || active[0].ConversationID != scene.room.ID {
				t.Errorf("模型执行中 %v", active)
			}
			return ChatMessage{}, stop
		})
		_, err := e.act(t.Context(), scene.room, m, scene.work, "看看近况")
		if !called || !errors.Is(err, stop) || len(e.currentActivities()) != 0 {
			t.Fatal(called, err, e.currentActivities())
		}
	}
	e.Model = groupTestModel(func(context.Context, []ChatMessage, []ToolDefinition, bool) (ChatMessage, error) {
		active := e.currentActivities()
		if len(active) != 1 || active[0].Kind != "read" || active[0].ConversationID != group.ID {
			t.Fatal(active)
		}
		return jsonReply(map[string]bool{"join": false}), nil
	})
	if join, err := e.groupInterest(t.Context(), group, m, Work{}, 0, 0); err != nil || join || len(e.currentActivities()) != 0 {
		t.Fatal(join, err, e.currentActivities())
	}

	// 通过真工具执行读、写和普通工具，记录每个区间刚开始时的作用域。
	var started []Activity
	e.Tools.Activity = func(a Activity) func() { started = append(started, a); return e.beginActivity(a) }
	work := addWork(t, s, group, m, "chat")
	for _, step := range []struct {
		name, kind, dest string
		args             map[string]any
	}{
		{"read_conversation", "read", direct.ID, map[string]any{"conversation_id": direct.ID}},
		{"send_message", "reply", direct.ID, map[string]any{"conversation_id": direct.ID, "messages": []string{"刚才的想法，我单独发给你。"}}},
		{"schedule_work", "tools", group.ID, map[string]any{"action": "list"}},
	} {
		call := toolCall(step.name, step.args)
		out, err := e.Tools.Execute(t.Context(), group, m, work, call)
		if err != nil || len(started) != 1 || started[0].Kind != step.kind || started[0].ConversationID != step.dest || len(e.currentActivities()) != 0 {
			t.Fatal(step.name, started, out, err)
		}
		started = nil
	}
}
