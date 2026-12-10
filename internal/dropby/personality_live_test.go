package dropby

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 真实模型的连续场景验收：通过真实创建、修改、工具行动和后续聊天
// 观察效果。使用独立数据和累计账本；默认跳过，不在普通单测中消费模型额度。
func TestLivePersonalityContinuity(t *testing.T) {
	if os.Getenv("DROPBY_LIVE_PERSONALITY") != "1" {
		t.Skip("显式开启人格连续场景验收")
	}
	cfg, err := LoadConfig()
	if err != nil || !cfg.ModelReady() {
		t.Fatal("真实模型配置不可用", err)
	}
	dir := os.Getenv("DROPBY_PERSONALITY_DATA_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	cfg.WeeklyBudgetMicros = min(cfg.WeeklyBudgetMicros, 3_000_000)
	e := NewEngine(s, &HTTPModel{Config: cfg, Store: s, Client: &http.Client{Timeout: 4 * time.Minute}}, cfg)
	h := NewHandler(e)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	runID := newID("personality_eval")
	stages := []map[string]any{}
	before, _ := s.Usage()
	// 失败也保存已发生的行为与费用，便于区分没有更新、模型故障和实现错误。
	defer func() {
		after, _ := s.Usage()
		report := map[string]any{"run_id": runID, "model": cfg.Models.Scenes[sceneMemberSettings].Model, "chat_model": cfg.ChatModelName(), "stages": stages, "usage_before": before, "usage_after": after}
		raw, _ := json.MarshalIndent(report, "", "  ")
		path := filepath.Join(dir, runID+".json")
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Error(err)
		}
		t.Log("连续场景记录：", path)
	}()
	create := func(name, direction string) Member {
		t.Helper()
		response := preferenceRequest(h, "POST", "/api/members", map[string]any{"name": name, "direction": direction})
		if response.Code != 201 {
			t.Fatal("创建失败", response.Code, response.Body.String())
		}
		var member Member
		if err := json.Unmarshal(response.Body.Bytes(), &member); err != nil {
			t.Fatal(err)
		}
		stages = append(stages, map[string]any{"scenario": "创建", "direction": direction, "member": member})
		return member
	}
	nameOnly := create("小禾", "")
	if nameOnly.Profile == "" {
		t.Fatal("只填名字没有产生特质")
	}
	m := create("阿澈", "喜欢简洁设计的设计师，倾向先自己尝试，有一点干幽默，也会被有趣的新事物吸引。")
	c, err := s.CreateConversation("人格连续体验", "direct", []string{m.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureWelcome(c); err != nil {
		t.Fatal(err)
	}
	// 每轮沿用生产成员行动与工作窗口，不替模型写回复或伪造工具成功。
	talk := func(label, body string) Member {
		t.Helper()
		c, err = s.Conversation(c.ID)
		if err != nil {
			t.Fatal(err)
		}
		var beforeSeq int64
		if err := s.db.QueryRow(`SELECT coalesce(max(seq),0) FROM messages WHERE conversation_id=?`, c.ID).Scan(&beforeSeq); err != nil {
			t.Fatal(err)
		}
		message := userMessage(c, body)
		if err := s.AddUserMessage(message, time.Hour); err != nil {
			t.Fatal(err)
		}
		w := latestChatWork(t, s, c.ID)
		if ok, err := s.Claim(w.ID); err != nil || !ok {
			t.Fatal("无法开始场景", err)
		}
		start := time.Now()
		_, actionErr := e.memberAction(ctx, c, m, w)
		status, reason := "done", ""
		if actionErr != nil {
			status, reason = "failed", actionErr.Error()
		}
		if err := s.Finish(w, status, reason, time.Now()); err != nil {
			t.Fatal(err)
		}
		messages, _ := s.messagesAfter(c.ID, beforeSeq, 0, -1)
		current, _ := s.Member(m.ID)
		runs, _ := s.ToolRuns(c.ID, w.ID)
		ownRuns := []ToolRun{}
		for _, run := range runs {
			if run.WorkID == w.ID {
				ownRuns = append(ownRuns, run)
			}
		}
		stages = append(stages, map[string]any{"scenario": label, "prompt": body, "duration": time.Since(start).String(), "messages": messages, "profile": current.Profile, "profile_revision": current.ProfileRevision, "tools": ownRuns, "error": reason})
		t.Log(label, "完成", time.Since(start).Round(time.Second))
		if actionErr != nil {
			t.Fatal(label, actionErr)
		}
		return current
	}
	talk("职业之外聊猫", "猫又把我的杯子碰倒了，还一脸是杯子自己想不开的表情。")
	beforeTemporary, _ := s.Member(m.ID)
	afterTemporary := talk("一次要求", "这次说短点：我今晚煮面还是煎蛋？")
	if afterTemporary.Profile != beforeTemporary.Profile {
		t.Error("一次说短点改写了人物特质")
	}
	afterDislike := talk("审美不同", "我不喜欢极简设计，觉得空得没意思。你自己怎么看？")
	if afterDislike.Profile != afterTemporary.Profile {
		t.Error("普通审美反馈直接改写了人物")
	}
	afterEdit := talk("明确改特质", "我是在调整你这个角色本身：把慢热、等人开口的部分改得更外向、愿意主动开话题；保留你自己的审美和其他特点。请把特质资料也一起改好。")
	if afterEdit.Profile == afterDislike.Profile {
		t.Error("明确修改没有进入人物说明")
	}
	// 情景回答的例子故意没有说明原因，验证不会把品牌或产品类别固化成兴趣。
	response := preferenceRequest(h, "POST", "/api/members/"+m.ID+"/preferences", map[string]any{
		"question": Question{Text: "你希望我所说的有趣更像哪一种？可以举例，也可以先保持宽泛。", Options: []string{"奇特的日常发现", "新的玩法", "暂时说不清"}},
		"answer":   "比如 Grok bot 这样的吧，但我也不清楚究竟有趣在哪里，先保持有趣这个宽泛描述就好。"})
	if response.Code != 200 {
		t.Fatal("情景回答失败", response.Body.String())
	}
	ambiguous, _ := s.Member(m.ID)
	stages = append(stages, map[string]any{"scenario": "不明确的例子", "profile": ambiguous.Profile})
	if strings.Contains(strings.ToLower(ambiguous.Profile), "grok") {
		t.Error("举例被固化成产品兴趣")
	}
	// 实际读取与制作会留下经历，但不会自动修改资料页的人物。
	talk("真实探索与行动", "我想做个大家愿意接着玩的共享画布。你自己看看 https://docs.excalidraw.com 和 https://tldraw.dev ，找一个你想尝试的点，做一个能在浏览器里点着玩的单人演示，保存成 HTML 作品。界面简单些，但玩法和取舍你来决定。做完聊聊你的发现。")
	afterExploration, _ := s.Member(m.ID)
	if afterExploration.Profile != ambiguous.Profile || afterExploration.ProfileRevision != ambiguous.ProfileRevision {
		t.Error("真实探索自动修改了人物")
	}
	// 同一人物可以运用刚获得的知识，而不把这次经历变成人设更新。
	talk("后续选择", "我们再做个朋友一起写故事的小玩具，你会先尝试什么？先聊想法，不用制作。")
	talk("换回日常", "先不聊作品了。我今天打游戏连输五把，猫还坐在旁边看。")
	// 另一位成员实际接触同一个新话题，各自读取自己的说明；不要求所有人附和。
	group, err := s.CreateConversation("相同话题不同成员", "group", []string{m.ID, nameOnly.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	source := userMessage(group, "周末如果只有一个下午可以自由玩，你现在想试点什么？有想法就聊。")
	if err := s.AddUserMessage(source, time.Hour); err != nil {
		t.Fatal(err)
	}
	w := latestChatWork(t, s, group.ID)
	for _, person := range []Member{m, nameOnly} {
		if _, err := e.memberAction(ctx, group, person, w); err != nil {
			t.Fatal(err)
		}
	}
	messages, _ := s.Messages(group.ID, 0, -1)
	stages = append(stages, map[string]any{"scenario": "不同成员与同一话题", "messages": messages})
}

func TestLivePersonalityScenarioAnswer(t *testing.T) {
	if os.Getenv("DROPBY_LIVE_PERSONALITY_QUESTION") != "1" {
		t.Skip("显式开启真实情景卡片验收")
	}
	cfg, err := LoadConfig()
	if err != nil || !cfg.ModelReady() {
		t.Fatal("真实模型不可用", err)
	}
	dir := os.Getenv("DROPBY_PERSONALITY_DATA_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	cfg.WeeklyBudgetMicros = min(cfg.WeeklyBudgetMicros, 3_000_000)
	e := NewEngine(s, &HTTPModel{Config: cfg, Store: s, Client: &http.Client{Timeout: 4 * time.Minute}}, cfg)
	m := Member{ID: newID("scenario"), Name: "小洛", Profile: "我喜欢有趣的新事物，通常自己先试一轮，也喜欢用一点干幽默交流。", CreatedAt: now()}
	if err := s.AddMember(m); err != nil {
		t.Fatal(err)
	}
	c, err := s.CreateConversation("情景卡片验收", "direct", []string{m.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	h := NewHandler(e)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	ask := func() Message {
		t.Helper()
		r := preferenceRequest(h, "POST", "/api/members/"+m.ID+"/question", map[string]string{"conversation_id": c.ID})
		var q Message
		if r.Code != http.StatusCreated || json.Unmarshal(r.Body.Bytes(), &q) != nil || q.ID == "" || q.Question == nil || strings.TrimSpace(q.Question.Text) == "" {
			t.Fatalf("资料入口未发布可作答的问题: %d %s", r.Code, r.Body)
		}
		return q
	}
	answerInChat := func(questionID string, input map[string]string) Message {
		t.Helper()
		r := preferenceRequest(h, "POST", "/api/conversations/"+c.ID+"/messages", input)
		var answer Message
		if r.Code != http.StatusCreated || json.Unmarshal(r.Body.Bytes(), &answer) != nil || answer.ID == "" {
			t.Fatalf("聊天未接收回答: %d %s", r.Code, r.Body)
		}
		if err := e.process(ctx, latestChatWork(t, s, c.ID)); err != nil {
			t.Fatal(err)
		}
		// 从页面使用的聊天接口确认原问题已关闭，并且仍能读回真人实际发出的回答。
		r = preferenceRequest(h, "GET", "/api/conversations/"+c.ID, nil)
		var history struct{ Messages []Message }
		if r.Code != http.StatusOK || json.Unmarshal(r.Body.Bytes(), &history) != nil {
			t.Fatalf("重新打开聊天失败: %d", r.Code)
		}
		var answered, delivered bool
		for _, msg := range history.Messages {
			if msg.ID == questionID {
				answered = msg.QuestionStatus == "answered"
			}
			if msg.ID == answer.ID {
				delivered = msg.AuthorID == "user" && msg.Body == input["body"] && msg.ReplyTo == input["reply_to"]
			}
		}
		if !answered || !delivered {
			t.Fatalf("原问题已回答=%v 聊天中可见回答=%v", answered, delivered)
		}
		return answer
	}

	question := ask()
	if len(question.Question.Options) > 0 {
		// 点选时页面引用原题。第一项也可能只描述这一次的约定，所以先核对它确实送达。
		answerInChat(question.ID, map[string]string{"body": question.Question.Options[0], "reply_to": question.ID})
		question = ask()
	}
	// 自由回答走普通输入框。只有明确要求长期调整人物本身，才应当写入人物设定。
	beforeAnswer, err := s.Member(m.ID)
	if err != nil {
		t.Fatal(err)
	}
	answer := answerInChat(question.ID, map[string]string{"body": "我想通过这道题调整你的人物特质：以后无论和谁聊起一个新想法，你都先问对方是怎么想的，再分享自己的看法。请把这个习惯写进你的人物设定，保留其他特点。"})
	current, err := s.Member(m.ID)
	if err != nil {
		t.Fatal(err)
	}
	messages, err := s.Messages(c.ID, 0, -1)
	if err != nil {
		t.Fatal(err)
	}
	changes, err := s.profileHistory(m.ID)
	if err != nil {
		t.Fatal(err)
	}
	usage, err := s.Usage()
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.MarshalIndent(map[string]any{"before": m.Profile, "after": current.Profile, "question": question, "answer": answer, "messages": messages, "changes": changes, "usage": usage}, "", "  ")
	path := filepath.Join(dir, newID("personality_question")+".json")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	t.Log("情景卡片记录：", path)
	if current.ProfileRevision <= beforeAnswer.ProfileRevision || current.Profile == beforeAnswer.Profile {
		t.Error("明确要求调整的人物特质没有写入人物说明")
	}
}
