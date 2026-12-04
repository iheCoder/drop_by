package dropby

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

// 用真实聊天库写入有先后次序的发言。整理器和用户界面在测试中走各自的
// 正常事务入口，既查最终档案，也查整理失败时能否重新消费同一批消息。
func memoryStoreMessage(t *testing.T, store *Store, room Conversation, body, at string) Message {
	t.Helper()
	m := userMessage(room, body)
	m.CreatedAt = at
	if err := store.AddUserMessage(m, time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRow("SELECT seq FROM messages WHERE id=?", m.ID).Scan(&m.Seq); err != nil {
		t.Fatal(err)
	}
	return m
}

func memoryStoreApply(t *testing.T, s *Store, m Message, changes ...UserMemoryChange) {
	t.Helper()
	snap, err := s.UserMemorySnapshot(t.Context(), m.ConversationID)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ApplyUserMemory(t.Context(), m.ConversationID, snap, m.Seq, changes); err != nil {
		t.Fatal(err)
	}
}

func memoryStoreRead(t *testing.T, s *Store, member string, at string) map[string]UserUnderstanding {
	t.Helper()
	asOf, err := time.Parse(time.RFC3339, at)
	if err != nil {
		t.Fatal(err)
	}
	items, err := s.UserUnderstandings(t.Context(), member, asOf)
	if err != nil {
		t.Fatal(err)
	}
	result := map[string]UserUnderstanding{}
	for _, u := range items {
		result[u.Body] = u
	}
	return result
}

func TestUserMemoryStoreConflictingSourcesShareOnlyConclusion(t *testing.T) {
	s, private, insider := fixture(t)
	outsider := Member{ID: "member_yu", Name: "小余", CreatedAt: now()}
	if err := s.AddMember(outsider); err != nil {
		t.Fatal(err)
	}
	group, err := s.CreateConversation("一起设计", "group", []string{insider.ID, outsider.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	first := memoryStoreMessage(t, s, private, "我想删掉末尾那句解释", "2026-02-10T19:00:00+08:00")
	second := memoryStoreMessage(t, s, group, "按钮上写报名就够了", "2026-02-11T09:00:00+08:00")
	literature := "觉得这篇小说的结尾多解释了一句"
	design := "报名按钮不用重复解释"
	memoryStoreApply(t, s, first, UserMemoryChange{Action: "upsert", Body: literature, Kind: "stated", SourceIDs: []string{first.ID}})
	memoryStoreApply(t, s, second, UserMemoryChange{Action: "upsert", Body: design, Kind: "stated", SourceIDs: []string{second.ID}})
	after := "2026-03-01T00:00:00Z"
	entries := memoryStoreRead(t, s, "", after)
	third := memoryStoreMessage(t, s, private, "我说的这两处都有重复", "2026-02-14T21:00:00+08:00")
	synthesis := "文字已经说明的事，可以省掉同义解释"
	memoryStoreApply(t, s, third, UserMemoryChange{Action: "upsert", Body: synthesis, Kind: "inferred", SourceIDs: []string{third.ID}, BasedOn: []string{entries[literature].ID, entries[design].ID}, Reason: "私聊中提到文学和按钮都重复"})
	seen := memoryStoreRead(t, s, outsider.ID, after)
	if len(seen) != 1 || seen[design].ID == "" {
		t.Fatalf("只参加群聊的成员不该知道私聊或综合判断: %+v", seen)
	}
	privateSeen := memoryStoreRead(t, s, insider.ID, after)
	point := privateSeen[synthesis]
	if len(privateSeen) != 3 || len(point.BasedOn) != 2 {
		t.Fatalf("参与两处聊天的成员应能看到全部依据: %+v", privateSeen)
	}

	// 本人只公开这一句；参与了一部分来源的人也不能读到修改理由里带出的私聊原话。
	if err := s.EditUserUnderstanding(t.Context(), point.ID, point.Revision, point.Body, true); err != nil {
		t.Fatal(err)
	}
	shared := memoryStoreRead(t, s, outsider.ID, after)[synthesis]
	if shared.ID == "" || shared.Reason != "" || len(shared.BasedOn)+len(shared.SourceIDs) != 0 || shared.ObservedAt != point.ObservedAt {
		t.Fatalf("分享暴露了来源或改变了确认时间: %+v", shared)
	}

	// 用户在私聊说明文学删句只是限字。旧综合结论及其分享授权失效，群内按钮反馈
	// 仍有独立依据。后台不能让陌生成员顺着过期的分享获取这次私聊的新解释。
	correction := memoryStoreMessage(t, s, private, "那次投稿限字，平常我不介意作者解释", "2026-02-23T14:00:00+08:00")
	memoryStoreApply(t, s, correction, UserMemoryChange{Action: "upsert", ID: entries[literature].ID, Kind: "stated", Body: "那次删句是为满足字数限制", SourceIDs: []string{correction.ID}})
	afterCorrection := memoryStoreRead(t, s, outsider.ID, after)
	if len(afterCorrection) != 1 || afterCorrection[design].ID == "" {
		t.Fatalf("失效结论未撤回或独立依据丢失: %+v", afterCorrection)
	}
}

func TestUserMemoryStoreTimeArchiveAndRevisionConflict(t *testing.T) {
	s, group, person := fixture(t)
	m := memoryStoreMessage(t, s, group, "我实习到本月底，都住在上海", "2026-01-03T23:00:00+08:00")
	end := "2026-02-01T00:00:00+08:00"
	place := "一月在上海实习"
	memoryStoreApply(t, s, m, UserMemoryChange{Action: "upsert", Body: place, Kind: "stated", SourceIDs: []string{m.ID}, TimeScope: "到本月底", ValidUntil: end})
	before := memoryStoreRead(t, s, person.ID, "2026-01-31T23:59:59+08:00")[place]
	after := memoryStoreRead(t, s, person.ID, end)[place]
	if before.Historical || !after.Historical || before.ObservedAt != after.ObservedAt {
		t.Fatalf("截止时间未生效: %+v -> %+v", before, after)
	}

	// 二月用户补充已经搬离。保留一月的生活经历，同时记录新地点；事后归档
	// 不构成用户在二月重新确认“目前还在上海”。
	move := memoryStoreMessage(t, s, group, "我离开上海了，这周搬到武汉", "2026-02-04T08:00:00+08:00")
	snap, err := s.UserMemorySnapshot(t.Context(), group.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddUserUnderstanding(t.Context(), "在研究无障碍设计", true); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyUserMemory(t.Context(), group.ID, snap, move.Seq, nil); !errors.Is(err, ErrUserMemoryConflict) {
		t.Fatalf("过期整理应该重读：%v", err)
	}
	fresh, err := s.UserMemorySnapshot(t.Context(), group.ID)
	if err != nil || fresh.Cursor != m.Seq {
		t.Fatalf("冲突时游标被移动：%+v %v", fresh, err)
	}
	memoryStoreApply(t, s, move, UserMemoryChange{Action: "archive", ID: before.ID, Reason: "本人已搬离", SourceIDs: []string{move.ID}},
		UserMemoryChange{Action: "upsert", Body: "二月初搬到武汉", Kind: "stated", SourceIDs: []string{move.ID}, TimeScope: "这周"})
	archived := memoryStoreRead(t, s, person.ID, "2026-02-15T00:00:00Z")[place]
	if !archived.Historical || archived.ObservedAt != before.ObservedAt || len(archived.SourceIDs) != 2 {
		t.Fatalf("过往生活被删或被伪装成现况: %+v", archived)
	}
	if err := s.ForgetUserUnderstanding(t.Context(), before.ID, before.Revision); !errors.Is(err, ErrUserMemoryConflict) {
		t.Fatalf("未拦截旧界面写入: %v", err)
	}
}

func TestUserMemoryStoreForgetPreventsRelearningAndPreservesIndependentFacts(t *testing.T) {
	s, room, m := fixture(t)
	grouped := memoryStoreMessage(t, s, room, "我住在海边也喜欢修自行车", "2026-01-01T00:00:00Z")
	memoryStoreApply(t, s, grouped,
		UserMemoryChange{Action: "upsert", Body: "住在海边", Kind: "stated", SourceIDs: []string{grouped.ID}},
		UserMemoryChange{Action: "upsert", Body: "喜欢修自行车", Kind: "stated", SourceIDs: []string{grouped.ID}})
	before := memoryStoreRead(t, s, m.ID, now())
	place := before["住在海边"]
	if err := s.ForgetUserUnderstanding(t.Context(), place.ID, place.Revision); err != nil {
		t.Fatal(err)
	}
	next := memoryStoreMessage(t, s, room, "修车里我最喜欢编轮", "2026-01-03T00:00:00Z")
	snap, err := s.UserMemorySnapshot(t.Context(), room.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(snap.BlockedSourceIDs, grouped.ID) {
		t.Fatal("旧原话仍可提供给整理者")
	}
	independent := UserMemoryChange{Action: "upsert", ID: before["喜欢修自行车"].ID, Body: "喜欢修自行车，尤其是编轮", Kind: "stated", SourceIDs: []string{grouped.ID, next.ID}}
	recreate := UserMemoryChange{Action: "upsert", Body: "曾说住在海边", Kind: "stated", SourceIDs: []string{grouped.ID}}
	if err = s.ApplyUserMemory(t.Context(), room.ID, snap, next.Seq, []UserMemoryChange{independent, recreate}); !errors.Is(err, ErrInvalidUserUnderstanding) {
		t.Fatalf("不能从旧证据恢复已遗忘的事实：%v", err)
	}
	check, err := s.UserMemorySnapshot(t.Context(), room.ID)
	if err != nil || check.Cursor != snap.Cursor || check.Epoch != snap.Epoch || check.Entries[0].Body != "喜欢修自行车" {
		t.Fatalf("部分失败时发生了写入：%+v %v", check, err)
	}
	memoryStoreApply(t, s, next, independent)
	after := memoryStoreRead(t, s, m.ID, now())
	if len(after) != 1 || after[independent.Body].Revision != 2 {
		t.Fatalf("同一句话中的独立爱好应该仍然可用并可以更新: %+v", after)
	}

	// 模型正在处理时真人修订，不给旧来源残留出一个自动写回的窗口。
	card := after[independent.Body]
	ctx := context.Background()
	if err := s.EditUserUnderstanding(ctx, card.ID, card.Revision, "目前只对折叠车感兴趣", false); err != nil {
		t.Fatal(err)
	}
	if got := memoryStoreRead(t, s, m.ID, now()); len(got) != 0 {
		t.Fatalf("本人私下改过的文字不能泄露给成员：%+v", got)
	}
}

func TestUserMemoryStoreShareDoesNotAuthorizeLaterRevision(t *testing.T) {
	s, room, person := fixture(t)
	other := Member{ID: "member_second", Name: "新人", CreatedAt: now()}
	if err := s.AddMember(other); err != nil {
		t.Fatal(err)
	}
	first := memoryStoreMessage(t, s, room, "最近对木工感兴趣", "2026-11-02T00:00:00Z")
	memoryStoreApply(t, s, first, UserMemoryChange{Action: "upsert", Body: "最近学木工", Kind: "stated", SourceIDs: []string{first.ID}, Cues: []string{"木工", "私聊来源里的名字", "木工"}})
	u := memoryStoreRead(t, s, person.ID, now())["最近学木工"]
	if err := s.EditUserUnderstanding(t.Context(), u.ID, u.Revision, u.Body, true); err != nil {
		t.Fatal(err)
	}
	if shared := memoryStoreRead(t, s, other.ID, now())[u.Body]; !slices.Equal(shared.Cues, []string{"木工"}) {
		t.Fatalf("共享条目的线索只能摘自已公开的文字: %+v", shared)
	}
	second := memoryStoreMessage(t, s, room, "主要为了给家人做一个柜子", "2026-12-01T00:00:00Z")
	memoryStoreApply(t, s, second, UserMemoryChange{Action: "upsert", ID: u.ID, Body: "为了家人而学木工", Kind: "stated", SourceIDs: []string{first.ID, second.ID}})
	if seen := memoryStoreRead(t, s, other.ID, now()); len(seen) != 0 {
		t.Fatalf("曾经分享旧正文，不等于授权公开以后的私下补充: %+v", seen)
	}
}

func TestUserMemoryStoreWithdrawnSynthesisNeedsNewEvidence(t *testing.T) {
	s, room, _ := fixture(t)
	noteA := memoryStoreMessage(t, s, room, "喜欢文章结尾少点重复", "2026-11-01T00:00:00Z")
	noteB := memoryStoreMessage(t, s, room, "这个界面按钮再说明一遍就重复了", "2026-11-02T00:00:00Z")
	// 同一批里先写综合判断，再写两个被它引用的新条目。
	memoryStoreApply(t, s, noteB,
		UserMemoryChange{Action: "upsert", Body: "喜欢一些场合少作重复解释", Kind: "inferred", BasedOn: []string{"小说", "设计"}},
		UserMemoryChange{Action: "upsert", LocalID: "小说", Body: "这篇文章结尾重复", Kind: "stated", SourceIDs: []string{noteA.ID}},
		UserMemoryChange{Action: "upsert", LocalID: "设计", Body: "觉得按钮说明重复", Kind: "stated", SourceIDs: []string{noteB.ID}})
	all := memoryStoreRead(t, s, "", now())
	derived := all["喜欢一些场合少作重复解释"]
	if len(derived.BasedOn) != 2 || slices.Contains(derived.BasedOn, "小说") {
		t.Fatalf("临时引用未正确解析: %+v", derived)
	}
	if err := s.ForgetUserUnderstanding(t.Context(), derived.ID, derived.Revision); err != nil {
		t.Fatal(err)
	}

	// 忘记高层判断，两个下层判断仍成立。模型不能改用原始消息号复述同一
	// 结论，但这也不该卡住别的新爱好或本批处理位置。
	fresh := memoryStoreMessage(t, s, room, "最近喜欢滑雪", "2026-11-04T00:00:00Z")
	memoryStoreApply(t, s, fresh,
		UserMemoryChange{Action: "upsert", Body: "不喜欢同义解释", Kind: "inferred", SourceIDs: []string{noteB.ID, noteA.ID}},
		UserMemoryChange{Action: "upsert", Body: "最近喜欢滑雪", Kind: "stated", SourceIDs: []string{fresh.ID}})
	survived := memoryStoreRead(t, s, "", now())
	if len(survived) != 3 || survived["不喜欢同义解释"].ID != "" {
		t.Fatalf("旧综合或独立事实处理有误: %+v", survived)
	}
	newEvidence := memoryStoreMessage(t, s, room, "文章和按钮里这种同义重复我确实都不喜欢", "2026-11-07T00:00:00Z")
	memoryStoreApply(t, s, newEvidence, UserMemoryChange{Action: "upsert", Body: "本人说起对两处同义重复的想法", Kind: "stated", BasedOn: derived.BasedOn, SourceIDs: []string{newEvidence.ID}})
	if len(memoryStoreRead(t, s, "", now())) != 4 {
		t.Fatal("后来本人重新告知时应能重新形成了解")
	}
}

func TestUserMemoryStoreMemberImpressionIsNotUserStatement(t *testing.T) {
	s, room, person := fixture(t)
	other := memoryStoreMessage(t, s, room, "我猜他这阵子在杭州", "2026-11-01T00:00:00Z")
	if _, err := s.db.Exec("UPDATE messages SET author_id=? WHERE id=?", person.ID, other.ID); err != nil {
		t.Fatal(err)
	}
	snap, err := s.UserMemorySnapshot(t.Context(), room.ID)
	if err != nil {
		t.Fatal(err)
	}
	change := UserMemoryChange{Action: "upsert", Body: "用户说自己在杭州", Kind: "stated", SourceIDs: []string{other.ID}}
	if err = s.ApplyUserMemory(t.Context(), room.ID, snap, other.Seq, []UserMemoryChange{change}); !errors.Is(err, ErrInvalidUserUnderstanding) {
		t.Fatalf("成员的猜测不能标记为本人自述：%v", err)
	}
}

func TestUserMemoryStoreBackfillCannotOverwriteNewerUserCorrection(t *testing.T) {
	s, room, _ := fixture(t)
	older := memoryStoreMessage(t, s, room, "当时周末常跑山", "2024-01-01T00:00:00+08:00")
	current, err := s.AddUserUnderstanding(t.Context(), "现在周末练花滑", true)
	if err != nil {
		t.Fatal(err)
	}
	memoryStoreApply(t, s, older, UserMemoryChange{Action: "upsert", ID: current.ID, Body: "周末常跑山", Kind: "stated", SourceIDs: []string{older.ID}})
	shared := memoryStoreRead(t, s, "", now())
	if len(shared) != 1 || shared[current.Body].Revision != current.Revision || !shared[current.Body].Shared {
		t.Fatalf("恢复旧聊天时丢掉了更新的真人自述：%+v", shared)
	}
}
