package dropby

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// 回放倒水声：记忆只是一个短判断，两条来源却接近原故障中的十万字符。
// 从真实工具入口读旧版，检查普通回执、原样展开和选一条来源读到尾部。
func TestPouringWaterMemoryReplayReadsSourcesOnDemand(t *testing.T) {
	s, room, member := fixture(t)
	work := addWork(t, s, room, member, "research")
	box := &Toolbox{Store: s, Hub: NewHub()}
	search := strings.Repeat("声学研究检索的网页正文。", 6500) + "搜索原始尾注"
	page := strings.Repeat("录音与测量条件。", 4500) + "原文区分现象和解释"
	for id, body := range map[string]string{"sound_search": search, "sound_page": page} {
		run := ToolRun{ID: id, WorkID: work.ID, ConversationID: room.ID, MemberID: member.ID, Name: "read_page",
			Arguments: json.RawMessage(`{"url":"https://example.test/sound"}`), Result: body, Status: "succeeded", CreatedAt: now()}
		if err := s.RecordTool(run); err != nil {
			t.Fatal(err)
		}
	}
	original := saveTestExperience(t, box, room, member, work, memoryWrite{
		Body: "我记得特定装置下可以从倒水声判断冷热。具体物理机制还没弄明白。", SourceIDs: []string{"sound_search", "sound_page"},
	})
	saveTestExperience(t, box, room, member, work, memoryWrite{
		ID: original.ID, Revision: &original.Revision, Body: "后续补充：原始研究里的听辨和机制是两回事。", SourceIDs: []string{"sound_page"},
	})
	args := map[string]any{"id": original.ID, "revision": original.Revision}
	call := toolCall("recall", args)
	short, err := box.Execute(context.Background(), room, member, work, call)
	if err != nil || !strings.Contains(short, original.Body) || !strings.Contains(short, `"historical":true`) ||
		!strings.Contains(short, "sound_search") || !strings.Contains(short, "sound_page") || !strings.Contains(short, "tool:read_page:succeeded") ||
		!strings.Contains(short, "created_at") || strings.Contains(short, "搜索原始尾注") || strings.Contains(short, "后续补充") {
		t.Fatalf("旧版记忆应返回全文和准确来源清单: %s, %v", short, err)
	}
	args["include_source_bodies"] = true
	full, err := box.Execute(context.Background(), room, member, work, toolCall("recall", args))
	if err != nil || !strings.Contains(full, search) || !strings.Contains(full, page) {
		t.Fatalf("显式展开丢失了某条原始来源: %v", err)
	}
	segment, err := box.Execute(context.Background(), room, member, work, toolCall("external_recall", map[string]any{
		"id": "sound_page", "path": "/result", "offset": len([]rune(page)) - len([]rune("原文区分现象和解释")), "length": 80,
	}))
	if err != nil || !strings.Contains(segment, `"content":"原文区分现象和解释"`) || !strings.Contains(segment, `"has_more":false`) {
		t.Fatalf("来源原文尾部不能按需定位: %s, %v", segment, err)
	}
	t.Logf("同一记忆的默认回执 %d 字符，显式展开 %d 字符；两个原始来源和旧版本均可回读", len([]rune(short)), len([]rune(full)))
}

func saveTestExperience(t *testing.T, box *Toolbox, c Conversation, m Member, w Work, args memoryWrite) Memory {
	t.Helper()
	result, err := box.remember(context.Background(), c, m, w, args)
	if err != nil {
		t.Fatal(err)
	}
	return result.(map[string]any)["memory"].(Memory)
}

func TestPersonalExperienceRevisionAndEvidence(t *testing.T) {
	// 同一件事由两位成员分别形成理解。纠正甲的笔记，只改变甲的当前版本；
	// 乙仍保有自己的认识，原文与旧版本留作核对，不会被当作当前结论检索。
	s, c, people := groupWithMembers(t, 2)
	a, b := people[0], people[1]
	event := userMessage(c, "这个开场动画会自动播放，我更想直接看到内容。")
	if err := s.Publish(event, c.Revision); err != nil {
		t.Fatal(err)
	}
	w := addWork(t, s, c, a, "chat")
	w.SourceID = event.ID
	box := &Toolbox{Store: s, Hub: NewHub()}
	ma := saveTestExperience(t, box, c, a, w, memoryWrite{Body: "我原先理解用户完全不喜欢动画。待核对。", SourceIDs: []string{event.ID, event.ID}})
	mb := saveTestExperience(t, box, c, b, w, memoryWrite{Body: "这次开场打断了看内容；以后先尝试直接展示，再讨论可选动效。", SourceIDs: []string{event.ID}})
	if len(ma.SourceIDs) != 1 || ma.Revision != 1 || mb.MemberID != b.ID {
		t.Fatal("来源没有去重，或个人视角混在一起")
	}
	correction := userMessage(c, "我喜欢点击之后的小动画，只是不想打开页面就被迫等开场。")
	if err := s.Publish(correction, c.Revision); err != nil {
		t.Fatal(err)
	}
	w.SourceID = correction.ID
	updated := saveTestExperience(t, box, c, a, w, memoryWrite{ID: ma.ID, Revision: &ma.Revision, Body: "做页面时直接展示主要内容；用户愿意自己点击触发小动画。我之前把反感自动开场扩大成了反感所有动画，这个理解已修正。", SourceIDs: []string{correction.ID}})
	if updated.ID != ma.ID || updated.Revision != 2 {
		t.Fatal("纠正创建了另一条笔记，而没有替换原理解")
	}
	current, _ := s.memory(a.ID, ma.ID)
	other, _ := s.memory(b.ID, mb.ID)
	if current.Body != updated.Body || other.Body != mb.Body {
		t.Fatal("纠正未生效或改变了同伴的个人理解")
	}
	old, err := s.readMemory(a.ID, ma.ID, &ma.Revision, false)
	if err != nil || old.(map[string]any)["historical"] != true || !strings.Contains(asJSON(old), ma.Body) {
		t.Fatalf("不能明确回查旧版本：%v %v", old, err)
	}
	latest, err := s.recall(context.Background(), a.ID, recallRequest{SQL: `SELECT id, body FROM memories WHERE instr(body,'动画')>0`})
	if err != nil || strings.Contains(asJSON(latest), ma.Body) || !strings.Contains(asJSON(latest), updated.Body) {
		t.Fatalf("普通检索仍返回旧结论：%v %v", latest, err)
	}
	if _, err := box.remember(context.Background(), c, a, w, memoryWrite{ID: ma.ID, Revision: &ma.Revision, Body: "过期写入"}); err == nil {
		t.Fatal("旧版本覆盖了刚完成的纠正")
	}
	if _, err := s.readMemory(b.ID, ma.ID, nil, false); err == nil {
		t.Fatal("同伴读到了另一个人的内部判断")
	}
	profile, _ := s.Member(a.ID)
	if profile.Profile != a.Profile {
		t.Fatal("一次经历擅自改写了稳定身份")
	}
}

func TestMemoryEvidenceScopeAndGrounding(t *testing.T) {
	// 本人可以跨场景回忆原文和旧笔记；原作者、来源类型保持真实，未知 ID 仍报错。
	s, c, people := groupWithMembers(t, 2)
	a, b := people[0], people[1]
	w := addWork(t, s, c, a, "research")
	peer := Message{ID: newID("msg"), ConversationID: c.ID, AuthorID: b.ID, Body: "我倾向先检查退出入口，配色可以接着玩。", CreatedAt: now()}
	if err := s.Publish(peer, c.Revision); err != nil {
		t.Fatal(err)
	}
	private, err := s.CreateConversation("私聊", "direct", []string{b.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	secret := userMessage(private, "另一段私聊原文")
	if err := s.Publish(secret, private.Revision); err != nil {
		t.Fatal(err)
	}
	box := &Toolbox{Store: s, Hub: NewHub()}
	// 新写的笔记引用一条可读消息和一条不可读消息时，仍须核对两个出处。
	for _, source := range []string{"not_real", secret.ID} {
		if _, err := box.remember(context.Background(), c, a, w, memoryWrite{Body: "不应保存", SourceIDs: []string{peer.ID, source}}); err == nil {
			t.Fatalf("接受了不可引用的来源 %s", source)
		}
	}
	if err := s.RecordTool(ToolRun{ID: "copied_note", WorkID: w.ID, ConversationID: c.ID, MemberID: a.ID, Name: "recall", Arguments: json.RawMessage(`{}`), Result: "旧观点的复制", Status: "succeeded", CreatedAt: now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := box.remember(context.Background(), c, a, w, memoryWrite{Body: "第二次独立印证", SourceIDs: []string{"copied_note"}}); err != nil {
		t.Fatalf("应允许引用自己的旧笔记并保留来源种类: %v", err)
	}
	note := saveTestExperience(t, box, c, a, w, memoryWrite{Scope: "member", Body: "同伴提出先看退出入口，我愿意下次遇到类似交互时找他一起看。只是这类合作的初步认识。", SourceIDs: []string{peer.ID}})
	view, err := s.readMemory(a.ID, note.ID, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(asJSON(view), peer.Body) || !strings.Contains(asJSON(view), note.Body) {
		t.Fatal("本人理解及参与过的其他聊天原文都应可读")
	}
}

func TestMemoryCorrectionRejectsOldVersion(t *testing.T) {
	// 两个会话的旧草稿可能先后返回。即使原会话 revision 未改变，另一个
	// 会话已经纠正的同一份个人经历也必须保住，不能以最后返回者为准。
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "chat")
	box := &Toolbox{Store: s, Hub: NewHub()}
	note := saveTestExperience(t, box, c, m, w, memoryWrite{Scope: "member", Body: "初步认识"})
	other, _ := s.CreateConversation("另一个场景", "group", []string{m.ID}, time.Hour)
	w2 := addWork(t, s, other, m, "chat")
	saveTestExperience(t, box, other, m, w2, memoryWrite{ID: note.ID, Revision: &note.Revision, Body: "新证据已经修正"})
	if _, err := box.remember(context.Background(), c, m, w, memoryWrite{ID: note.ID, Revision: &note.Revision, Body: "延迟返回的旧草稿"}); err == nil {
		t.Fatal("旧版本覆盖了新证据")
	}
	latest, _ := s.memory(m.ID, note.ID)
	if latest.Body != "新证据已经修正" || latest.ConversationID != "" {
		t.Fatal("新纠正或跨场景归属丢失")
	}
}

func TestRelevantMemoryDoesNotCrowdOutCurrentWork(t *testing.T) {
	// 数百条档案不自动进入首次现场；需要的经历仍可通过工具发现。
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "research")
	trigger := userMessage(c, "21:10 的邀请卡要能一键关闭开场，按按钮才播放动画；请保留三种邀请方式。")
	s.Publish(trigger, c.Revision)
	w.SourceID, w.Instruction = trigger.ID, trigger.Body
	box := &Toolbox{Store: s, Hub: NewHub()}
	useful := saveTestExperience(t, box, c, m, w, memoryWrite{Body: "之前制作邀请卡时，同伴指出开场缺少关闭入口。下次先保证退出容易，再尝试可选动画。", SourceIDs: []string{trigger.ID}})
	for i := 0; i < 350; i++ {
		body := fmt.Sprintf("档案 %d：", i) + strings.Repeat("紫色星云中的旧电影片段。", 120)
		saveTestExperience(t, box, c, m, w, memoryWrite{Body: body})
	}
	e := NewEngine(s, nil, testConfig())
	input, err := e.contextFor(c, m, w)
	if err != nil {
		t.Fatal(err)
	}
	if input["memory"] != nil || input["self"].(map[string]any)["profile"] != nil || !strings.Contains(memberSystem(m, "").Content, m.Profile) || !strings.Contains(asJSON(input["latest_messages"]), "三种邀请方式") {
		t.Fatal("首次现场仍自动注入记忆，或丢失身份/当前消息")
	}
	// 旧经历仍可按需检索，无需先知道 ID；无需默认灌入全部匹配项。
	found, err := box.perform(context.Background(), c, m, w, toolCall("recall", map[string]any{"sql": `SELECT id, body FROM memories WHERE instr(body,'关闭入口')>0`}))
	if err != nil || !strings.Contains(asJSON(found), useful.ID) {
		t.Fatalf("主动检索找不到经历：%v", err)
	}
}

func TestCorrectionBeforeSilenceAndNoStaleToolReplay(t *testing.T) {
	// 成员更新理解后保持安静；下次现场不自动重放笔记，主动读取获得新版。
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "chat")
	box := &Toolbox{Store: s, Hub: NewHub()}
	msg0 := userMessage(c, "这个开场的动画不好。")
	if err := s.Publish(msg0, c.Revision); err != nil {
		t.Fatal(err)
	}
	if raw, err := box.Execute(t.Context(), c, m, w, rememberCall(UserMemoryChange{Action: "upsert", Kind: "inferred", SourceIDs: []string{msg0.ID}, Body: "旧标签：用户永远拒绝动效"})); err != nil || !strings.Contains(raw, "succeeded") {
		t.Fatal(raw, err)
	}
	old := memoryStoreRead(t, s, m.ID, now())["旧标签：用户永远拒绝动效"]
	msg := userMessage(c, "我喜欢由自己点击触发的小动画；自动开场才是问题。")
	s.Publish(msg, c.Revision)
	w.SourceID = msg.ID
	calls := 0
	e := NewEngine(s, modelFunc(func(_ context.Context, input []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		calls++
		if calls == 1 {
			return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{rememberCall(UserMemoryChange{Action: "upsert", Kind: "stated", ID: old.ID, Body: "用户希望直接看到页面内容，但愿意点击触发小动画；以后制作页面时保留这个选择。", SourceIDs: []string{msg.ID}})}}, nil
		}
		if !strings.Contains(input[len(input)-1].Content, `"revision":2`) {
			t.Error("修正结果没有回到参与判断")
		}
		return jsonReply(Outcome{Outcome: "已经修正理解，此刻无需重复答复"}), nil
	}), testConfig())
	result, err := e.act(context.Background(), c, m, w, "")
	if err != nil || result.Message != "" {
		t.Fatalf("安静时纠正没有完成：%+v", result)
	}
	input, err := e.contextFor(c, m, w)
	updated, readErr := s.recall(t.Context(), m.ID, recallRequest{ID: old.ID})
	if err != nil || readErr != nil || input["memory"] != nil || strings.Contains(asJSON(input), old.Body) || !strings.Contains(asJSON(updated), "点击触发小动画") {
		t.Fatalf("下次行动丢失新理解或重放了旧标签：%v", err)
	}
	messages, _ := s.Messages(c.ID, 0, 20)
	if len(messages) != 2 {
		t.Fatal("整理记忆强行产生了公开消息")
	}
}

// 升级旧库后，成员仍可回读每一版的原话和来源顺序，再修改或删除同一条笔记。
func TestMemoryRevisionsSurviveRestartAndDelete(t *testing.T) {
	s, room, member := fixture(t)
	msg := userMessage(room, "约好沿河散步。")
	if err := s.Publish(msg, room.Revision); err != nil {
		t.Fatal(err)
	}
	work := addWork(t, s, room, member, "chat")
	work.SourceID = msg.ID
	box := &Toolbox{Store: s}
	first := saveTestExperience(t, box, room, member, work, memoryWrite{Body: "约好散步"})
	update := userMessage(room, "后来说好走北岸。")
	if err := s.Publish(update, room.Revision); err != nil {
		t.Fatal(err)
	}
	subjects := []string{member.ID}
	second := saveTestExperience(t, box, room, member, work, memoryWrite{ID: first.ID, Revision: &first.Revision,
		Body: "约好沿北岸走", SourceIDs: []string{update.ID, msg.ID}, SubjectIDs: &subjects})
	if first.Revision != 1 || second.Revision != 2 {
		t.Fatal(first.Revision, second.Revision)
	}
	// 将已保存的两版还原成旧库存储方式：当前表和每版快照各多存一次首个来源。
	if _, err := s.db.Exec(`ALTER TABLE memories ADD COLUMN source_id TEXT NOT NULL DEFAULT '';
UPDATE memories SET source_id=(SELECT source_ids->>'$[0]' FROM memory_details WHERE memory_id=memories.id);
UPDATE memory_versions SET snapshot=json_set(snapshot,'$.source_id',snapshot->>'$.source_ids[0]')`); err != nil {
		t.Fatalf("从新建的笔记表构造升级样本失败：%v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenStore(filepath.Dir(s.path))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	var oldColumns, oldKeys int
	if err := reopened.db.QueryRow(`SELECT (SELECT count(*) FROM pragma_table_info('memories') WHERE name='source_id'),
		(SELECT count(*) FROM memory_versions WHERE json_type(snapshot,'$.source_id') IS NOT NULL)`).Scan(&oldColumns, &oldKeys); err != nil || oldColumns != 0 || oldKeys != 0 {
		t.Fatalf("迁移后仍有 %d 个单来源列、%d 个快照单来源键：%v", oldColumns, oldKeys, err)
	}
	sourceBodies := map[string]string{msg.ID: msg.Body, update.ID: update.Body}
	for _, want := range []Memory{first, second} {
		view, err := reopened.recall(t.Context(), member.ID, recallRequest{ID: want.ID, Revision: &want.Revision, SourceBodies: true})
		if err != nil {
			t.Fatal(err)
		}
		result := view.(map[string]any)
		note := result["memory"].(Memory)
		sources := result["evidence"].([]MemoryEvidence)
		if note.ID != want.ID || note.Body != want.Body || note.Revision != want.Revision || !slices.Equal(note.SubjectIDs, want.SubjectIDs) ||
			!slices.Equal(note.SourceIDs, want.SourceIDs) || len(sources) != len(want.SourceIDs) {
			t.Fatalf("第 %d 版混入其他修订的内容：%+v", want.Revision, result)
		}
		for i, source := range sources {
			if source.ID != want.SourceIDs[i] || source.Body != sourceBodies[want.SourceIDs[i]] {
				t.Fatalf("第 %d 版第 %d 个出处未回到当时的原话：%+v", want.Revision, i+1, source)
			}
		}
	}

	box.Store = reopened
	third := saveTestExperience(t, box, room, member, work, memoryWrite{ID: second.ID, Revision: &second.Revision, Body: "北岸散步的约定已确认", SourceIDs: []string{update.ID}})
	saveTestExperience(t, box, room, member, work, memoryWrite{ID: third.ID, Revision: &third.Revision})
	var versions int
	if err := reopened.db.QueryRow(`SELECT count(*) FROM memory_versions WHERE memory_id=?`, first.ID).Scan(&versions); err != nil || versions != 0 {
		t.Fatal(versions, err)
	}
	if _, err := reopened.readMemory(member.ID, first.ID, &first.Revision, false); err == nil {
		t.Fatal("删除后仍能打开笔记")
	}
	if view, err := reopened.recall(t.Context(), member.ID, recallRequest{ID: msg.ID}); err != nil || !strings.Contains(asJSON(view), msg.Body) {
		t.Fatal(view, err)
	}
}
