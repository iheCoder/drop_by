package dropby

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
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
		if sceneFromContext(ctx) != sceneUserMemory || usage.purpose != "user_memory" || !jsonOnly || len(defs) != 0 ||
			!strings.Contains(strings.ToLower(msgs[0].Content), "json") {
			t.Fatalf("整理未使用自己的场景和账目：%+v", usage)
		}
		switch calls {
		case 1:
			if len(in.New) != 1 || in.New[0].ID != a.ID || in.New[0].At != a.CreatedAt || usage.room != private.ID {
				t.Fatalf("第一段互动：%+v", in)
			}
			return jsonReply(map[string]any{"changes": []UserMemoryChange{{Action: "upsert", Kind: "stated", Body: "修改手稿时会删去重复解释。", SourceIDs: []string{a.ID}, Reason: "用户明确描述了修改习惯。"}}}), nil
		case 2:
			if len(in.Index) != 1 || len(in.Entries) != 0 || in.New[0].ID != b.ID || usage.room != room.ID {
				t.Fatalf("另一聊天室不能从已有理解继续：%+v", in)
			}
			return jsonReply(map[string]any{"read_entry_ids": []string{in.Index[0].ID}}), nil
		case 3:
			return jsonReply(map[string]any{"read_source_ids": in.Entries[0].SourceIDs}), nil
		case 4:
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
	if err != nil || len(items) != 2 || !linked || calls != 4 {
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
			return jsonReply(map[string]any{"changes": []UserMemoryChange{{Action: "forget", SourceIDs: []string{a.ID}, ForgetRequestID: a.ID, ForgetRequestQuote: "请忘记地图"}}}), nil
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
// 哪怕批量为一，回复的原话也能核对；省略整理场景时，应使用 member_settings 指定的供应商与模型。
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

// 首轮能跨领域浏览旧条目，只有点选后才收到长理由和原始出处。
func TestUserMemoryReviewStartsWithIndexAndOpensDetails(t *testing.T) {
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
		if len(input.Index) != 1 || input.Index[0].Body != "近期修复便携录音机。" {
			t.Fatal(input)
		}
		if !gotIndex {
			if len(input.Entries) != 0 || strings.Contains(messages[1].Content, "上次修订的完整依据") {
				t.Fatal("第一次请求带上了未点选的旧详情")
			}
			gotIndex = true
			return jsonReply(map[string]any{"read_entry_ids": []string{input.Index[0].ID}}), nil
		}
		gotOriginal = len(input.Entries) == 1 && strings.HasSuffix(input.Entries[0].Reason, "修订的完整依据。") && slices.Equal(input.Entries[0].SourceIDs, []string{seed.ID})
		return jsonReply(map[string]any{"changes": []UserMemoryChange{}}), nil
	}), testConfig())
	if ok, err := e.reviewUserMemory(t.Context(), c.ID); err != nil || !ok || !gotIndex || !gotOriginal {
		t.Fatalf("旧条目回读失败：%v %v %v %v", ok, err, gotIndex, gotOriginal)
	}
}

func TestUserMemoryReviewAddsEvidenceFromCompactIndex(t *testing.T) {
	s, private, actor := fixture(t)
	reader := Member{ID: "member_lin", Name: "小林", CreatedAt: now()}
	if err := s.AddMember(reader); err != nil {
		t.Fatal(err)
	}
	group, err := s.CreateConversation("排练", "group", []string{reader.ID, actor.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	const body = "这段时间在练合唱"
	end := time.Now().AddDate(0, 2, 0).UTC().Format(time.RFC3339)
	first := memoryStoreMessage(t, s, private, "这两个月在练合唱，为了给姐姐庆生。", now())
	memoryStoreApply(t, s, first,
		UserMemoryChange{Action: "upsert", LocalID: "practice", Body: body, Kind: "stated", SourceIDs: []string{first.ID},
			TimeScope: new("这两个月"), ValidUntil: &end, Reason: "为了给姐姐庆生"},
		UserMemoryChange{Action: "upsert", Body: "近期在做排练准备", Kind: "inferred", BasedOn: []string{"practice"}})
	entry := memoryStoreRead(t, s, "", now())[body]
	if err := s.EditUserUnderstanding(t.Context(), entry.ID, entry.Revision, body, true, UserUnderstandingTiming{TimeScope: entry.TimeScope, ValidUntil: entry.ValidUntil}); err != nil {
		t.Fatal(err)
	}

	// 压缩索引里可见截止时刻。模型仅交回群里这次的来源，省略旧正文、
	// 期限、线索和旧依据，一次追加即可。群里的独立约定也能单独保存。
	second := memoryStoreMessage(t, s, group, "我还在练合唱。这周五我们合排。", now())
	calls := 0
	e := NewEngine(s, modelFunc(func(_ context.Context, msgs []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		calls++
		var in userMemoryReviewInput
		if err := json.Unmarshal([]byte(msgs[1].Content), &in); err != nil {
			t.Fatal(err)
		}
		if calls != 1 || len(in.Entries) != 0 || !slices.ContainsFunc(in.Index, func(row userMemoryEntryIndex) bool {
			return row.ID == entry.ID && row.ValidUntil == end
		}) {
			t.Fatalf("压缩请求缺少原期限或多调了一次模型：%+v", in)
		}
		return jsonReply(map[string]any{"changes": []map[string]any{
			{"action": "upsert", "id": entry.ID, "source_ids": []string{second.ID}},
			{"action": "upsert", "body": "这周五约了合排", "kind": "stated", "source_ids": []string{second.ID}},
		}}), nil
	}), testConfig())
	if ok, err := e.reviewUserMemory(t.Context(), group.ID); !ok || err != nil {
		t.Fatal(ok, err)
	}
	owner := memoryStoreRead(t, s, "", end)
	u := owner[body]
	if !slices.Equal(u.SourceIDs, []string{first.ID, second.ID}) || u.ValidUntil != end || u.TimeScope != "这两个月" ||
		!u.Historical || !u.Shared || u.Reason != entry.Reason || owner["近期在做排练准备"].ID == "" {
		t.Fatalf("补证后原来的出处、推断或时间线索丢失：%+v", owner)
	}
	seen := memoryStoreRead(t, s, reader.ID, now())
	if seen[body].ID != entry.ID || seen[body].Reason != "" || len(seen[body].SourceIDs) != 0 || seen["这周五约了合排"].ID == "" {
		t.Fatalf("群成员应读到共享结论和群内的独立约定：%+v", seen)
	}
	repeat := memoryStoreMessage(t, s, group, "就是之前说的两次。", now())
	memoryStoreApply(t, s, repeat, UserMemoryChange{Action: "upsert", ID: entry.ID, ReplaceEvidence: true, SourceIDs: []string{second.ID, first.ID}})
	owner = memoryStoreRead(t, s, "", now())
	if !owner[body].Shared || owner["近期在做排练准备"].ID == "" || owner[body].Reason != entry.Reason {
		t.Fatalf("仅把同一组依据换个顺序不应撤销分享或推断：%+v", owner)
	}

	// 模型明确说明旧出处有误时，才替换来源；旧理由、分享及未重核的下游
	// 判断到此结束。显式空数组和空字符串也与省略有不同效果。
	third := memoryStoreMessage(t, s, group, "现在是常规训练，跟庆生没有关系。", now())
	var patch UserMemoryChange
	if err := json.Unmarshal([]byte(asJSON(map[string]any{"action": "upsert", "id": entry.ID, "source_ids": []string{third.ID},
		"replace_evidence": true, "valid_until": "", "time_scope": ""})), &patch); err != nil {
		t.Fatal(err)
	}
	memoryStoreApply(t, s, third, patch)
	owner = memoryStoreRead(t, s, "", now())
	u = owner[body]
	if !slices.Equal(u.SourceIDs, []string{third.ID}) || u.Shared || u.ValidUntil != "" || u.TimeScope != "" ||
		u.Reason != "" || owner["近期在做排练准备"].ID == "" || owner["这周五约了合排"].ID == "" {
		t.Fatalf("明确修订后仍夹带旧版本或影响了独立约定：%+v", owner)
	}
}

func TestUserMemoryReviewForgetAndRememberInOneMessage(t *testing.T) {
	s, room, actor := fixture(t)
	ctx := t.Context()
	first := memoryStoreMessage(t, s, room, "过去我偏爱深烘。", now())
	memoryStoreApply(t, s, first, UserMemoryChange{Action: "upsert", Kind: "stated", Body: "偏爱深烘", SourceIDs: []string{first.ID}})
	const forgotten = "把以前偏爱深烘这件事忘了吧。"
	const kept = "我现在喝浅烘，喜欢花香。"
	mixed := memoryStoreMessage(t, s, room, forgotten+kept, now())
	before, err := s.UserMemorySnapshot(ctx, room.ID)
	if err != nil {
		t.Fatal(err)
	}
	old := before.Entries[0]

	// 同一批引用同一条消息，新偏好先于遗忘出现在模型输出里。首次模拟
	// 不完整的依赖，确认失败不会单独移除原话、删除旧事实或推进游标。
	attempt := 0
	e := NewEngine(s, modelFunc(func(context.Context, []ChatMessage, []ToolDefinition, bool) (ChatMessage, error) {
		attempt++
		changes := []UserMemoryChange{
			{Action: "upsert", Kind: "stated", Body: "喝浅烘时喜欢花香", SourceIDs: []string{mixed.ID}},
			{Action: "forget", ID: old.ID, ForgetRequestID: mixed.ID, ForgetRequestQuote: " " + forgotten + " ", SourceIDs: []string{mixed.ID}},
		}
		if attempt == 1 {
			changes[0].BasedOn = []string{"missing"}
		}
		return jsonReply(map[string]any{"changes": changes}), nil
	}), testConfig())
	if _, err := e.reviewUserMemory(ctx, room.ID); !errors.Is(err, ErrInvalidUserUnderstanding) {
		t.Fatalf("预期整个批次回滚：%v", err)
	}
	failed, err := s.UserMemorySnapshot(ctx, room.ID)
	if err != nil || failed.Epoch != before.Epoch || failed.Cursor != before.Cursor || len(failed.Entries) != 1 || failed.Entries[0].ID != old.ID {
		t.Fatalf("失败留下了部分写入：%+v %v", failed, err)
	}
	reads, err := s.userMemoryMessages(ctx, "m.id=?", mixed.ID)
	if err != nil || len(reads) != 1 || reads[0].Text != mixed.Body {
		t.Fatal("失败时已经改写了给整理者的原话", reads, err)
	}
	if ok, err := e.reviewUserMemory(ctx, room.ID); !ok || err != nil {
		t.Fatal(ok, err)
	}

	// 重新打开数据库。旧事实已经撤出，原聊天仍完整；「关于我」和成员
	// 主动查到的新依据只引用保留下来的那句话，消息号、作者和时间仍可核对。
	dir := filepath.Dir(s.path)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	saved, err := reopened.UserMemorySnapshot(ctx, room.ID)
	if err != nil || saved.Cursor != mixed.Seq || len(saved.Entries) != 1 || saved.Entries[0].ID == old.ID ||
		!slices.Equal(saved.Entries[0].SourceIDs, []string{mixed.ID}) || slices.Contains(saved.BlockedSourceIDs, first.ID) {
		t.Fatalf("重启后缺少新偏好或遗忘没有生效：%+v %v", saved, err)
	}
	current := saved.Entries[0]
	handler := NewHandler(NewEngine(reopened, nil, testConfig()))
	resp := preferenceRequest(handler, http.MethodGet, "/api/profile/understanding/"+current.ID+"/sources", nil)
	var detail struct{ Messages []Message }
	if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &detail) != nil || len(detail.Messages) != 1 ||
		detail.Messages[0].Body != kept || detail.Messages[0].ID != mixed.ID || detail.Messages[0].CreatedAt != mixed.CreatedAt {
		t.Fatalf("个人中心未显示新事实的原话：%s", resp.Body)
	}
	recall, err := reopened.recall(ctx, actor.ID, recallRequest{ID: current.ID, SourceBodies: true})
	if err != nil || !strings.Contains(asJSON(recall), kept) || strings.Contains(asJSON(recall), forgotten) {
		t.Fatal("成员读取的依据与个人中心不一致", recall, err)
	}
	chat, err := reopened.Messages(room.ID, 0, 10)
	if err != nil || !slices.ContainsFunc(chat, func(m Message) bool { return m.ID == mixed.ID && m.Body == mixed.Body }) {
		t.Fatal("记忆整理改动了原聊天", chat, err)
	}

	// 新的互动只消费一次。实际送给后续整理模型的前文和按 ID 回读都使用
	// 同一摘录。用户只遗忘旧偏好，早先聊天里的独立来源仍可阅读。
	follow := memoryStoreMessage(t, reopened, room, "周日照常见。", now())
	calls := 0
	next := NewEngine(reopened, modelFunc(func(_ context.Context, msgs []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		calls++
		var in userMemoryReviewInput
		if err := json.Unmarshal([]byte(msgs[1].Content), &in); err != nil || strings.Contains(msgs[1].Content, forgotten) ||
			len(in.New) != 1 || in.New[0].ID != follow.ID || !slices.ContainsFunc(in.Before, func(m userMemoryMessage) bool { return m.ID == mixed.ID && m.Text == kept }) {
			t.Fatalf("后续整理拿到的上下文不对：%+v %v", in, err)
		}
		return jsonReply(map[string]any{"changes": []UserMemoryChange{}}), nil
	}), testConfig())
	if ok, err := next.reviewUserMemory(ctx, room.ID); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := next.reviewUserMemory(ctx, room.ID); ok || err != nil || calls != 1 {
		t.Fatal("已经整理过的同一批被重复消费", ok, err, calls)
	}
}

func TestUserMemoryReviewReconsidersOwnerTimingChange(t *testing.T) {
	s, room, _ := fixture(t)
	first := memoryStoreMessage(t, s, room, "接下来几个月在外地实习。", now())
	const place = "在外地实习"
	const inference = "这几个月可能不便参加本地排练"
	memoryStoreApply(t, s, first,
		UserMemoryChange{Action: "upsert", LocalID: "trip", Body: place, Kind: "stated", SourceIDs: []string{first.ID}},
		UserMemoryChange{Action: "upsert", Body: inference, Kind: "inferred", BasedOn: []string{"trip"}})
	old := memoryStoreRead(t, s, "", now())[place]
	end := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	if err := s.EditUserUnderstanding(t.Context(), old.ID, old.Revision, old.Body, false, UserUnderstandingTiming{"明天结束", end}); err != nil {
		t.Fatal(err)
	}
	after := memoryStoreRead(t, s, "", now())
	if after[inference].ID == "" || after[place].ObservedAt != old.ObservedAt || !slices.Equal(after[place].SourceIDs, old.SourceIDs) {
		t.Fatalf("改期限误删了出处或依赖它的判断：%+v", after)
	}
	// 唯一的新互动触发正常整理。模型在简表里也能看到本人的新期限、
	// 更正时间和具体依赖，因而可以撤回这项推断。保存个人中心表单本身不发模型请求。
	memoryStoreMessage(t, s, room, "下周又能回去排练了。", now())
	e := NewEngine(s, modelFunc(func(_ context.Context, msgs []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		var in userMemoryReviewInput
		if err := json.Unmarshal([]byte(msgs[1].Content), &in); err != nil {
			t.Fatal(err)
		}
		if len(in.Index) == 0 {
			return ChatMessage{}, ErrContextCapacity
		}
		var timing, linked bool
		for _, u := range in.Index {
			timing = timing || u.ID == old.ID && u.ValidUntil == end && u.CorrectedAt != ""
			linked = linked || u.ID == after[inference].ID && slices.Equal(u.BasedOn, []string{old.ID})
		}
		if !timing || !linked {
			t.Fatal("缺少复查推断的材料", in.Index)
		}
		return jsonReply(map[string]any{"changes": []UserMemoryChange{{Action: "retire", ID: after[inference].ID, Reason: "本人已说明下周能回来"}}}), nil
	}), testConfig())
	if ok, err := e.reviewUserMemory(t.Context(), room.ID); !ok || err != nil {
		t.Fatal(ok, err)
	}
	final := memoryStoreRead(t, s, "", now())
	if len(final) != 1 || final[place].ValidUntil != end {
		t.Fatal(final)
	}
}

func TestUserMemoryReviewRevisitsCorrectionWithOriginalEvidence(t *testing.T) {
	s, room, actor := fixture(t)
	ctx := t.Context()
	a := memoryStoreMessage(t, s, room, "这篇文章结尾把同一件事解释了两遍。", now())
	b := memoryStoreMessage(t, s, room, "这里的按钮标签也重复了。", now())
	const rejected = "凡事都喜欢极简"
	memoryStoreApply(t, s, b,
		UserMemoryChange{Action: "upsert", LocalID: "text", Body: a.Body, Kind: "stated", SourceIDs: []string{a.ID}},
		UserMemoryChange{Action: "upsert", LocalID: "design", Body: b.Body, Kind: "stated", SourceIDs: []string{b.ID}},
		UserMemoryChange{Action: "upsert", Body: rejected, Kind: "inferred", BasedOn: []string{"text", "design"}})
	old := memoryStoreRead(t, s, "", now())[rejected]
	denial := memoryStoreMessage(t, s, room, "我没说我偏爱极简，我只是嫌那两处重复。", now())
	const reason = "两处删改只能说明当时有重复"
	memoryStoreApply(t, s, denial, UserMemoryChange{Action: "retire", ID: old.ID, Reason: reason, SourceIDs: []string{denial.ID}})
	if seen := memoryStoreRead(t, s, actor.ID, now()); len(seen) != 2 || seen[rejected].ID != "" {
		t.Fatal(seen)
	}

	// 换到一个从未谈及这次纠正的聊天。模型看到两条旧依据时能找到撤销原因，
	// 还能用既有的来源回读协议取到本人原话。同样的依据允许得出更窄的结论。
	other, err := s.CreateConversation("另一次讨论", "direct", []string{actor.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	memoryStoreMessage(t, s, other, "我们接着聊上次那两处改动。", now())
	const narrower = "上次两处删改都针对重复说明"
	calls := 0
	e := NewEngine(s, modelFunc(func(_ context.Context, msgs []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		calls++
		var in userMemoryReviewInput
		if err := json.Unmarshal([]byte(msgs[1].Content), &in); err != nil {
			t.Fatal(err)
		}
		if calls == 1 {
			if len(in.Corrections) != 0 || len(in.Entries) != 0 {
				t.Fatal("仅看目录便夹带了无关纠正")
			}
			return jsonReply(map[string]any{"read_entry_ids": old.BasedOn}), nil
		}
		if len(in.Before) != 0 || len(in.Corrections) != 1 {
			t.Fatal(in)
		}
		n := in.Corrections[0]
		if n.ID != old.ID || n.Rejected != rejected || n.Reason != reason || !slices.Equal(n.BasedOn, old.BasedOn) || !slices.Equal(n.SourceIDs, []string{denial.ID}) {
			t.Fatal(n)
		}
		if calls == 2 {
			return jsonReply(map[string]any{"read_source_ids": n.SourceIDs}), nil
		}
		if calls != 3 || len(in.Sources) != 1 || in.Sources[0].ID != denial.ID || in.Sources[0].Text != denial.Body {
			t.Fatal(in.Sources)
		}
		return jsonReply(map[string]any{"changes": []UserMemoryChange{{Action: "upsert", Kind: "inferred", Body: narrower, BasedOn: old.BasedOn}}}), nil
	}), testConfig())
	if ok, err := e.reviewUserMemory(ctx, other.ID); !ok || err != nil {
		t.Fatal(ok, err)
	}
	all := memoryStoreRead(t, s, "", now())
	if len(all) != 3 || all[narrower].ID == "" || all[rejected].ID != "" {
		t.Fatal(all)
	}

	// 原依据随后获得新信息。遗忘已撤销的判断要针对它当时的证据组合，
	// 不能把后来才出现的证据一并封存。
	extra := memoryStoreMessage(t, s, other, "后来那篇稿子还有字数限制。", now())
	memoryStoreApply(t, s, extra, UserMemoryChange{Action: "upsert", ID: all[a.Body].ID, SourceIDs: []string{extra.ID}})
	forget := memoryStoreMessage(t, s, other, "请忘掉之前那个关于极简的判断。", now())
	memoryStoreApply(t, s, forget, UserMemoryChange{Action: "forget", ID: old.ID, ForgetRequestID: forget.ID, ForgetRequestQuote: forget.Body})
	snap, err := s.UserMemorySnapshot(ctx, other.ID)
	if err != nil || len(snap.Corrections) != 0 || len(snap.Entries) != 3 || slices.Contains(snap.BlockedSourceIDs, a.ID) || slices.Contains(snap.BlockedSourceIDs, b.ID) {
		t.Fatal(snap, err)
	}

}

func TestUserMemoryForgetEvidenceRemovesOnlyLinkedCorrection(t *testing.T) {
	s, room, _ := fixture(t)
	a := memoryStoreMessage(t, s, room, "朋友给我借了个相机。", now())
	b := memoryStoreMessage(t, s, room, "今天替同事拿了场刊。", now())
	memoryStoreApply(t, s, b, UserMemoryChange{Action: "upsert", Body: "喜欢摄影", Kind: "inferred", SourceIDs: []string{a.ID}},
		UserMemoryChange{Action: "upsert", Body: "喜欢戏剧", Kind: "inferred", SourceIDs: []string{b.ID}})
	items := memoryStoreRead(t, s, "", now())
	c := memoryStoreMessage(t, s, room, "这两次只是顺手帮忙。关于爱好的两个判断都不对。", now())
	memoryStoreApply(t, s, c, UserMemoryChange{Action: "retire", ID: items["喜欢摄影"].ID, SourceIDs: []string{c.ID}, Reason: "借用相机不能说明爱好"},
		UserMemoryChange{Action: "retire", ID: items["喜欢戏剧"].ID, SourceIDs: []string{c.ID}, Reason: "当时替同事取件"})
	// 没有保留下来的活跃条目。重读场刊那条聊天时仍须附对应纠正，
	// 遗忘相机出处则要单独移除它的纠正，不能因同在一次更正里而误删另一个。
	forget := memoryStoreMessage(t, s, room, "忘掉当时借相机的事。", now())
	memoryStoreApply(t, s, forget, UserMemoryChange{Action: "forget", SourceIDs: []string{a.ID}, ForgetRequestID: forget.ID, ForgetRequestQuote: forget.Body})
	snap, err := s.UserMemorySnapshot(t.Context(), room.ID)
	if err != nil || len(snap.Entries) != 0 || len(snap.Corrections) != 1 || snap.Corrections[0].Rejected != "喜欢戏剧" {
		t.Fatal(snap, err)
	}
	in := userMemoryReviewInput{New: []userMemoryMessage{{ID: forget.ID}}}
	if len(in.relatedCorrections(snap.Corrections)) != 0 {
		t.Fatal("无关的输入带出了旧判断")
	}
	in.Sources = []userMemoryMessage{{ID: b.ID}}
	if got := in.relatedCorrections(snap.Corrections); len(got) != 1 || !slices.Equal(got[0].SourceIDs, []string{c.ID}) {
		t.Fatal(got)
	}
}

// 个人中心的自述可间接支撑多层判断。模型重读最初自述时也能看到纠正理由；
// 本人遗忘这项自述后，撤回的判断也应退出整理者能收到的材料。
func TestUserMemoryCorrectionUsesPersonalEntryID(t *testing.T) {
	s, room, _ := fixture(t)
	ctx := t.Context()
	root, err := s.AddUserUnderstanding(ctx, "我在给朋友做一本相册", false, UserUnderstandingTiming{})
	if err != nil {
		t.Fatal(err)
	}
	msg := memoryStoreMessage(t, s, room, "我们聊到那本相册。", now())
	memoryStoreApply(t, s, msg,
		UserMemoryChange{Action: "upsert", LocalID: "album", Kind: "inferred", Body: "最近在编排照片", BasedOn: []string{root.ID}},
		UserMemoryChange{Action: "upsert", Kind: "inferred", Body: "把摄影当作长期爱好", BasedOn: []string{"album"}})
	top := memoryStoreRead(t, s, "", now())["把摄影当作长期爱好"]
	denial := memoryStoreMessage(t, s, room, "只是替朋友排一下相册。", now())
	memoryStoreApply(t, s, denial, UserMemoryChange{Action: "retire", ID: top.ID, Reason: "这是一次帮忙", SourceIDs: []string{denial.ID}})
	snap, err := s.UserMemorySnapshot(ctx, room.ID)
	if err != nil {
		t.Fatal(err)
	}
	in := userMemoryReviewInput{Entries: []UserUnderstanding{root}}
	if got := in.relatedCorrections(snap.Corrections); len(got) != 1 || got[0].ID != top.ID || got[0].Reason != "这是一次帮忙" {
		t.Fatalf("回读最初自述时缺少相关纠正：%+v", got)
	}
	if err := s.ForgetUserUnderstanding(ctx, root.ID, root.Revision); err != nil {
		t.Fatal(err)
	}
	snap, err = s.UserMemorySnapshot(ctx, room.ID)
	if err != nil || len(snap.Corrections) != 0 {
		t.Fatal(snap.Corrections, err)
	}
}
