package dropby

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"drop_by/internal/dropby/model/gemini"
	"drop_by/internal/dropby/model/openai"
	"drop_by/internal/observe"
)

func requestChat(t *testing.T, h http.Handler, method, path, body string, want int) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "http://localhost"+path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != want {
		t.Fatalf("%s %s: %d, %s", method, path, rec.Code, rec.Body)
	}
	return rec
}

func TestChatImageUploadAndProviderInputs(t *testing.T) {
	s, c, m := fixture(t)
	h := NewHandler(NewEngine(s, nil, testConfig()))
	var pixels, payload bytes.Buffer
	if err := png.Encode(&pixels, image.NewRGBA(image.Rect(0, 0, 21, 15))); err != nil {
		t.Fatal(err)
	}
	form := multipart.NewWriter(&payload)
	if err := form.WriteField("message", asJSON(map[string]any{"mentions": []string{m.ID}})); err != nil {
		t.Fatal(err)
	}
	part, err := form.CreateFormFile("images", "screenshot.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = part.Write(pixels.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err = form.Close(); err != nil {
		t.Fatal(err)
	}
	path := "/api/conversations/" + c.ID
	req := httptest.NewRequest("POST", "http://localhost"+path+"/messages", &payload)
	req.Header.Set("Content-Type", form.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 201 {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body)
	}
	var saved Message
	if err = json.Unmarshal(rec.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	list, err := s.Messages(c.ID, 0, 10)
	if err != nil || len(list) != 1 || len(list[0].Images) != 1 || list[0].Images[0].Width != 21 || list[0].Body != "" {
		t.Fatalf("saved: %+v, %v", list, err)
	}
	file := requestChat(t, h, "GET", path+"/messages/"+saved.ID+"/images/0", "", 200)
	if !bytes.Equal(file.Body.Bytes(), pixels.Bytes()) || file.Header().Get("Content-Type") != "image/png" {
		t.Fatal("stored image changed")
	}
	requestChat(t, h, "GET", "/api/conversations/another/messages/"+saved.ID+"/images/0", "", 404)
	png64 := base64.StdEncoding.EncodeToString(pixels.Bytes())
	reply := userMessage(c, "这张图怎么样？")
	reply.ReplyTo = saved.ID
	if err = s.AddUserMessage(reply, testConfig().ExploreInterval); err != nil {
		t.Fatal(err)
	}
	list, err = s.Messages(c.ID, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, history := range [][]ChatMessage{
		appendDeliveredMessages(nil, list[:1]),
		appendDeliveredMessages(nil, list[1:]),
		{{Role: "user", Content: asJSON(map[string]any{"time": now(), "self": m.ID, "trigger": "chat", "latest_messages": list[:1]}), PendingDelivery: true}},
	} {
		input, err := s.attachVision(history)
		if err != nil {
			t.Fatal(err)
		}
		ai := &openai.Client{CacheBreakpoints: true}
		open, err := ai.Build(input, 0, nil, false, nil)
		if err != nil || !bytes.Contains(open, []byte(`"type":"input_image"`)) || !bytes.Contains(open, []byte(png64)) || !bytes.Contains(open, []byte("prompt_cache_breakpoint")) {
			t.Fatalf("openai req does not carry image through cache path: %s, %v", open, err)
		}
		g, err := (&gemini.Client{}).Build(input, -1, nil, false, nil)
		if err != nil || !bytes.Contains(g, []byte(`"inlineData"`)) || !bytes.Contains(g, []byte(png64)) {
			t.Fatalf("gemini req=%s, %v", g, err)
		}
		for _, raw := range [][]byte{open, g} {
			// 这里核对给模型的实际正文，测光快照里的替代地址不能证明成员拥有它。
			if !bytes.Contains(raw, []byte("/api/chat-images/"+saved.ID+"/0")) {
				t.Fatal("成员收到原图却没有可供嵌入的地址")
			}
			if visionInputCount(raw) != 1 || bytes.Contains([]byte(modelTraceInput(raw)), []byte(png64)) {
				t.Fatalf("trace redaction failed: %s", raw)
			}
		}
		// 两套计数协议的包裹不同；正式生成、计数和按引用查看的都应是同一张图。
		for _, counter := range []struct {
			body  []byte
			build func([]byte) ([]byte, error)
		}{{open, ai.CountBody}, {g, (&gemini.Client{}).CountBody}} {
			body, err := counter.build(counter.body)
			trace := modelTraceInput(body)
			if err != nil || !bytes.Contains(body, []byte(png64)) || strings.Contains(trace, png64) || !strings.Contains(trace, "/api/chat-images/"+saved.ID+"/0") {
				t.Fatalf("计数快照与上游图片不一致: %v", err)
			}
		}
		if bytes.Contains([]byte(asJSON(input)), []byte(png64)) {
			t.Fatal("image copied into saved working context")
		}
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if !bytes.Contains(body["input"], []byte(png64)) || !bytes.Contains(body["input"], []byte("input_image")) || !bytes.Contains(body["input"], []byte("/api/chat-images/"+saved.ID+"/0")) {
			t.Errorf("上游没有收到真实的图片输入：%s %s", r.URL.Path, body["input"])
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/responses/input_tokens" {
			_, _ = w.Write([]byte(`{"input_tokens":120}`))
			return
		}
		if r.URL.Path != "/responses" {
			t.Errorf("请求走错接口 %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"看到图片了"}]}],"usage":{"input_tokens":120,"output_tokens":6}}`))
	}))
	defer upstream.Close()
	cfg := testConfig()
	cfg.setModelEndpoint(upstream.URL)
	model := &HTTPModel{Config: cfg, Store: s, Client: upstream.Client()}
	pathDB := filepath.Join(t.TempDir(), "observe.sqlite")
	log, err := observe.OpenLog(pathDB)
	if err != nil {
		t.Fatal(err)
	}
	go log.Serve()
	run := log.BeginRun(observe.Run{WorkID: "image-check"})
	output, err := model.Complete(observe.WithTrace(t.Context(), log, run), appendDeliveredMessages(nil, list), nil, false)
	log.Close()
	if err != nil || output.Content != "看到图片了" {
		t.Fatalf("实际传输失败：%+v %v", output, err)
	}
	db, err := observe.OpenRead(pathDB)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	steps, err := observe.ListSteps(db, run)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, step := range steps {
		if step.Kind != "model" && step.Name != "input_tokens" {
			continue
		}
		input, _, err := observe.Snapshot(db, step.ID)
		if err != nil || strings.Contains(input, png64) || !strings.Contains(input, "/api/chat-images/"+saved.ID+"/0") {
			t.Fatalf("快照重复原图或缺引用 %s: %v", step.ID, err)
		}
		seen[step.Kind] = true
	}
	if !seen["model"] || !seen["request"] {
		t.Fatal("缺少计数或正式生成快照", seen)
	}
	ref := requestChat(t, h, "GET", "/api/chat-images/"+saved.ID+"/0", "", 200)
	if !bytes.Equal(ref.Body.Bytes(), pixels.Bytes()) {
		t.Fatal("快照引用未返回原图")
	}
}

func TestChatCardsKeepQuestionBehaviorAndOneEntryPerActor(t *testing.T) {
	s, c, m := fixture(t)
	e := NewEngine(s, nil, testConfig())
	h := NewHandler(e)
	w := addWork(t, s, c, m, "chat")
	makeCard := func(id string, args cardArgs) {
		t.Helper()
		if _, err := e.Tools.chatCard(t.Context(), c, m, w, id, args); err != nil {
			t.Fatal(err)
		}
	}
	makeCard("poll", cardArgs{Kind: "poll", Text: "先去哪？", Options: []string{"展览", "音乐会"}, Reveal: "只在选完后出现"})
	makeCard("chain", cardArgs{Kind: "chain", Text: "各丢一个点子"})
	makeCard("reveal", cardArgs{Kind: "reveal", Text: "猜猜看", Reveal: "**这里是答案**"})
	q, err := s.AskQuestion(c, m, Question{Text: "你在哪?", Options: []string{"A", "B"}}, "", true)
	if err != nil {
		t.Fatal(err)
	}
	option := 0
	if _, err = e.Tools.chatCard(t.Context(), c, m, w, "vote", cardArgs{MessageID: "poll", Option: &option}); err != nil {
		t.Fatal(err)
	}
	path := "/api/conversations/" + c.ID
	before := requestChat(t, h, "GET", path, "", 200)
	if bytes.Contains(before.Body.Bytes(), []byte(`"option":0`)) || bytes.Contains(before.Body.Bytes(), []byte("只在选完后出现")) {
		t.Fatal("showed votes before human response")
	}
	requestChat(t, h, "PUT", path+"/messages/poll/card-entry", `{"option":5}`, 400)
	voted := requestChat(t, h, "PUT", path+"/messages/poll/card-entry", `{"option":0}`, 200)
	if !bytes.Contains(voted.Body.Bytes(), []byte(`"actor_id":"user","option":0`)) || !bytes.Contains(voted.Body.Bytes(), []byte("只在选完后出现")) {
		t.Fatal(voted.Body.String())
	}
	requestChat(t, h, "PUT", path+"/messages/poll/card-entry", `{"option":0}`, 200)
	requestChat(t, h, "PUT", path+"/messages/poll/card-entry", `{"option":1}`, 409)
	other := 1
	if _, err := e.Tools.chatCard(t.Context(), c, m, w, "vote-again", cardArgs{MessageID: "poll", Option: &other}); !errors.Is(err, errVoteLocked) {
		t.Fatalf("成员的已提交选票被覆盖: %v", err)
	}
	requestChat(t, h, "PUT", path+"/messages/chain/card-entry", `{"entry":"一份新主意"}`, 200)
	list, err := s.Messages(c.ID, 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	var foundQuestion bool
	for _, msg := range list {
		if msg.ID == q.ID && msg.QuestionStatus == "open" {
			foundQuestion = true
		}
	}
	if !foundQuestion {
		t.Fatal("card participation closed an unrelated existing question")
	}
	after := requestChat(t, h, "GET", path, "", 200)
	if bytes.Count(after.Body.Bytes(), []byte(`"actor_id":"user","option":`)) != 1 || !bytes.Contains(after.Body.Bytes(), []byte(`"actor_id":"user","option":0`)) ||
		!bytes.Contains(after.Body.Bytes(), []byte("一份新主意")) || !bytes.Contains(after.Body.Bytes(), []byte("这里是答案")) {
		t.Fatal(after.Body.String())
	}
}

func TestUserPublishesCardsAndMembersParticipate(t *testing.T) {
	s, group, member := fixture(t)
	e := NewEngine(s, nil, testConfig())
	h := NewHandler(e)
	direct, err := s.CreateConversation(member.Name, "direct", []string{member.ID}, e.Config.ExploreInterval)
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/conversations/" + group.ID
	publish := func(room Conversation, body string) Message {
		t.Helper()
		reply := requestChat(t, h, "POST", "/api/conversations/"+room.ID+"/messages", body, 201)
		var message Message
		if err := json.Unmarshal(reply.Body.Bytes(), &message); err != nil || message.ID == "" || message.AuthorID != "user" || message.ConversationID != room.ID || message.Card == nil {
			t.Fatalf("发起卡片的回执错误: %s", reply.Body)
		}
		var queued int
		if err := s.db.QueryRow(`SELECT count(*) FROM work WHERE source_id=? AND conversation_id=? AND kind='chat' AND status='pending'`, message.ID, room.ID).Scan(&queued); err != nil || queued != 1 {
			t.Fatalf("卡片应和真人发言一样进入本会话的接话流程: %d, %v", queued, err)
		}
		return message
	}
	// 真人先接第一条，角色从同一条聊天原文读到邀请并接在后面。之后真人改写，
	// 再从历史接口取回，两人的作者身份、顺序和消息 ID 都应保留。
	chain := publish(group, `{"body":"暂停讨论","card":{"kind":"chain","first_entry":" 第一首 "}}`)
	room, err := s.Conversation(group.ID)
	if err != nil || room.DiscussionPaused {
		t.Fatal("接龙题目触发了停止讨论", err)
	}
	history, err := s.Messages(group.ID, 0, 10)
	if err != nil || len(history) != 1 {
		t.Fatal("角色无法读到发起的接龙", err)
	}
	payload := asJSON(appendDeliveredMessages(nil, history))
	if !strings.Contains(payload, chain.ID) || !strings.Contains(payload, "第一首") {
		t.Fatal("交付角色的原文缺少卡片或第一条")
	}
	work := addWork(t, s, group, member, "chat")
	if _, err := e.Tools.chatCard(t.Context(), group, member, work, "join", cardArgs{MessageID: chain.ID, Entry: "第二首"}); err != nil {
		t.Fatal(err)
	}
	requestChat(t, h, "PUT", path+"/messages/"+chain.ID+"/card-entry", `{"entry":"改过的第一首"}`, 200)
	var page chatMessagePage
	if err := json.Unmarshal(requestChat(t, h, "GET", path+"/messages", "", 200).Body.Bytes(), &page); err != nil || len(page.Messages) != 1 || page.Messages[0].ID != chain.ID || page.Messages[0].Card == nil {
		t.Fatal("参与卡片后读回的原消息错误", err)
	}
	entries := page.Messages[0].Card.Entries
	if len(entries) != 2 || entries[0].ActorID != "user" || entries[0].Text != "改过的第一首" || entries[1].ActorID != member.ID || entries[1].Text != "第二首" {
		t.Fatalf("原位修改破坏了接龙名单: %+v", entries)
	}

	// 发起投票不会自动投给自己；角色先投，真人交卷后才能看到两人的选择。
	poll := publish(group, `{"body":"去哪儿？","card":{"kind":"poll","options":["山上","海边"]}}`)
	choice := 1
	if _, err := e.Tools.chatCard(t.Context(), group, member, work, "vote", cardArgs{MessageID: poll.ID, Option: &choice}); err != nil {
		t.Fatal(err)
	}
	if data := requestChat(t, h, "GET", path, "", 200).Body.Bytes(); bytes.Contains(data, []byte(`"option":1`)) {
		t.Fatal("发起人未投时提前看到了票数")
	}
	var result ChatCard
	if err := json.Unmarshal(requestChat(t, h, "PUT", path+"/messages/"+poll.ID+"/card-entry", `{"option":0}`, 200).Body.Bytes(), &result); err != nil || len(result.Entries) != 2 {
		t.Fatal("缺少角色或真人选票", err)
	}
	reveal := publish(direct, `{"body":"猜地点","card":{"kind":"reveal","reveal":"旧书店"}}`)
	if reveal.Card.Reveal != "旧书店" {
		t.Fatal("私聊揭晓内容缺失")
	}
	// 无效卡片整体退回，聊天里只留下前面真正发出的两条消息。
	requestChat(t, h, "POST", path+"/messages", `{"body":"重复选项","card":{"kind":"poll","options":["同一个","同一个"]}}`, 400)
	requestChat(t, h, "POST", path+"/messages", `{"body":"空揭晓","card":{"kind":"reveal"}}`, 400)
	if list, err := s.Messages(group.ID, 0, 10); err != nil || len(list) != 2 {
		t.Fatal("无效发起在聊天留下了消息", err)
	}
}

// 首次取完 60 条后又有人发消息。旧页仍从之前的序号往前读，恰好剩 60 条
// 时即可结束。老卡在首屏范围外，也只返回当前用户有权看见的最新选项。
func TestHistoryCursorAndHistoricalPoll(t *testing.T) {
	s, c, m := fixture(t)
	e := NewEngine(s, nil, testConfig())
	h := NewHandler(e)
	work := addWork(t, s, c, m, "chat")
	cardID := "msg_history_poll"
	_, err := e.Tools.chatCard(t.Context(), c, m, work, cardID, cardArgs{Kind: "poll", Text: "历史投票", Options: []string{"甲", "乙"}})
	if err != nil {
		t.Fatal(err)
	}
	err = s.Guard(c.ID, c.Revision, func(tx *sql.Tx) error {
		for i := 1; i < 120; i++ {
			if err := publishMessage(tx, Message{ID: fmt.Sprintf("msg_history_%d", i), ConversationID: c.ID, AuthorID: m.ID, Body: "一条聊天记录", CreatedAt: now()}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/conversations/" + c.ID
	page := func(before int64) chatMessagePage {
		t.Helper()
		body := requestChat(t, h, "GET", fmt.Sprintf("%s/messages?before=%d", path, before), "", 200).Body.Bytes()
		var fields map[string]json.RawMessage
		var page chatMessagePage
		if err := json.Unmarshal(body, &fields); err != nil || len(fields) != 2 {
			t.Fatal("历史页包含多余字段", err)
		}
		if err := json.Unmarshal(body, &page); err != nil {
			t.Fatal(err)
		}
		return page
	}
	head := page(0)
	if len(head.Messages) != 60 || !head.HasEarlier {
		t.Fatal("第一页的边界错误")
	}
	if err := s.AddUserMessage(userMessage(c, "翻页期间的新消息"), testConfig().ExploreInterval); err != nil {
		t.Fatal(err)
	}
	history := page(head.Messages[0].Seq)
	if len(history.Messages) != 60 || history.HasEarlier || history.Messages[0].ID != cardID {
		t.Fatal("已有 60 条的末页未完整返回")
	}
	last := int64(0)
	for _, msg := range append(history.Messages, head.Messages...) {
		if msg.Seq <= last {
			t.Fatal("分页重复或乱序", msg.ID)
		}
		last = msg.Seq
	}
	zero := 0
	if _, err := e.Tools.chatCard(t.Context(), c, m, work, "vote", cardArgs{MessageID: cardID, Option: &zero}); err != nil {
		t.Fatal(err)
	}
	readCard := func() ChatCard {
		t.Helper()
		res := requestChat(t, h, "GET", fmt.Sprintf("%s?activity=paged&cards_from=%d", path, history.Messages[0].Seq), "", 200)
		var data struct {
			Cards map[string]ChatCard `json:"historical_cards"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &data); err != nil {
			t.Fatal(err)
		}
		v, ok := data.Cards[cardID]
		if !ok {
			t.Fatal("遗漏已加载的旧卡")
		}
		return v
	}
	if len(readCard().Entries) != 0 {
		t.Fatal("投票前透露了别人的选项")
	}
	requestChat(t, h, "PUT", path+"/messages/"+cardID+"/card-entry", `{"option":1}`, 200)
	if len(readCard().Entries) != 2 {
		t.Fatal("旧卡没有同时交付两人的选项")
	}
}

// 同名图片夹着音视频，回读时每份附件仍对应自己的内容。用跨块请求模拟拖动播放进度。
func TestMixedChatAttachmentsCanBeReused(t *testing.T) {
	s, c, m := fixture(t)
	e := NewEngine(s, nil, testConfig())
	h := NewHandler(e)
	var payload bytes.Buffer
	form := multipart.NewWriter(&payload)
	if err := form.WriteField("message", `{}`); err != nil {
		t.Fatal(err)
	}
	add := func(name string, data []byte) {
		t.Helper()
		part, err := form.CreateFormFile("attachments", name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = part.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	photo := func(width int) []byte {
		var buf bytes.Buffer
		if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, width, 12))); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	first, second := photo(11), photo(12)
	video := bytes.Repeat([]byte("0123456789abcdefg"), mediaBlockSize/8)
	add("image.png", first)
	add("clip.mp4", video)
	add("image.png", second)
	add("sound.mp3", []byte("local-audio"))
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "http://localhost/api/conversations/"+c.ID+"/messages", &payload)
	req.Header.Set("Content-Type", form.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var sent Message
	if rec.Code != 201 || json.Unmarshal(rec.Body.Bytes(), &sent) != nil || len(sent.Images) != 2 || len(sent.Media) != 2 {
		t.Fatal(rec.Code, rec.Body.String())
	}

	// 走实际历史工具，避免只在刚上传的界面里能用。
	work := addWork(t, s, c, m, "chat")
	result, err := e.Tools.Execute(t.Context(), c, m, work, toolCall("read_conversation", map[string]string{"conversation_id": c.ID}))
	var history struct{ Result struct{ Messages []Message } }
	if err != nil || json.Unmarshal([]byte(result), &history) != nil || len(history.Result.Messages) != 1 {
		t.Fatal(err, result)
	}
	msg := history.Result.Messages[0]
	if msg.Body != "" || asJSON(msg.Images) != asJSON(sent.Images) || asJSON(msg.Media) != asJSON(sent.Media) || msg.Media[0].Position != 1 || msg.Media[1].Position != 3 {
		t.Fatal(result)
	}
	for i, data := range [][]byte{first, second} {
		if !bytes.Equal(requestChat(t, h, "GET", msg.Images[i].URL, "", 200).Body.Bytes(), data) {
			t.Fatal("同名图片错位", i)
		}
	}
	if requestChat(t, h, "GET", msg.Media[1].URL, "", 200).Body.String() != "local-audio" {
		t.Fatal("音频原件不符")
	}
	seek := httptest.NewRequest("GET", "http://localhost"+msg.Media[0].URL, nil)
	seek.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", mediaBlockSize-3, mediaBlockSize+5))
	out := httptest.NewRecorder()
	h.ServeHTTP(out, seek)
	if out.Code != 206 || !bytes.Equal(out.Body.Bytes(), video[mediaBlockSize-3:mediaBlockSize+6]) {
		t.Fatal("视频跳转未返回对应区间", out.Code)
	}
	input, err := s.attachVision(appendDeliveredMessages(nil, []Message{msg}))
	if err != nil || len(input[0].Images) != 2 || !strings.Contains(input[0].Content, msg.Media[0].URL) {
		t.Fatal("只有图片应作为视觉输入，音视频保留地址", err)
	}

	// 成员可以直接把原地址写回同一条消息。原始上传不应复制进回信。
	body := "![原图](" + msg.Images[1].URL + ")\n[声音](" + msg.Media[1].URL + ")\n" + msg.Media[0].URL
	receipt, err := e.Tools.Execute(t.Context(), c, m, work, toolCall("send_message", map[string]any{"messages": []string{body}}))
	if err != nil {
		t.Fatal(err)
	}
	rows, err := s.Messages(c.ID, 0, -1)
	if err != nil || len(rows) != 2 || rows[1].Body != body || len(rows[1].Images)+len(rows[1].Media) != 0 {
		t.Fatal("成员引用附件失败", receipt, err)
	}
}
