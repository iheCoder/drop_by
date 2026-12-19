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

	"drop_by/internal/dropby/tools/memory"
)

// 跨聊天一起整理，包括未收到回复的私聊和超过旧批量的积压。
// 模型阅读期间新来的消息留到下轮，重建引擎后仍按各自的进度接续。
func TestUserMemoryReviewContinuesAcrossRoomsAndRestart(t *testing.T) {
	s, group, peer := fixture(t)
	private, err := s.CreateConversation("私人的技术交流", "direct", []string{peer.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	first := userMessage(private, "你以后多给我介绍交通史吧")
	first.Mentions = []string{peer.ID}
	if err = s.AddUserMessage(first, time.Hour); err != nil {
		t.Fatal(err)
	}
	var last Message
	for range 40 {
		last = memoryStoreMessage(t, s, group, "请再找找路桥史的素材。", now())
	}
	var later Message
	calls := 0
	model := finishAfterRemember(func(ctx context.Context, msgs []ChatMessage, defs []ToolDefinition, jsonOnly bool) (ChatMessage, error) {
		calls++
		var in userMemoryReviewInput
		if err := json.Unmarshal([]byte(msgs[1].Content), &in); err != nil {
			t.Fatal(err)
		}
		usage, _ := ctx.Value(usageCallKey{}).(usageCall)
		if !strings.Contains(msgs[0].Content, "JSON") || sceneFromContext(ctx) != sceneUserMemory || usage.purpose != "user_memory" || !jsonOnly || len(defs) != 2 || asJSON(defs[1]) != asJSON(memory.Remember()) || asJSON(defs[0]) != asJSON(memory.Recall()) {
			t.Fatal(usage, defs)
		}
		switch calls {
		case 1:
			if len(in.Chats) != 2 || usage.room != "" || len(in.Chats[1].New) != 40 || in.Chats[1].New[39].ID != last.ID {
				t.Fatal(in)
			}
			chat := in.Chats[0]
			if chat.Room.ID != private.ID || chat.Room.Kind != "direct" || !slices.Equal(chat.Room.Members, []userMemoryPeer{{peer.ID, peer.Name}}) || len(chat.New) != 1 || chat.New[0].ID != first.ID || !slices.Equal(chat.New[0].Mentions, first.Mentions) {
				t.Fatal(chat)
			}
			later = memoryStoreMessage(t, s, group, "今天继续。", now())
			return dreamSubmit(map[string]any{"changes": []UserMemoryChange{{Action: "upsert", Kind: "inferred", Body: "喜欢了解交通史", SourceIDs: []string{first.ID, last.ID}}}}), nil
		case 2:
			if len(in.Chats) != 1 || len(in.Chats[0].New) != 1 || in.Chats[0].New[0].ID != later.ID || len(in.Index) != 1 || len(in.Events) != 0 {
				t.Fatal(in)
			}
			return jsonReply(map[string]bool{"done": true}), nil
		default:
			t.Fatal("已完成的批次再次发出了请求")
		}
		return ChatMessage{}, nil
	})
	for _, want := range []bool{true, true, false} {
		if ok, err := NewEngine(s, model, testConfig()).reviewUserMemory(t.Context()); err != nil || ok != want {
			t.Fatal(ok, err)
		}
	}
}

// 不存在的消息、没有指定遗忘对象的调用均返回错误，未完成不确认进度。
func TestUserMemoryReviewRejectsInvalidProposalAcrossRooms(t *testing.T) {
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
	model := finishAfterRemember(func(ctx context.Context, msgs []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		calls++
		switch calls {
		case 1:
			return dreamSubmit(map[string]any{"changes": []UserMemoryChange{{Action: "upsert", Kind: "stated", Body: "凭空引用消息", SourceIDs: []string{"unseen"}}}}), nil
		case 2:
			if !strings.Contains(msgs[len(msgs)-1].Content, "消息依据已撤回或不存在") {
				t.Fatal(msgs[len(msgs)-1])
			}
			return dreamSubmit(map[string]any{"changes": []UserMemoryChange{{Action: "forget", SourceIDs: []string{a.ID}}}}), nil
		case 3:
			if !strings.Contains(msgs[len(msgs)-1].Content, "遗忘缺少对象") {
				t.Fatal(msgs[len(msgs)-1])
			}
			return jsonReply(map[string]any{"unexpected": true}), nil
		default:
			return ChatMessage{}, errors.New("意外重复整理")
		}
	})
	cfg := testConfig()
	e := NewEngine(s, model, cfg)
	if _, err = e.reviewUserMemory(t.Context()); err == nil || !strings.Contains(err.Error(), "未确认完成") || calls != 3 {
		t.Fatal(err, calls)
	}
	snap, err := s.UserMemorySnapshot(t.Context())
	if err != nil || len(snap.Cursors) != 0 || len(snap.Entries) != 0 || len(snap.BlockedSourceIDs) != 0 {
		t.Fatalf("失败改变了档案或游标：%+v %v", snap, err)
	}
}

// 从正常 Engine.Run 入口启动，先收到成员发言，随后真人引用一条早于本轮的旧问题。
// 回复的原话也能核对；省略整理场景时，应使用 member_settings 指定的供应商与模型。
func TestUserMemoryStartsInEngineAndIncludesReplyOutsidePage(t *testing.T) {
	cfg, err := decodeConfig(strings.NewReader(`user_memory: {review_interval: 10ms}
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
		for _, m := range []Message{q, userMessage(room, "另一件事"), aside, a} {
			if err := insertMessage(tx, m); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	snap, err := s.UserMemorySnapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ApplyUserMemory(t.Context(), snap, map[string]int64{room.ID: snap.ThroughSeq - 1}, nil); err != nil {
		t.Fatal(err)
	}
	got := make(chan userMemoryReviewInput, 1)
	model := modelFunc(func(ctx context.Context, msgs []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		if !strings.Contains(msgs[0].Content, "JSON") || sceneFromContext(ctx) != sceneUserMemory {
			return ChatMessage{}, errors.New("意外模型场景")
		}
		var in userMemoryReviewInput
		if err := json.Unmarshal([]byte(msgs[1].Content), &in); err != nil {
			return ChatMessage{}, err
		}
		got <- in
		return jsonReply(map[string]bool{"done": true}), nil
	})
	e := NewEngine(s, model, cfg)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { e.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	select {
	case batch := <-got:
		in := batch.Chats[0]
		if len(in.New) != 1 || in.New[0].ID != a.ID || len(in.Before) != 2 || in.Before[1].ID != aside.ID || len(in.Sources) != 1 || in.Sources[0].ID != q.ID {
			t.Fatalf("引用原话未跨过批次边界：%+v", in)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("正常启动未调度用户理解")
	}
}

// 这些场景中的模型收到成功回执后就确认整理完成。失败回执交还给具体场景处理。
func finishAfterRemember(next modelFunc) modelFunc {
	return func(ctx context.Context, msgs []ChatMessage, defs []ToolDefinition, jsonOnly bool) (ChatMessage, error) {
		if len(msgs) >= 4 && msgs[len(msgs)-1].Role == "tool" {
			calls := msgs[len(msgs)-2].ToolCalls
			var result struct{ Changes []memoryReceiptItem }
			if len(calls) == 1 && calls[0].Function.Name == "remember" &&
				json.Unmarshal([]byte(msgs[len(msgs)-1].Content), &result) == nil && len(result.Changes) > 0 {
				return jsonReply(map[string]bool{"done": true}), nil
			}
		}
		return next(ctx, msgs, defs, jsonOnly)
	}
}

func dreamSubmit(args any) ChatMessage {
	return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{toolCall("remember", args)}}
}

// 目录和原话沿用正式 recall 的回执，检查真实交付给下一次模型请求的内容。
func dreamLookup(args map[string]any) ChatMessage {
	return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{toolCall("recall", args)}}
}

type dreamReceipt struct {
	Entry       UserUnderstanding      `json:"user_context"`
	Messages    []Message              `json:"messages"`
	Message     Message                `json:"message"`
	Corrections []userMemoryCorrection `json:"prior_corrections"`
	Next        int                    `json:"next_offset"`
}

func dreamResult(t *testing.T, msgs []ChatMessage) dreamReceipt {
	t.Helper()
	last := msgs[len(msgs)-1]
	var result dreamReceipt
	if last.Role != "tool" || last.ToolCallID != msgs[len(msgs)-2].ToolCalls[0].ID || json.Unmarshal([]byte(last.Content), &result) != nil || strings.Contains(last.Content, "\"error\"") {
		t.Fatal(last)
	}
	return result
}

// 首轮能跨领域浏览旧条目，只有点选后才收到长理由和原始出处。
func TestUserMemoryReviewStartsWithIndexAndOpensDetails(t *testing.T) {
	s, c, _ := fixture(t)
	seed := userMessage(c, "最近在修一台便携录音机。")
	next := userMessage(c, "有时也把修理过程画下来。")
	if err := s.AddUserMessage(seed, time.Hour); err != nil {
		t.Fatal(err)
	}
	snap, err := s.UserMemorySnapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var seq int64
	if err = s.db.QueryRow("SELECT seq FROM messages WHERE id=?", seed.ID).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	if err = s.ApplyUserMemory(t.Context(), snap, map[string]int64{c.ID: seq}, []UserMemoryChange{{Action: "upsert", Body: "近期修复便携录音机。", Kind: "stated", SourceIDs: []string{seed.ID}, Reason: strings.Repeat("上次修订的完整依据。", 50)}}); err != nil {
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
			if strings.Contains(messages[1].Content, "上次修订的完整依据") {
				t.Fatal("第一次请求带上了未点选的旧详情")
			}
			gotIndex = true
			return dreamLookup(map[string]any{"id": input.Index[0].ID}), nil
		}
		entry := dreamResult(t, messages).Entry
		gotOriginal = entry.ID == input.Index[0].ID && strings.HasSuffix(entry.Reason, "修订的完整依据。") && slices.Equal(entry.SourceIDs, []string{seed.ID})
		return jsonReply(map[string]bool{"done": true}), nil
	}), testConfig())
	if ok, err := e.reviewUserMemory(t.Context()); err != nil || !ok || !gotIndex || !gotOriginal {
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
	const body = "这两个月在练合唱"
	end := time.Now().AddDate(0, 2, 0).UTC().Format(time.RFC3339)
	first := memoryStoreMessage(t, s, private, "这两个月在练合唱，为了给姐姐庆生。", now())
	practiceID := memoryStoreBase(t, s, UserMemoryChange{Action: "upsert", Body: body, Kind: "stated", SourceIDs: []string{first.ID},
		ValidUntil: &end, Reason: "为了给姐姐庆生"})
	memoryStoreApply(t, s, first,
		UserMemoryChange{Action: "upsert", Body: "近期在做排练准备", Kind: "inferred", BasedOn: []string{practiceID}})
	entry := memoryStoreRead(t, s, "", now())[body]
	if err := s.EditUserUnderstanding(t.Context(), entry.ID, entry.Revision, body, true, UserUnderstandingTiming{TimeScope: entry.TimeScope, ValidUntil: entry.ValidUntil}); err != nil {
		t.Fatal(err)
	}

	// 压缩索引里可见截止时刻。模型仅交回群里这次的来源，省略旧正文、
	// 期限、线索和旧依据，一次追加即可。群里的独立约定也能单独保存。
	second := memoryStoreMessage(t, s, group, "我还在练合唱。这周五我们合排。", now())
	calls := 0
	e := NewEngine(s, finishAfterRemember(func(_ context.Context, msgs []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		calls++
		var in userMemoryReviewInput
		if err := json.Unmarshal([]byte(msgs[1].Content), &in); err != nil {
			t.Fatal(err)
		}
		if calls != 1 || !slices.ContainsFunc(in.Index, func(row userMemoryEntryIndex) bool {
			return row.ID == entry.ID && row.ValidUntil == end
		}) {
			t.Fatalf("压缩请求缺少原期限或多调了一次模型：%+v", in)
		}
		return dreamSubmit(map[string]any{"changes": []map[string]any{
			{"action": "upsert", "id": entry.ID, "source_ids": []string{second.ID}},
			{"action": "upsert", "body": "这周五约了合排", "kind": "stated", "source_ids": []string{second.ID}},
		}}), nil
	}), testConfig())
	if ok, err := e.reviewUserMemory(t.Context()); !ok || err != nil {
		t.Fatal(ok, err)
	}
	owner := memoryStoreRead(t, s, "", end)
	u := owner[body]
	if !slices.Equal(u.SourceIDs, []string{first.ID, second.ID}) || u.ValidUntil != end ||
		!u.Historical || !u.Shared || u.Reason != entry.Reason || owner["近期在做排练准备"].ID == "" {
		t.Fatalf("补证后原来的出处、推断或时间线索丢失：%+v", owner)
	}
	seen := memoryStoreRead(t, s, reader.ID, now())
	if seen[body].ID != entry.ID || seen[body].Reason != "" || len(seen[body].SourceIDs) != 0 || seen["这周五约了合排"].ID == "" {
		t.Fatalf("群成员应读到共享结论和群内的独立约定：%+v", seen)
	}
	repeat := memoryStoreMessage(t, s, group, "就是之前说的两次。", now())
	memoryStoreApply(t, s, repeat, UserMemoryChange{Action: "upsert", ID: entry.ID, SourceIDs: []string{second.ID, first.ID}})
	owner = memoryStoreRead(t, s, "", now())
	if !owner[body].Shared || owner["近期在做排练准备"].ID == "" || owner[body].Reason != entry.Reason {
		t.Fatalf("仅把同一组依据换个顺序不应撤销分享或推断：%+v", owner)
	}

	// 模型明确说明旧出处有误时，才替换来源；旧理由、分享及未重核的下游
	// 判断到此结束。显式空数组和空字符串也与省略有不同效果。
	third := memoryStoreMessage(t, s, group, "现在是常规训练，跟庆生没有关系。", now())
	var patch UserMemoryChange
	if err := json.Unmarshal([]byte(asJSON(map[string]any{"action": "upsert", "id": entry.ID, "source_ids": []string{third.ID},
		"remove_source_ids": []string{first.ID, second.ID}, "valid_until": ""})), &patch); err != nil {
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
	before, err := s.UserMemorySnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	old := before.Entries[0]

	// 同一批引用同一条消息，新偏好先于遗忘出现在模型输出里。首次模拟
	// 移除全部依据，确认失败不会单独移除原话、删除旧事实或推进游标。
	attempt := 0
	interrupted := errors.New("收到工具错误后中断")
	e := NewEngine(s, finishAfterRemember(func(_ context.Context, msgs []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		attempt++
		if attempt == 2 {
			if !strings.Contains(msgs[len(msgs)-1].Content, ErrInvalidUserUnderstanding.Error()) {
				t.Fatal(msgs[len(msgs)-1])
			}
			return ChatMessage{}, interrupted
		}
		changes := []UserMemoryChange{
			{Action: "upsert", Kind: "stated", Body: "喝浅烘时喜欢花香", SourceIDs: []string{mixed.ID}},
			{Action: "forget", ID: old.ID, SourceIDs: []string{mixed.ID}},
		}
		if attempt == 1 {
			changes[0].SourceIDs = []string{old.ID, mixed.ID}
			changes[0].RemoveSourceIDs = []string{mixed.ID, old.ID}
		}
		return dreamSubmit(map[string]any{"changes": changes}), nil
	}), testConfig())
	if _, err := e.reviewUserMemory(ctx); !errors.Is(err, interrupted) {
		t.Fatalf("预期整个批次回滚：%v", err)
	}
	failed, err := s.UserMemorySnapshot(ctx)
	if err != nil || failed.Epoch != before.Epoch || failed.Cursors[room.ID] != before.Cursors[room.ID] || len(failed.Entries) != 1 || failed.Entries[0].ID != old.ID {
		t.Fatalf("失败留下了部分写入：%+v %v", failed, err)
	}
	reads, err := s.userMemoryMessages(ctx, "m.id=?", mixed.ID)
	if err != nil || len(reads) != 1 || reads[0].Text != mixed.Body {
		t.Fatal("失败时已经改写了给整理者的原话", reads, err)
	}
	if ok, err := e.reviewUserMemory(ctx); !ok || err != nil {
		t.Fatal(ok, err)
	}

	// 重新打开数据库。旧事实已经撤出，原聊天仍完整；「关于我」和成员
	// 主动查到的新依据保留完整消息，不猜测应裁剪哪一句。
	dir := filepath.Dir(s.path)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	saved, err := reopened.UserMemorySnapshot(ctx)
	if err != nil || saved.Cursors[room.ID] != mixed.Seq || len(saved.Entries) != 1 || saved.Entries[0].ID == old.ID ||
		!slices.Equal(saved.Entries[0].SourceIDs, []string{mixed.ID}) || slices.Contains(saved.BlockedSourceIDs, first.ID) {
		t.Fatalf("重启后缺少新偏好或遗忘没有生效：%+v %v", saved, err)
	}
	current := saved.Entries[0]
	handler := NewHandler(NewEngine(reopened, nil, testConfig()))
	resp := preferenceRequest(handler, http.MethodGet, "/api/profile/understanding/"+current.ID+"/sources", nil)
	var detail struct{ Messages []Message }
	if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &detail) != nil || len(detail.Messages) != 1 ||
		detail.Messages[0].Body != mixed.Body || detail.Messages[0].ID != mixed.ID || detail.Messages[0].CreatedAt != mixed.CreatedAt {
		t.Fatalf("个人中心未显示新事实的原话：%s", resp.Body)
	}
	recall, err := reopened.recall(ctx, actor.ID, recallRequest{ID: current.ID, SourceBodies: true})
	if err != nil || !strings.Contains(asJSON(recall), mixed.Body) {
		t.Fatal("成员读取的依据与个人中心不一致", recall, err)
	}
	chat, err := reopened.Messages(room.ID, 0, 10)
	if err != nil || !slices.ContainsFunc(chat, func(m Message) bool { return m.ID == mixed.ID && m.Body == mixed.Body }) {
		t.Fatal("记忆整理改动了原聊天", chat, err)
	}

	// 新的互动只消费一次。实际送给后续整理模型的前文和按 ID 回读都使用
	// 同一原话。用户只遗忘旧偏好，早先聊天里的独立来源仍可阅读。
	follow := memoryStoreMessage(t, reopened, room, "周日照常见。", now())
	calls := 0
	next := NewEngine(reopened, modelFunc(func(_ context.Context, msgs []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		calls++
		var in userMemoryReviewInput
		if err := json.Unmarshal([]byte(msgs[1].Content), &in); err != nil ||
			len(in.Chats[0].New) != 1 || in.Chats[0].New[0].ID != follow.ID || !slices.ContainsFunc(in.Chats[0].Before, func(m userMemoryMessage) bool { return m.ID == mixed.ID && m.Text == mixed.Body }) {
			t.Fatalf("后续整理拿到的上下文不对：%+v %v", in, err)
		}
		return jsonReply(map[string]bool{"done": true}), nil
	}), testConfig())
	if ok, err := next.reviewUserMemory(ctx); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := next.reviewUserMemory(ctx); ok || err != nil || calls != 1 {
		t.Fatal("已经整理过的同一批被重复消费", ok, err, calls)
	}
}

func TestUserMemoryReviewReconsidersOwnerTimingChange(t *testing.T) {
	s, room, _ := fixture(t)
	first := memoryStoreMessage(t, s, room, "接下来几个月在外地实习。", now())
	const place = "在外地实习"
	const inference = "这几个月可能不便参加本地排练"
	tripID := memoryStoreBase(t, s, UserMemoryChange{Action: "upsert", Body: place, Kind: "stated", SourceIDs: []string{first.ID}})
	memoryStoreApply(t, s, first,
		UserMemoryChange{Action: "upsert", Body: inference, Kind: "inferred", BasedOn: []string{tripID}})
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
	e := NewEngine(s, finishAfterRemember(func(_ context.Context, msgs []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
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
		return dreamSubmit(map[string]any{"changes": []UserMemoryChange{{Action: "retire", ID: after[inference].ID, Reason: "本人已说明下周能回来"}}}), nil
	}), testConfig())
	if ok, err := e.reviewUserMemory(t.Context()); !ok || err != nil {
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
	textID := memoryStoreBase(t, s, UserMemoryChange{Action: "upsert", Body: a.Body, Kind: "stated", SourceIDs: []string{a.ID}})
	designID := memoryStoreBase(t, s, UserMemoryChange{Action: "upsert", Body: b.Body, Kind: "stated", SourceIDs: []string{b.ID}})
	memoryStoreApply(t, s, b,
		UserMemoryChange{Action: "upsert", Body: rejected, Kind: "inferred", BasedOn: []string{textID, designID}})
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
	e := NewEngine(s, finishAfterRemember(func(_ context.Context, msgs []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		calls++
		var in userMemoryReviewInput
		if err := json.Unmarshal([]byte(msgs[1].Content), &in); err != nil {
			t.Fatal(err)
		}
		if calls == 1 {
			if len(in.Corrections) != 0 {
				t.Fatal("仅看目录便夹带了无关纠正")
			}
			return dreamLookup(map[string]any{"id": old.BasedOn[0]}), nil
		}
		result := dreamResult(t, msgs)
		if calls == 2 {
			if len(result.Corrections) != 1 {
				t.Fatal(result)
			}
			n := result.Corrections[0]
			if n.ID != old.ID || n.Rejected != rejected || n.Reason != reason || !slices.Equal(n.BasedOn, old.BasedOn) || !slices.Equal(n.SourceIDs, []string{denial.ID}) {
				t.Fatal(n)
			}
			return dreamLookup(map[string]any{"id": denial.ID}), nil
		}
		if calls != 3 || result.Message.ID != denial.ID || result.Message.Body != denial.Body {
			t.Fatal(result)
		}
		return dreamSubmit(map[string]any{"changes": []UserMemoryChange{{Action: "upsert", Kind: "inferred", Body: narrower, SourceIDs: old.BasedOn}}}), nil
	}), testConfig())
	if ok, err := e.reviewUserMemory(ctx); !ok || err != nil {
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
	memoryStoreApply(t, s, forget, UserMemoryChange{Action: "forget", ID: old.ID, SourceIDs: []string{forget.ID}})
	snap, err := s.UserMemorySnapshot(ctx)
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
	memoryStoreApply(t, s, forget, UserMemoryChange{Action: "forget", SourceIDs: []string{forget.ID, a.ID}})
	snap, err := s.UserMemorySnapshot(t.Context())
	if err != nil || len(snap.Entries) != 0 || len(snap.Corrections) != 1 || snap.Corrections[0].Rejected != "喜欢戏剧" {
		t.Fatal(snap, err)
	}
	seen := map[string]bool{forget.ID: true}
	if len(relatedCorrections(snap.Corrections, seen)) != 0 {
		t.Fatal("无关的输入带出了旧判断")
	}
	seen[b.ID] = true
	if got := relatedCorrections(snap.Corrections, seen); len(got) != 1 || !slices.Equal(got[0].SourceIDs, []string{c.ID}) {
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
	albumID := memoryStoreBase(t, s, UserMemoryChange{Action: "upsert", Kind: "inferred", Body: "最近在编排照片", BasedOn: []string{root.ID}})
	memoryStoreApply(t, s, msg,
		UserMemoryChange{Action: "upsert", Kind: "inferred", Body: "把摄影当作长期爱好", BasedOn: []string{albumID}})
	top := memoryStoreRead(t, s, "", now())["把摄影当作长期爱好"]
	denial := memoryStoreMessage(t, s, room, "只是替朋友排一下相册。", now())
	memoryStoreApply(t, s, denial, UserMemoryChange{Action: "retire", ID: top.ID, Reason: "这是一次帮忙", SourceIDs: []string{denial.ID}})
	snap, err := s.UserMemorySnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{root.ID: true}
	if got := relatedCorrections(snap.Corrections, seen); len(got) != 1 || got[0].ID != top.ID || got[0].Reason != "这是一次帮忙" {
		t.Fatalf("回读最初自述时缺少相关纠正：%+v", got)
	}
	if err := s.ForgetUserUnderstanding(ctx, root.ID, root.Revision); err != nil {
		t.Fatal(err)
	}
	snap, err = s.UserMemorySnapshot(ctx)
	if err != nil || len(snap.Corrections) != 0 {
		t.Fatal(snap.Corrections, err)
	}
}

// 两次没形成记忆的交流仍在旧聊天里。通过正式工具检索与回读，核对这次确实能把
// 先前未进入目录的原话作为依据；SQL 和快捷查询可以在同一轮配对返回。
func TestUserMemoryReviewFindsUnrecordedEvidence(t *testing.T) {
	s, room, member := fixture(t)
	other, err := s.CreateConversation("图纸", "direct", []string{member.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	old := memoryStoreMessage(t, s, room, "我会先对照旧地图，再去现场走访。", now())
	memoryStoreApply(t, s, old)
	fresh := memoryStoreMessage(t, s, other, "这次还是想先对照旧地图。", now())
	calls := 0
	e := NewEngine(s, finishAfterRemember(func(ctx context.Context, msgs []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		calls++
		switch calls {
		case 1:
			if strings.Contains(msgs[1].Content, old.ID) {
				t.Fatal("无新发言的聊天自动进入材料")
			}
			return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{
				toolCall("recall", map[string]any{"keyword": "旧地图", "types": []string{"message"}}),
				toolCall("recall", map[string]any{"sql": "SELECT count(*) FROM messages WHERE author_id='user'"}),
			}}, nil
		case 2:
			if len(msgs) != 5 || msgs[3].ToolCallID != msgs[2].ToolCalls[0].ID || msgs[4].ToolCallID != msgs[2].ToolCalls[1].ID ||
				!strings.Contains(msgs[3].Content, old.ID) || !strings.Contains(msgs[4].Content, "[[2]]") {
				t.Fatal(msgs[2:])
			}
			return dreamLookup(map[string]any{"id": old.ID, "conversation_id": room.ID}), nil
		case 3:
			if dreamResult(t, msgs).Message.Body != old.Body {
				t.Fatal(msgs[2:])
			}
			return dreamSubmit(map[string]any{"changes": []UserMemoryChange{{Action: "upsert", Kind: "inferred", Body: "走访前喜欢对照旧地图", SourceIDs: []string{old.ID, fresh.ID}}}}), nil
		}
		return ChatMessage{}, errors.New("重复调用")
	}), testConfig())
	if ok, err := e.reviewUserMemory(t.Context()); !ok || err != nil {
		t.Fatal(ok, err)
	}
	entry := memoryStoreRead(t, s, "", now())["走访前喜欢对照旧地图"]
	if !slices.Equal(entry.SourceIDs, []string{old.ID, fresh.ID}) {
		t.Fatal(entry)
	}
}

// 没有新消息，仅本人在个人中心订正，也要让整理者看到依赖链。
// 合并失败后在同一轮拿到错误并修正，合并来源，已有关联指向保留的条目，不会把合并当作否定。
func TestUserMemoryReviewEntryChangesAndMerge(t *testing.T) {
	s, room, _ := fixture(t)
	ctx := t.Context()
	a := memoryStoreMessage(t, s, room, "我出差通常坐火车。", now())
	b := memoryStoreMessage(t, s, room, "去开会我一般选铁路。", now())
	railID := memoryStoreBase(t, s, UserMemoryChange{Action: "upsert", Kind: "inferred", Body: "外出总是坐火车", SourceIDs: []string{b.ID}})
	memoryStoreApply(t, s, b,
		UserMemoryChange{Action: "upsert", Kind: "stated", Body: "出差通常坐火车", SourceIDs: []string{a.ID}},
		UserMemoryChange{Action: "upsert", Kind: "inferred", Body: "行程优先考虑铁路", BasedOn: []string{railID}})
	items := memoryStoreRead(t, s, "", now())
	keep, dup, child := items["出差通常坐火车"], items["外出总是坐火车"], items["行程优先考虑铁路"]
	if err := s.EditUserUnderstanding(ctx, dup.ID, dup.Revision, "出差通常选铁路", false, UserUnderstandingTiming{}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	e := NewEngine(s, finishAfterRemember(func(_ context.Context, msgs []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		calls++
		var in userMemoryReviewInput
		if err := json.Unmarshal([]byte(msgs[1].Content), &in); err != nil {
			t.Fatal(err)
		}
		if len(in.Chats) != 0 || len(in.Events) != 1 || in.Events[0].ID != dup.ID || in.Events[0].By != "user" || in.Events[0].Action != "updated" ||
			!slices.Equal(in.Events[0].Affected, []string{child.ID}) {
			t.Fatal(in)
		}
		id := dup.ID
		if calls == 1 {
			id = keep.ID
		} else if !strings.Contains(msgs[len(msgs)-1].Content, "重复处理合并条目") {
			t.Fatal(msgs[len(msgs)-1])
		}
		return dreamSubmit(map[string]any{"changes": []UserMemoryChange{{Action: "upsert", ID: keep.ID, MergeIDs: []string{id}},
			{Action: "upsert", ID: child.ID, Body: "出差规划可优先考虑铁路"}}}), nil
	}), testConfig())
	if ok, err := e.reviewUserMemory(ctx); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := e.reviewUserMemory(ctx); ok || err != nil || calls != 2 {
		t.Fatal(ok, err, calls)
	}
	snap, err := s.UserMemorySnapshot(ctx)
	if err != nil || len(snap.Pending) != 0 || len(snap.Corrections) != 0 || len(snap.Entries) != 2 {
		t.Fatal(snap, err)
	}
	index := understandingIndex(snap.Entries)
	if !slices.Equal(index[keep.ID].SourceIDs, []string{a.ID, b.ID}) || !slices.Equal(index[child.ID].BasedOn, []string{keep.ID}) || index[child.ID].Revision != child.Revision+1 || !index[keep.ID].OwnerOnly {
		t.Fatal(index)
	}
	if err = s.ForgetUserUnderstanding(ctx, keep.ID, index[keep.ID].Revision); err != nil {
		t.Fatal(err)
	}
	snap, err = s.UserMemorySnapshot(ctx)
	if err != nil || len(snap.Pending) != 1 || snap.Pending[0].Action != "deleted" || !slices.Equal(snap.Pending[0].Affected, []string{child.ID}) || strings.Contains(asJSON(snap.Pending), keep.Body) {
		t.Fatal(snap, err)
	}
}

// 在整理者等待模型时本人新增另一条，即使交回空改动，也只确认开始时的事件。
// 已经过去的调度时间跨重启保留，错过周期只需立即整理一次。
func TestUserMemoryReviewScheduleAndPendingBoundary(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := t.Context()
	if defaultUserMemoryInterval != 8*time.Hour {
		t.Fatal(defaultUserMemoryInterval)
	}
	delay, err := s.userMemoryDelay(ctx, defaultUserMemoryInterval)
	if err != nil || delay < 7*time.Hour || delay > 8*time.Hour {
		t.Fatal(delay, err)
	}
	if _, err = s.db.Exec("UPDATE user_memory_schedule SET last_run=?", time.Now().Add(-17*time.Hour).UnixNano()); err != nil {
		t.Fatal(err)
	}
	if delay, err = s.userMemoryDelay(ctx, defaultUserMemoryInterval); err != nil || delay != 0 {
		t.Fatal(delay, err)
	}
	first, err := s.AddUserUnderstanding(ctx, "我住在上海", false, UserUnderstandingTiming{})
	if err != nil {
		t.Fatal(err)
	}
	snap, err := s.UserMemorySnapshot(ctx)
	if err != nil || len(snap.Pending) != 1 || snap.Pending[0].ID != first.ID {
		t.Fatal(snap, err)
	}
	later, err := s.AddUserUnderstanding(ctx, "我在学吉他", false, UserUnderstandingTiming{})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ApplyUserMemory(ctx, snap, nil, nil); err != nil {
		t.Fatal(err)
	}
	snap, err = s.UserMemorySnapshot(ctx)
	if err != nil || len(snap.Pending) != 1 || snap.Pending[0].ID != later.ID {
		t.Fatal(snap, err)
	}
}

// 从“关于我”撤出的原话不再通过消息或经历的出处进入后台快捷查询。
// 原聊天仍能读，整理者执行原始 SQL 也不附加隐式条件。
func TestUserMemoryReviewRecallWithdrawnEvidence(t *testing.T) {
	s, c, m := fixture(t)
	ctx := context.WithValue(t.Context(), modelSceneKey{}, sceneUserMemory)
	old := memoryStoreMessage(t, s, c, "原话里的特有标记", now())
	e := NewEngine(s, nil, testConfig())
	w := latestChatWork(t, s, c.ID)
	note := saveTestExperience(t, e.Tools, c, m, w, memoryWrite{Body: "记录了一次讨论", SourceIDs: []string{old.ID}})
	mixed := memoryStoreMessage(t, s, c, "忘掉那段话。我更喜欢春天。", now())
	memoryStoreApply(t, s, mixed, UserMemoryChange{Action: "forget", SourceIDs: []string{mixed.ID, old.ID}},
		UserMemoryChange{Action: "upsert", Kind: "stated", Body: "更喜欢春天", SourceIDs: []string{mixed.ID}})
	for _, q := range []recallRequest{{ID: note.ID, SourceBodies: true}, {ID: mixed.ID}, {Room: c.ID, Types: []string{"message", "user_context"}}} {
		raw, err := s.recall(ctx, "", q)
		text := asJSON(raw)
		if err != nil || strings.Contains(text, old.Body) {
			t.Fatal(text, err)
		}
		if q.ID == note.ID && !strings.Contains(text, "unavailable") || q.ID == mixed.ID && !strings.Contains(text, mixed.Body) || q.ID == "" && !strings.Contains(text, "user_context") {
			t.Fatal(text)
		}
	}
	if _, err := s.recall(ctx, "", recallRequest{ID: old.ID}); err == nil {
		t.Fatal("已撤出的旧出处仍能打开")
	}
	raw, err := s.recall(t.Context(), m.ID, recallRequest{ID: old.ID})
	if err != nil || !strings.Contains(asJSON(raw), old.Body) {
		t.Fatal(raw, err)
	}
	raw, err = s.recall(ctx, "", recallRequest{SQL: "SELECT body FROM messages"})
	if err != nil || !strings.Contains(asJSON(raw), old.Body) {
		t.Fatal(raw, err)
	}
}

// 模型先写后查，再根据回读结果修订。两次写入都能收到实际版本，最后由模型确认完成。
func TestUserMemoryReviewInterleavesTools(t *testing.T) {
	s, room, _ := fixture(t)
	first := memoryStoreMessage(t, s, room, "周末常坐火车。", now())
	id := memoryStoreBase(t, s, UserMemoryChange{Action: "upsert", Body: "出行偏好铁路", Kind: "inferred", SourceIDs: []string{first.ID}})
	req := memoryStoreMessage(t, s, room, "记住，周末去杭州优先坐火车。", now())
	lookup := toolCall("recall", map[string]any{"id": id})
	edit := rememberCall(UserMemoryChange{Action: "upsert", ID: id, Body: "周末去杭州优先坐火车", Kind: "requested", SourceIDs: []string{req.ID}})
	calls := 0
	e := NewEngine(s, modelFunc(func(ctx context.Context, msgs []ChatMessage, defs []ToolDefinition, _ bool) (ChatMessage, error) {
		calls++
		switch calls {
		case 1:
			raw := asJSON(defs[1])
			for _, key := range []string{"time_scope", "local_id", "forget_request_quote", "request_message_id", "revision"} {
				if strings.Contains(raw, key) {
					t.Fatalf("多余参数 %s 仍在模型声明中", key)
				}
			}
			return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{edit, lookup}}, nil
		case 2:
			var saved struct{ Changes []memoryReceiptItem }
			var read dreamReceipt
			if len(msgs) != 5 || msgs[3].ToolCallID != edit.ID || msgs[4].ToolCallID != lookup.ID ||
				json.Unmarshal([]byte(msgs[3].Content), &saved) != nil || len(saved.Changes) != 1 || saved.Changes[0].Revision != 2 ||
				json.Unmarshal([]byte(msgs[4].Content), &read) != nil || read.Entry.Kind != "requested" || read.Entry.RequestedIn != req.ID {
				t.Fatal(msgs[2:])
			}
			return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{
				toolCall("recall", map[string]any{"id": first.ID}),
				rememberCall(UserMemoryChange{Action: "upsert", ID: id, RemoveSourceIDs: []string{first.ID}}),
			}}, nil
		case 3:
			if len(msgs) != 8 || !strings.Contains(msgs[6].Content, first.Body) || !strings.Contains(msgs[7].Content, `"revision":3`) {
				t.Fatal(msgs[2:])
			}
			return jsonReply(map[string]bool{"done": true}), nil
		}
		return ChatMessage{}, errors.New("多余的调用")
	}), testConfig())
	if ok, err := e.reviewUserMemory(t.Context()); !ok || err != nil {
		t.Fatal(ok, err)
	}
	snap, err := s.UserMemorySnapshot(t.Context())
	if err != nil || snap.Cursors[room.ID] != req.Seq || len(snap.Entries) != 1 || !slices.Equal(snap.Entries[0].SourceIDs, []string{req.ID}) || snap.Entries[0].Kind != "requested" {
		t.Fatal(snap, err)
	}
}

// 成功回执对应的条目已落盘，整理中断不会把未处理完的消息标成已完成。
func TestUserMemoryReviewInterruptedAfterWrite(t *testing.T) {
	s, room, _ := fixture(t)
	m := memoryStoreMessage(t, s, room, "我住苏州。", now())
	stop := errors.New("中断")
	e := NewEngine(s, modelFunc(func(_ context.Context, msgs []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		if len(msgs) == 2 {
			return dreamSubmit(map[string]any{"changes": []UserMemoryChange{{Action: "upsert", Kind: "stated", Body: "住苏州", SourceIDs: []string{m.ID}}}}), nil
		}
		return ChatMessage{}, stop
	}), testConfig())
	if ok, err := e.reviewUserMemory(t.Context()); ok || !errors.Is(err, stop) {
		t.Fatal(ok, err)
	}
	snap, err := s.UserMemorySnapshot(t.Context())
	if err != nil || snap.Cursors[room.ID] != 0 || len(snap.Entries) != 1 {
		t.Fatal(snap, err)
	}
	e = NewEngine(s, modelFunc(func(_ context.Context, msgs []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		var in userMemoryReviewInput
		if json.Unmarshal([]byte(msgs[1].Content), &in) != nil || len(in.Index) != 1 || in.Index[0].ID != snap.Entries[0].ID || in.Chats[0].New[0].ID != m.ID {
			t.Fatal(in)
		}
		return jsonReply(map[string]bool{"done": true}), nil
	}), testConfig())
	if ok, err := e.reviewUserMemory(t.Context()); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if after, err := s.UserMemorySnapshot(t.Context()); err != nil || after.Cursors[room.ID] != m.Seq || len(after.Entries) != 1 {
		t.Fatal(after, err)
	}
}
