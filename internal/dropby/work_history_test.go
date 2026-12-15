package dropby

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"
)

// 从真人消息进入控制解释，使用真实存储与权限；模型替身只负责已经确认的语义。
// 语义识别本身另在真实模型验收中跑，不能用此测试宣称所有自然语言都能识别。
func controlStep(t *testing.T, s *Store, c Conversation, text string, control Control) (Conversation, Work) {
	t.Helper()
	if err := s.AddUserMessage(userMessage(c, text), time.Hour); err != nil {
		t.Fatal(err)
	}
	c, _ = s.Conversation(c.ID)
	w := latestChatWork(t, s, c.ID)
	e := NewEngine(s, modelFunc(func(context.Context, []ChatMessage, []ToolDefinition, bool) (ChatMessage, error) {
		return jsonReply(control), nil
	}), testConfig())
	if err := e.applyControl(context.Background(), c, w, control); err != nil {
		t.Fatal(err)
	}
	c, _ = s.Conversation(c.ID)
	w, _ = s.ReadWork(c.ID, w.ID)
	return c, w
}

func TestExplicitFirstSpeakerScopeDoesNotMuteOtherTopics(t *testing.T) {
	// 顺序要求作为用户原话保留，不翻译成全体成员的轮流发言规则。
	s, c, m := groupWithMembers(t, 2)
	c, w := controlStep(t, s, c, "A 先说，其他人先别说", Control{})
	e := NewEngine(s, nil, testConfig())
	for _, member := range m {
		input, err := e.contextFor(c, member, w)
		if err != nil || !strings.Contains(asJSON(input["latest_messages"]), "A 先说") || strings.Contains(asJSON(input["trigger"]), "first_speakers") {
			t.Fatalf("原指示丢失或变成统一排序规则: %v", err)
		}
	}
}

func TestLegacyWorkRootIsMigratedForCancellation(t *testing.T) {
	// 模拟升级前只有 root_id 的真实后续。迁移不应让这些旧任务成为取消范围外的孤儿。
	s, c, m := fixture(t)
	root := addWork(t, s, c, m, "chat")
	child := addWork(t, s, c, m, "research")
	if _, err := s.db.Exec(`UPDATE work SET root_id=?,parent_id='' WHERE id=?`, root.ID, child.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.initWorkHistory(); err != nil {
		t.Fatal(err)
	}
	child, err := s.ReadWork(c.ID, child.ID)
	if err != nil || child.ParentID != root.ID {
		t.Fatalf("旧工作来源没有迁移: %+v %v", child, err)
	}
	if err := s.Guard(c.ID, c.Revision, func(tx *sql.Tx) error { return stopWorkFamily(tx, c.ID, root.ID) }); err != nil {
		t.Fatal(err)
	}
	child, _ = s.ReadWork(c.ID, child.ID)
	if child.Status != "stopped" {
		t.Fatal("旧版后续仍能在事项取消后运行")
	}
}
