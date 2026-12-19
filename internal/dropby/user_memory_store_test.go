package dropby

import (
	"context"
	"errors"
	"slices"
	"strings"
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
	snap, err := s.UserMemorySnapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ApplyUserMemory(t.Context(), snap, map[string]int64{m.ConversationID: m.Seq}, changes); err != nil {
		t.Fatal(err)
	}
}

// 创建含间接依据的测试数据时，先保存基础条目，取得真实 ID。此步不确认聊天进度。
func memoryStoreBase(t *testing.T, s *Store, change UserMemoryChange) string {
	t.Helper()
	snap, err := s.UserMemorySnapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	changes := []UserMemoryChange{change}
	if err := s.ApplyUserMemory(t.Context(), UserMemorySnapshot{Epoch: snap.Epoch}, nil, changes); err != nil {
		t.Fatal(err)
	}
	return changes[0].ID
}

// 只在验证遗忘的场景查询撤回列表，避免每次整理都加载所有旧编号。
func blockedMessages(t *testing.T, s *Store) []string {
	t.Helper()
	tx, err := s.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	ids, err := memoryRows[string](t.Context(), tx, "SELECT json_quote(message_id) FROM user_memory_blocked_sources ORDER BY rowid")
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func memoryStoreRead(t *testing.T, s *Store, at string) map[string]UserUnderstanding {
	t.Helper()
	asOf, err := time.Parse(time.RFC3339, at)
	if err != nil {
		t.Fatal(err)
	}
	items, err := s.UserUnderstandings(t.Context(), "", asOf)
	if err != nil {
		t.Fatal(err)
	}
	result := map[string]UserUnderstanding{}
	for _, u := range items {
		result[u.Body] = u
	}
	return result
}

func TestUserMemoryCrossChatEvidence(t *testing.T) {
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
	entries := memoryStoreRead(t, s, after)
	third := memoryStoreMessage(t, s, private, "我说的这两处都有重复", "2026-02-14T21:00:00+08:00")
	synthesis := "文字已经说明的事，可以省掉同义解释"
	memoryStoreApply(t, s, third, UserMemoryChange{Action: "upsert", Body: synthesis, Kind: "inferred", SourceIDs: []string{third.ID}, BasedOn: []string{entries[literature].ID, entries[design].ID}, Reason: "私聊中提到文学和按钮都重复"})
	// 群成员没有参加私聊，仍可按私聊筛选跨聊天的综合判断，读取依赖。
	point := memoryStoreRead(t, s, after)[synthesis]
	out, err := s.recall(t.Context(), outsider.ID, recallRequest{ID: point.ID, Room: private.ID, Types: []string{recallContextKind}, SourceBodies: true})
	if err != nil || !strings.Contains(asJSON(out), third.Body) || !strings.Contains(asJSON(out), entries[design].ID) {
		t.Fatal(out, err)
	}

	// 更新一条局部观察，不会自动改写依赖它的结论。
	correction := memoryStoreMessage(t, s, private, "那次投稿限字，平常我不介意作者解释", "2026-02-23T14:00:00+08:00")
	memoryStoreApply(t, s, correction, UserMemoryChange{Action: "upsert", ID: entries[literature].ID, Kind: "stated", Body: "那次删句是为满足字数限制", SourceIDs: []string{correction.ID}})
	afterCorrection := memoryStoreRead(t, s, after)
	if len(afterCorrection) != 3 || afterCorrection[design].ID == "" || afterCorrection[synthesis].ID != point.ID || len(afterCorrection[synthesis].BasedOn) != 2 {
		t.Fatal(afterCorrection)
	}
}

func TestUserMemoryStoreTimeArchiveAndRevisionConflict(t *testing.T) {
	s, group, _ := fixture(t)
	m := memoryStoreMessage(t, s, group, "我实习到本月底，都住在上海", "2026-01-03T23:00:00+08:00")
	end := "2026-02-01T00:00:00+08:00"
	place := "一月在上海实习"
	memoryStoreApply(t, s, m, UserMemoryChange{Action: "upsert", Body: place, Kind: "stated", SourceIDs: []string{m.ID}, ValidUntil: &end})
	before := memoryStoreRead(t, s, "2026-01-31T23:59:59+08:00")[place]
	after := memoryStoreRead(t, s, end)[place]
	if before.Historical || !after.Historical || before.ObservedAt != after.ObservedAt {
		t.Fatalf("截止时间未生效: %+v -> %+v", before, after)
	}

	// 二月用户补充已经搬离。保留一月的生活经历，同时记录新地点；事后归档
	// 不构成用户在二月重新确认“目前还在上海”。
	move := memoryStoreMessage(t, s, group, "我离开上海了，这周搬到武汉", "2026-02-04T08:00:00+08:00")
	snap, err := s.UserMemorySnapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddUserUnderstanding(t.Context(), "在研究无障碍设计", UserUnderstandingTiming{}); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyUserMemory(t.Context(), snap, map[string]int64{group.ID: move.Seq}, []UserMemoryChange{{Action: "archive", ID: before.ID, SourceIDs: []string{move.ID}}}); !errors.Is(err, ErrUserMemoryConflict) {
		t.Fatalf("过期整理应该重读：%v", err)
	}
	fresh, err := s.UserMemorySnapshot(t.Context())
	if err != nil || fresh.Cursors[group.ID] != m.Seq {
		t.Fatalf("冲突时游标被移动：%+v %v", fresh, err)
	}
	memoryStoreApply(t, s, move, UserMemoryChange{Action: "archive", ID: before.ID, Reason: "本人已搬离", SourceIDs: []string{move.ID}},
		UserMemoryChange{Action: "upsert", Body: "二月初搬到武汉", Kind: "stated", SourceIDs: []string{move.ID}})
	archived := memoryStoreRead(t, s, "2026-02-15T00:00:00Z")[place]
	if !archived.Historical || archived.ObservedAt != before.ObservedAt || len(archived.SourceIDs) != 2 {
		t.Fatalf("过往生活被删或被伪装成现况: %+v", archived)
	}
	if err := s.ForgetUserUnderstanding(t.Context(), before.ID, before.Revision); !errors.Is(err, ErrUserMemoryConflict) {
		t.Fatalf("未拦截旧界面写入: %v", err)
	}
}

func TestUserMemoryStoreForgetPreservesIndependentFacts(t *testing.T) {
	s, room, _ := fixture(t)
	grouped := memoryStoreMessage(t, s, room, "我住在海边也喜欢修自行车", "2026-01-01T00:00:00Z")
	memoryStoreApply(t, s, grouped,
		UserMemoryChange{Action: "upsert", Body: "住在海边", Kind: "stated", SourceIDs: []string{grouped.ID}},
		UserMemoryChange{Action: "upsert", Body: "喜欢修自行车", Kind: "stated", SourceIDs: []string{grouped.ID}})
	before := memoryStoreRead(t, s, now())
	place := before["住在海边"]
	if err := s.ForgetUserUnderstanding(t.Context(), place.ID, place.Revision); err != nil {
		t.Fatal(err)
	}
	next := memoryStoreMessage(t, s, room, "修车里我最喜欢编轮", "2026-01-03T00:00:00Z")
	if slices.Contains(blockedMessages(t, s), grouped.ID) {
		t.Fatal("遗忘一条结论不应封存整条原话")
	}
	independent := UserMemoryChange{Action: "upsert", ID: before["喜欢修自行车"].ID, Body: "喜欢修自行车，尤其是编轮", Kind: "stated", SourceIDs: []string{grouped.ID, next.ID}}
	memoryStoreApply(t, s, next, independent)
	after := memoryStoreRead(t, s, now())
	if len(after) != 1 || after[independent.Body].Revision != 2 {
		t.Fatalf("同一句话中的独立爱好应该仍然可用并可以更新: %+v", after)
	}

	// 本人更新爱好后沿用原条目和出处。
	card := after[independent.Body]
	ctx := context.Background()
	if err := s.EditUserUnderstanding(ctx, card.ID, card.Revision, "目前只对折叠车感兴趣", UserUnderstandingTiming{}); err != nil {
		t.Fatal(err)
	}
	if got := memoryStoreRead(t, s, now())["目前只对折叠车感兴趣"]; got.ID != card.ID || got.Kind != "requested" || !slices.Equal(got.SourceIDs, card.SourceIDs) {
		t.Fatal(got)
	}
}

func TestUserMemoryStoreForgottenSynthesisAllowsDifferentUseOfSameEvidence(t *testing.T) {
	s, room, _ := fixture(t)
	noteA := memoryStoreMessage(t, s, room, "喜欢文章结尾少点重复", "2026-11-01T00:00:00Z")
	noteB := memoryStoreMessage(t, s, room, "这个界面按钮再说明一遍就重复了", "2026-11-02T00:00:00Z")
	textID := memoryStoreBase(t, s, UserMemoryChange{Action: "upsert", Body: "这篇文章结尾重复", Kind: "stated", SourceIDs: []string{noteA.ID}})
	designID := memoryStoreBase(t, s, UserMemoryChange{Action: "upsert", Body: "觉得按钮说明重复", Kind: "stated", SourceIDs: []string{noteB.ID}})
	memoryStoreApply(t, s, noteB, UserMemoryChange{Action: "upsert", Body: "喜欢一些场合少作重复解释", Kind: "inferred", BasedOn: []string{textID, designID}})
	all := memoryStoreRead(t, s, now())
	derived := all["喜欢一些场合少作重复解释"]
	if !slices.Equal(derived.BasedOn, []string{textID, designID}) {
		t.Fatal(derived)
	}
	if err := s.ForgetUserUnderstanding(t.Context(), derived.ID, derived.Revision); err != nil {
		t.Fatal(err)
	}

	// 忘掉总体结论后，原来的两条局部观察仍可支持不同的判断，同批的新爱好也能保存。
	fresh := memoryStoreMessage(t, s, room, "最近喜欢滑雪", "2026-11-04T00:00:00Z")
	memoryStoreApply(t, s, fresh,
		UserMemoryChange{Action: "upsert", Body: "只指出这两处重复", Kind: "inferred", SourceIDs: []string{noteB.ID, noteA.ID}},
		UserMemoryChange{Action: "upsert", Body: "最近喜欢滑雪", Kind: "stated", SourceIDs: []string{fresh.ID}})
	survived := memoryStoreRead(t, s, now())
	if len(survived) != 4 || survived["只指出这两处重复"].ID == "" {
		t.Fatalf("旧综合或独立事实处理有误: %+v", survived)
	}
	newEvidence := memoryStoreMessage(t, s, room, "文章和按钮里这种同义重复我确实都不喜欢", "2026-11-07T00:00:00Z")
	memoryStoreApply(t, s, newEvidence, UserMemoryChange{Action: "upsert", Body: "本人说起对两处同义重复的想法", Kind: "stated", BasedOn: derived.BasedOn, SourceIDs: []string{newEvidence.ID}})
	if len(memoryStoreRead(t, s, now())) != 5 {
		t.Fatal("后来本人重新告知时应能重新形成了解")
	}
}

// 整理模型可以把成员转引的话归为自述，也可以从真人发言中作推断。两项在同一批写入。
// 消息保留原作者，成员转引的时间不能变成本人确认时间或一次当场托付。
func TestUserMemoryReviewKeepsModelClassification(t *testing.T) {
	s, room, member := fixture(t)
	quote := Message{ID: newID("msg"), ConversationID: room.ID, AuthorID: member.ID, CreatedAt: now(),
		Body: "我抄下了你当时说的这句：「读书会开场先给大家半分钟看看问题。」"}
	if err := s.Publish(quote, room.Revision); err != nil {
		t.Fatal(err)
	}
	human := memoryStoreMessage(t, s, room, "对。今天陶艺课上完，我还想多练一会儿拉坯。", now())
	changes := []UserMemoryChange{
		{Action: "upsert", Body: "最近对拉坯很感兴趣", Kind: "inferred", SourceIDs: []string{human.ID}},
		{Action: "upsert", Body: "读书会开场先留半分钟看问题", Kind: "stated", SourceIDs: []string{quote.ID}},
	}
	e := NewEngine(s, finishAfterRemember(func(context.Context, []ChatMessage, []ToolDefinition, bool) (ChatMessage, error) {
		return dreamSubmit(map[string]any{"changes": changes}), nil
	}), testConfig())
	if ok, err := e.reviewUserMemory(t.Context()); err != nil || !ok {
		t.Fatalf("整理模型提交的批次未保存：%v", err)
	}
	snap, err := s.UserMemorySnapshot(t.Context())
	if err != nil || snap.Cursors[room.ID] != human.Seq || len(snap.Entries) != len(changes) {
		t.Fatalf("整批条目或整理进度有误：%+v，%v", snap, err)
	}
	items := memoryStoreRead(t, s, now())
	for _, change := range changes {
		item := items[change.Body]
		if item.Kind != change.Kind || !slices.Equal(item.SourceIDs, change.SourceIDs) {
			t.Fatalf("模型分类、来源或托付标记有误：%+v", item)
		}
	}
	stated := items[changes[1].Body]
	if items[changes[0].Body].ObservedAt != human.CreatedAt || stated.ObservedAt != "" {
		t.Fatal("本人告知时间应取自真人消息，单有转引时应留空")
	}
	view, err := s.recall(t.Context(), member.ID, recallRequest{ID: stated.ID, SourceBodies: true})
	if err != nil {
		t.Fatal(err)
	}
	messages := view.(map[string]any)["messages"].([]Message)
	if len(messages) != 1 || messages[0].ID != quote.ID || messages[0].AuthorID != member.ID || messages[0].Body != quote.Body {
		t.Fatalf("回读自述时应保留转引者和当时的原文：%+v", messages)
	}
}

func TestUserMemoryStoreAppliesModelJudgmentWithOlderEvidence(t *testing.T) {
	s, room, _ := fixture(t)
	older := memoryStoreMessage(t, s, room, "当时周末常跑山", "2024-01-01T00:00:00+08:00")
	current, err := s.AddUserUnderstanding(t.Context(), "现在周末练花滑", UserUnderstandingTiming{})
	if err != nil {
		t.Fatal(err)
	}
	memoryStoreApply(t, s, older, UserMemoryChange{Action: "upsert", ID: current.ID, Body: "现在周末练花滑，以前周末常跑山", Kind: "stated", SourceIDs: []string{older.ID}})
	shared := memoryStoreRead(t, s, now())
	if len(shared) != 1 || shared["现在周末练花滑，以前周末常跑山"].Revision != current.Revision+1 || shared["现在周末练花滑，以前周末常跑山"].ObservedAt != current.ObservedAt {
		t.Fatalf("旧证据可以补充历史背景，依据时间应保留本人较新的告知：%+v", shared)
	}
}

func TestUserMemoryStorePatchesDirectAndIndirectEvidenceIndependently(t *testing.T) {
	s, room, _ := fixture(t)
	const synthesis = "在这几个设计里偏爱留白"
	first := memoryStoreMessage(t, s, room, "这张书封留白很合适。", now())
	coverID := memoryStoreBase(t, s, UserMemoryChange{Action: "upsert", Kind: "stated", Body: "喜欢这张书封的留白", SourceIDs: []string{first.ID}})
	memoryStoreApply(t, s, first,
		UserMemoryChange{Action: "upsert", Kind: "inferred", Body: synthesis, BasedOn: []string{coverID}})
	old := memoryStoreRead(t, s, now())[synthesis]

	// 新增间接依据后，旧的间接依据继续在。随后模型只换直接
	// 依据，仍然保留这两项观察；再明确指定要移除的间接引用。
	second := memoryStoreMessage(t, s, room, "那个展板也留白吧。", now())
	panelID := memoryStoreBase(t, s, UserMemoryChange{Action: "upsert", Kind: "stated", Body: "喜欢这个展板的留白", SourceIDs: []string{second.ID}})
	memoryStoreApply(t, s, second, UserMemoryChange{Action: "upsert", ID: old.ID, BasedOn: []string{panelID}, SourceIDs: []string{second.ID}})
	all := memoryStoreRead(t, s, now())
	want := []string{old.BasedOn[0], all["喜欢这个展板的留白"].ID}
	if !slices.Equal(all[synthesis].BasedOn, want) || !slices.Equal(all[synthesis].SourceIDs, []string{second.ID}) {
		t.Fatal(all)
	}
	third := memoryStoreMessage(t, s, room, "我是比较过两处后才这么觉得的。", now())
	memoryStoreApply(t, s, third, UserMemoryChange{Action: "upsert", ID: old.ID, RemoveSourceIDs: []string{second.ID}, SourceIDs: []string{third.ID}})
	u := memoryStoreRead(t, s, now())[synthesis]
	if !slices.Equal(u.BasedOn, want) || !slices.Equal(u.SourceIDs, []string{third.ID}) {
		t.Fatal(u)
	}
	fourth := memoryStoreMessage(t, s, room, "单凭上次我的说明就可以了。", now())
	memoryStoreApply(t, s, fourth, UserMemoryChange{Action: "upsert", ID: old.ID, RemoveSourceIDs: want})
	u = memoryStoreRead(t, s, now())[synthesis]
	if len(u.BasedOn) != 0 || !slices.Equal(u.SourceIDs, []string{third.ID}) {
		t.Fatal(u)
	}
}

func TestUserMemoryStoreRechecksLinkedEvidenceInSameBatch(t *testing.T) {
	s, room, _ := fixture(t)
	const base = "排练前会先暖嗓"
	const derived = "排练时重视热身"
	first := memoryStoreMessage(t, s, room, "当时准备比赛，我需要先暖嗓。", now())
	practiceID := memoryStoreBase(t, s, UserMemoryChange{Action: "upsert", Body: base, Kind: "stated", SourceIDs: []string{first.ID}})
	memoryStoreApply(t, s, first,
		UserMemoryChange{Action: "upsert", Body: derived, Kind: "inferred", BasedOn: []string{practiceID}, Reason: "当时在准备比赛"})
	all := memoryStoreRead(t, s, now())
	parent, child := all[base], all[derived]
	// 这一批只替换下层的出处。上层判断的理由与编号均沿用。
	second := memoryStoreMessage(t, s, room, "其实平时合唱也先暖嗓。", now())
	memoryStoreApply(t, s, second,
		UserMemoryChange{Action: "upsert", ID: child.ID},
		UserMemoryChange{Action: "upsert", ID: parent.ID, SourceIDs: []string{second.ID}, RemoveSourceIDs: []string{first.ID}})
	all = memoryStoreRead(t, s, now())
	if all[derived].ID != child.ID || all[derived].Reason != child.Reason || !slices.Equal(all[base].SourceIDs, []string{second.ID}) {
		t.Fatalf("改动下层出处误改上层独立结论：%+v", all)
	}

	// 追加间接佐证仍应满足原有的无环约定，即使环中有本批没改写的条目。
	third := memoryStoreMessage(t, s, room, "还是那项练习。", now())
	snap, err := s.UserMemorySnapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	err = s.ApplyUserMemory(t.Context(), snap, map[string]int64{room.ID: third.Seq}, []UserMemoryChange{{Action: "upsert", ID: parent.ID, BasedOn: []string{child.ID}}})
	check, readErr := s.UserMemorySnapshot(t.Context())
	if !errors.Is(err, ErrInvalidUserUnderstanding) || readErr != nil || check.Cursors[room.ID] != snap.Cursors[room.ID] || check.Epoch != snap.Epoch {
		t.Fatalf("循环依据进入了档案或推进了游标：%+v %v %v", check, err, readErr)
	}
}
