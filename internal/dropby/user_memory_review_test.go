package dropby

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// 两个会话提供不同领域的证据。后台按真实消息位置处理群聊一次，遇到另一
// 领域后可以主动回查已有条目的原话。在下一次启动时也不会再次归纳已提交的批次。
func TestUserMemoryReviewContinuesAcrossRoomsAndRestart(t *testing.T) {
	s, room, member := fixture(t)
	private, err := s.CreateConversation("私聊", "direct", []string{member.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	a := userMessage(private, "整理手稿时，我会把同一句解释删到只剩一次。")
	b := userMessage(room, "仪表旁的提示和刻度完全重复了，我宁可去掉提示。")
	if err := s.AddUserMessage(a, time.Hour); err != nil {
		t.Fatal(err)
	}
	var calls int
	cfg := testConfig()
	model := modelFunc(func(ctx context.Context, msgs []ChatMessage, defs []ToolDefinition, jsonOnly bool) (ChatMessage, error) {
		calls++
		var in userMemoryReviewInput
		if err := json.Unmarshal([]byte(msgs[1].Content), &in); err != nil {
			t.Fatal(err)
		}
		usage, _ := ctx.Value(usageCallKey{}).(usageCall)
		if sceneFromContext(ctx) != sceneUserMemory || usage.purpose != "user_memory" || !jsonOnly || len(defs) != 0 {
			t.Fatalf("整理未使用自己的场景和账目：%+v", usage)
		}
		switch calls {
		case 1:
			if len(in.New) != 1 || in.New[0].ID != a.ID || in.New[0].At != a.CreatedAt || usage.room != private.ID {
				t.Fatalf("第一段互动：%+v", in)
			}
			return jsonReply(map[string]any{"changes": []UserMemoryChange{{Action: "upsert", Kind: "stated", Body: "修改手稿时会删去重复解释。", SourceIDs: []string{a.ID}, Reason: "用户明确描述了修改习惯。"}}}), nil
		case 2:
			if len(in.Entries) != 1 || in.New[0].ID != b.ID || usage.room != room.ID {
				t.Fatalf("另一聊天室不能从已有理解继续：%+v", in)
			}
			return jsonReply(map[string]any{"read_source_ids": []string{a.ID}}), nil
		case 3:
			if len(in.Sources) != 1 || in.Sources[0].Text != a.Body || in.Sources[0].Room != private.ID {
				t.Fatalf("旧原话没有按实际来源提供：%+v", in)
			}
			return jsonReply(map[string]any{"changes": []UserMemoryChange{{Action: "upsert", Kind: "inferred", Body: "当界面或手稿已经表达清楚时，倾向删掉重复说明。", BasedOn: []string{in.Entries[0].ID}, SourceIDs: []string{b.ID}, Reason: "新界面反馈与手稿的独立证据有同一适用条件。"}}}), nil
		default:
			t.Fatal("已完成的批次再次发出了请求")
			return ChatMessage{}, nil
		}
	})
	e := NewEngine(s, model, cfg)
	if err = e.dispatchUserMemory(t.Context(), time.Minute); err != nil {
		t.Fatal(err)
	}
	e = NewEngine(s, model, cfg)
	if err = s.AddUserMessage(b, time.Hour); err != nil {
		t.Fatal(err)
	}
	if err = e.dispatchUserMemory(t.Context(), time.Minute); err != nil {
		t.Fatal(err)
	}
	if err = e.dispatchUserMemory(t.Context(), time.Minute); err != nil {
		t.Fatal(err)
	}
	items, err := s.UserUnderstandings(t.Context(), "", time.Now())
	var linked bool
	for _, entry := range items {
		if entry.Kind == "inferred" && len(entry.BasedOn) == 1 {
			linked = understandingIndex(items)[entry.BasedOn[0]].Kind == "stated"
		}
	}
	if err != nil || len(items) != 2 || !linked || calls != 3 {
		t.Fatalf("跨会话整理结果：%+v calls=%d err=%v", items, calls, err)
	}
}

// 执行时核对模型提到的来源和遗忘请求的真人原话。无效结果不推进；错误
// 等待记录在数据库，重启后的下一轮可继续其他聊天，避免反复为同一坏结果付费。
func TestUserMemoryReviewRejectsInvalidProposalAndDefersOnlyThatRoom(t *testing.T) {
	s, room, member := fixture(t)
	other, err := s.CreateConversation("另一个聊天", "direct", []string{member.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	a := userMessage(room, "我最近在翻纸地图。")
	b := userMessage(other, "下午开会。")
	for _, m := range []Message{b, a} {
		if err = s.AddUserMessage(m, time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	var calls int
	model := modelFunc(func(ctx context.Context, msgs []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		calls++
		switch calls {
		case 1:
			return jsonReply(map[string]any{"changes": []UserMemoryChange{{Action: "upsert", Kind: "stated", Body: "凭空引用他室消息", SourceIDs: []string{b.ID}}}}), nil
		case 2:
			return jsonReply(map[string]any{"changes": []UserMemoryChange{}}), nil
		case 3:
			return jsonReply(map[string]any{"changes": []proposedUserMemoryChange{{UserMemoryChange: UserMemoryChange{Action: "forget", SourceIDs: []string{a.ID}}, ForgetRequestID: a.ID, ForgetRequestQuote: "请忘记地图"}}}), nil
		case 4:
			return jsonReply(map[string]any{"unexpected": true}), nil
		default:
			return ChatMessage{}, errors.New("意外重复整理")
		}
	})
	cfg := testConfig()
	e := NewEngine(s, model, cfg)
	if err = e.dispatchUserMemory(t.Context(), time.Hour); err == nil || !strings.Contains(err.Error(), "未提供的消息") {
		t.Fatal(err)
	}
	e = NewEngine(s, model, cfg)
	if err = e.dispatchUserMemory(t.Context(), time.Hour); err != nil {
		t.Fatal(err)
	}
	if err = e.dispatchUserMemory(t.Context(), time.Hour); err != nil || calls != 2 {
		t.Fatalf("延后后仍重试：%v %d", err, calls)
	}
	for _, want := range []string{"真人明确提出", "缺少 changes"} {
		if _, err = e.reviewUserMemory(t.Context(), room.ID); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("无效结果没有被拒绝：%s %v", want, err)
		}
	}
	snap, err := s.UserMemorySnapshot(t.Context(), room.ID)
	if err != nil || snap.Cursor != 0 || len(snap.Entries) != 0 || len(snap.BlockedSourceIDs) != 0 {
		t.Fatalf("失败改变了档案或游标：%+v %v", snap, err)
	}
}

// 从正常 Engine.Run 入口启动，先收到成员发言，随后真人引用一条早于分页的旧问题。
// 哪怕批量为一，回复的原话也能核对；同时核对旧配置保留原有供应商与模型。
func TestUserMemoryStartsInEngineAndIncludesReplyOutsidePage(t *testing.T) {
	cfg, err := decodeConfig(strings.NewReader(`user_memory: {review_interval: 10ms, batch_size: 1}
models:
  providers:
    custom: {protocol: openai_responses, base_url: "http://localhost", api_key: fake}
  scenes:
    member_settings:
      provider: custom
      model: gpt-6.1-sol
`), func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Models.route(sceneUserMemory).Provider != "custom" || cfg.Models.Scenes[sceneUserMemory].Model != "gpt-6.1-sol" {
		t.Fatal("已有供应商/模型没有继承")
	}
	s, room, member := fixture(t)
	q := Message{ID: newID("msg"), ConversationID: room.ID, AuthorID: member.ID, CreatedAt: now(), Body: "你留着这些纸地图做什么？"}
	aside := q
	aside.ID = newID("msg")
	aside.Body = "我自己的地图昨天淋湿了。"
	a := userMessage(room, "我喜欢对照旧城区的街道。")
	a.ReplyTo = q.ID
	if err = s.Guard(room.ID, room.Revision, func(tx *sql.Tx) error {
		for _, m := range []Message{q, aside, a} {
			if err := insertMessage(tx, m); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got := make(chan userMemoryReviewInput, 1)
	model := modelFunc(func(ctx context.Context, msgs []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		if sceneFromContext(ctx) != sceneUserMemory {
			return ChatMessage{}, errors.New("意外模型场景")
		}
		var in userMemoryReviewInput
		if err := json.Unmarshal([]byte(msgs[1].Content), &in); err != nil {
			return ChatMessage{}, err
		}
		got <- in
		return jsonReply(map[string]any{"changes": []UserMemoryChange{}}), nil
	})
	e := NewEngine(s, model, cfg)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { e.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	select {
	case in := <-got:
		if len(in.New) != 1 || in.New[0].ID != a.ID || len(in.Before) != 1 || in.Before[0].ID != aside.ID || len(in.Sources) != 1 || in.Sources[0].ID != q.ID {
			t.Fatalf("引用原话未跨过批次边界：%+v", in)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("正常启动未调度用户理解")
	}
}

// 批内原始长消息使整个窗口超出供应商上限；先提交能完整送达的前缀，
// 下一次从保存位置继续。超过实际模型容量的消息不会被截短后伪装成已整理。
func TestUserMemoryReviewShrinksOversizeBacklogWithoutSkipping(t *testing.T) {
	s, c, _ := fixture(t)
	cfg := testConfig()
	cfg.UserMemoryBatchSize = 4
	var ids []string
	for i := 0; i < 4; i++ {
		m := userMessage(c, strings.Repeat("一段完整的书稿。", 100))
		if err := s.AddUserMessage(m, time.Hour); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, m.ID)
	}
	var delivered []string
	var oversize int
	e := NewEngine(s, modelFunc(func(_ context.Context, msgs []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		var input userMemoryReviewInput
		if err := json.Unmarshal([]byte(msgs[1].Content), &input); err != nil {
			t.Fatal(err)
		}
		if len(input.New) > 2 {
			oversize++
			return ChatMessage{}, ErrContextCapacity
		}
		for _, m := range input.New {
			if m.Text != strings.Repeat("一段完整的书稿。", 100) {
				t.Fatal("长原文未完整交付")
			}
			delivered = append(delivered, m.ID)
		}
		return jsonReply(map[string]any{"changes": []UserMemoryChange{}}), nil
	}), cfg)
	for i := 0; i < 2; i++ {
		if ok, err := e.reviewUserMemory(t.Context(), c.ID); !ok || err != nil {
			t.Fatal(ok, err)
		}
	}
	if oversize != 1 || !slices.Equal(delivered, ids) {
		t.Fatalf("缩批后漏读或重读：%v %v", oversize, delivered)
	}
}

// 从空档案接入，最近活跃的私聊排在旧群积压之前；即使私聊还有下一条，
// 下一个间隔也会轮到旧群。第一句话里还没有任何成员回复，仍知道“你”指谁。
func TestUserMemoryReviewFairRoomsAndUnansweredDirectAddress(t *testing.T) {
	s, group, peer := fixture(t)
	private, err := s.CreateConversation("私人的技术交流", "direct", []string{peer.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	groupMsg := userMessage(group, "群里推荐一些素材")
	first := userMessage(private, "你以后多给我介绍交通史吧")
	first.Mentions = []string{peer.ID}
	for _, m := range []Message{groupMsg, first} {
		if err = s.AddUserMessage(m, time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	cfg := testConfig()
	cfg.UserMemoryBatchSize = 1
	var visited []string
	e := NewEngine(s, modelFunc(func(_ context.Context, messages []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		var input userMemoryReviewInput
		if err := json.Unmarshal([]byte(messages[1].Content), &input); err != nil {
			t.Fatal(err)
		}
		visited = append(visited, input.Room.ID)
		if len(visited) == 1 && (input.Room.Kind != "direct" || input.Room.Name != private.Name || !slices.Equal(input.Room.Members, []userMemoryPeer{{peer.ID, peer.Name}}) || !slices.Equal(input.New[0].Mentions, []string{peer.ID}) || len(input.Before) > 0) {
			t.Fatalf("只有真人一条话时缺少实际对象：%+v", input)
		}
		return jsonReply(map[string]any{"changes": []UserMemoryChange{}}), nil
	}), cfg)
	if err = e.dispatchUserMemory(t.Context(), time.Minute); err != nil {
		t.Fatal(err)
	}
	if err = s.AddUserMessage(userMessage(private, "路桥编年也有趣"), time.Hour); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err = e.dispatchUserMemory(t.Context(), time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(visited, []string{private.ID, group.ID, private.ID}) {
		t.Fatalf("房间未轮换：%v", visited)
	}
}

// 极长的证据清单会挤占模型窗口；容量失败时仍提供所有旧条目的正文，
// 可按需回读选中条目，不必放弃跨领域理解或丢弃整批消息。
func TestUserMemoryReviewCompactsExistingDetailsOnActualCapacityError(t *testing.T) {
	s, c, _ := fixture(t)
	seed := userMessage(c, "最近在修一台便携录音机。")
	next := userMessage(c, "有时也把修理过程画下来。")
	if err := s.AddUserMessage(seed, time.Hour); err != nil {
		t.Fatal(err)
	}
	snap, err := s.UserMemorySnapshot(t.Context(), c.ID)
	if err != nil {
		t.Fatal(err)
	}
	var seq int64
	if err = s.db.QueryRow("SELECT seq FROM messages WHERE id=?", seed.ID).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	if err = s.ApplyUserMemory(t.Context(), c.ID, snap, seq, []UserMemoryChange{{Action: "upsert", Body: "近期修复便携录音机。", Kind: "stated", SourceIDs: []string{seed.ID}, Reason: strings.Repeat("上次修订的完整依据。", 50)}}); err != nil {
		t.Fatal(err)
	}
	if err = s.AddUserMessage(next, time.Hour); err != nil {
		t.Fatal(err)
	}
	var gotIndex, gotOriginal bool
	e := NewEngine(s, modelFunc(func(_ context.Context, messages []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		var input userMemoryReviewInput
		if err := json.Unmarshal([]byte(messages[1].Content), &input); err != nil {
			t.Fatal(err)
		}
		if len(input.Index) == 0 {
			return ChatMessage{}, ErrContextCapacity
		}
		if len(input.Index) != 1 || input.Index[0].Body != "近期修复便携录音机。" {
			t.Fatal(input)
		}
		gotIndex = true
		if len(input.Entries) == 0 {
			return jsonReply(map[string]any{"read_entry_ids": []string{input.Index[0].ID}}), nil
		}
		gotOriginal = strings.HasSuffix(input.Entries[0].Reason, "修订的完整依据。") && slices.Equal(input.Entries[0].SourceIDs, []string{seed.ID})
		return jsonReply(map[string]any{"changes": []UserMemoryChange{}}), nil
	}), testConfig())
	if ok, err := e.reviewUserMemory(t.Context(), c.ID); err != nil || !ok || !gotIndex || !gotOriginal {
		t.Fatalf("旧条目回读失败：%v %v %v %v", ok, err, gotIndex, gotOriginal)
	}
}
