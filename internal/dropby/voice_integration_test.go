package dropby

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// 用真实委托关系检查请求来源。没有发起委托的电话闲聊不产生后台行动。
func voiceRequest(t *testing.T, s *Store, v voiceRecord, id string, at int64) Work {
	t.Helper()
	event := liveEvent{Offset: at}
	event.Delegation.ID = id
	work, err := s.voiceWork(v, event)
	if err != nil {
		t.Fatal(err)
	}
	w, err := s.ReadWork(v.room, work)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// 保存人物说明和决定是否重试曾采用两种“最新真人发言”，同一工作反复排队。
// 走调度、工具、保存和收尾，核对原话是否只生效一次。
func TestVoiceHumanRequest(t *testing.T) {
	for _, byPhone := range []bool{false, true} {
		name := "文字交代后打电话"
		if byPhone {
			name = "电话委托后继续闲聊"
		}
		t.Run(name, func(t *testing.T) {
			s, c, m, v := voiceFixture(t)
			var w Work
			if byPhone {
				voicePart(t, s, v, "input", "以后说话幽默点", 0)
				w = voiceRequest(t, s, v, "personality", 300)
			} else {
				if err := s.AddUserMessage(userMessage(c, "以后说话幽默点"), time.Hour); err != nil {
					t.Fatal(err)
				}
				w = latestChatWork(t, s, c.ID)
			}
			voicePart(t, s, v, "input", "你还在吗", 1500)
			voicePart(t, s, v, "output", "在啊", 2600)
			if err := s.endVoice(v, 3*time.Second); err != nil {
				t.Fatal(err)
			}
			calls := 0
			e := NewEngine(s, modelFunc(func(_ context.Context, in []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
				if reply, ok := replyIfWakeAdjust(in); ok {
					return reply, nil
				}
				calls++
				if calls == 1 {
					return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{toolCall("apply_instruction", map[string]any{
						"source_id": w.SourceID, "preference_updates": []PreferenceUpdate{{MemberID: m.ID, Profile: "平时多讲笑话", SourceID: w.SourceID}},
					})}}, nil
				}
				return jsonReply(Outcome{Outcome: "已更新"}), nil
			}), testConfig())
			e.dispatch(t.Context())
			e.wg.Wait()
			job, err := s.ReadWork(c.ID, w.ID)
			if err != nil || job.Status != "done" || job.Attempts != 1 {
				t.Fatal(job, err)
			}
			got, err := s.Member(m.ID)
			if err != nil || got.Profile != "平时多讲笑话" || got.ProfileRevision != m.ProfileRevision+1 {
				t.Fatal(got, err)
			}
			// 既不能拿普通口语充当指示，也不能把它冒充动态里的发送动作。
			all, err := s.Messages(c.ID, 0, -1)
			if err != nil || len(all) != 3 {
				t.Fatal(all, err)
			}
			for _, line := range all[1:] {
				r, err := e.Tools.Execute(t.Context(), c, m, w, toolCall("apply_instruction", map[string]string{"source_id": line.ID, "research": "pause"}))
				if err != nil || !strings.Contains(r, "找不到对应的真人指示") {
					t.Fatal(r, err)
				}
			}
			keys, err := s.activityKeys(c, activityKey{}, "", 12, "[]", "[]")
			if err != nil || len(keys) != 1 || keys[0].WorkID != w.ID {
				t.Fatal(keys, err)
			}
		})
	}
}

// 文字改口后，旧委托的人格操作收到失败回执。工作仍能完成，不能回队列重做。
func TestVoiceSupersededPreference(t *testing.T) {
	s, c, m, v := voiceFixture(t)
	voicePart(t, s, v, "input", "以后严肃一点", 100)
	w := voiceRequest(t, s, v, "old", 500)
	if err := s.AddUserMessage(userMessage(c, "算了，还是原来那样"), time.Hour); err != nil {
		t.Fatal(err)
	}
	// 让文字消息和旧委托都经过真实调度，只有电话这一项尝试写入旧偏好。
	var attempted, rejected bool
	e := NewEngine(s, modelFunc(func(_ context.Context, in []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		if reply, ok := replyIfWakeAdjust(in); ok {
			return reply, nil
		}
		if strings.Contains(in[0].Content, voiceDeliveryPrompt) {
			if !attempted {
				attempted = true
				call := toolCall("apply_instruction", map[string]any{
					"source_id": w.SourceID, "preference_updates": []PreferenceUpdate{{MemberID: m.ID, Profile: "严肃", SourceID: w.SourceID}},
				})
				return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{call}}, nil
			}
			rejected = strings.Contains(asJSON(in), "已有更新的真人请求")
		}
		return jsonReply(Outcome{Outcome: "保留原设定"}), nil
	}), testConfig())
	e.dispatch(t.Context())
	e.wg.Wait()
	job, err := s.ReadWork(c.ID, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	// 两项工作争用同一成员时，后台可能先为文字聊天保存断点、主动让位。
	// 允许这一轮正常接续，验收的是旧指示只执行一次且不会因过期再次入队。
	if job.Status == "pending" && job.Result == errActionYield.Error() {
		if _, err = s.db.Exec("UPDATE work SET due_at=0 WHERE id=?", w.ID); err != nil {
			t.Fatal(err)
		}
		e.dispatch(t.Context())
		e.wg.Wait()
		job, err = s.ReadWork(c.ID, w.ID)
	}
	if err != nil || !rejected || job.Status != "done" {
		t.Fatal(job, err, rejected)
	}
	var runs int
	if err = s.db.QueryRow("SELECT count(*) FROM tool_runs WHERE work_id=? AND name='apply_instruction'", w.ID).Scan(&runs); err != nil || runs != 1 {
		t.Fatal(runs, err)
	}
	got, err := s.Member(m.ID)
	if err != nil || got.Profile != m.Profile {
		t.Fatal(got, err)
	}
}

// 研究被暂停时仍然能记住真人交代的事情、恢复研究。暂停期间的工具按原有
// 目录提供，不能开放搜索绕过原有控制，也不能把执行暂停指示的本人一起停掉。
func TestVoicePauseAndResume(t *testing.T) {
	for _, queued := range []bool{false, true} {
		name := "依次交代"
		if queued {
			name = "暂停还没执行完就交代记忆和恢复"
		}
		t.Run(name, func(t *testing.T) { testVoicePauseAndResume(t, queued) })
	}
}
func testVoicePauseAndResume(t *testing.T, queued bool) {
	s, c, m, v := voiceFixture(t)
	var w Work
	var tool ToolCall
	var sawReceipt bool
	e := NewEngine(s, modelFunc(func(_ context.Context, in []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		if tool.Function.Name != "" {
			call := tool
			tool = ToolCall{}
			return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{call}}, nil
		}
		sawReceipt = strings.Contains(asJSON(in), `\"status\":\"succeeded\"`)
		return jsonReply(Outcome{Outcome: "处理完了", Reply: "好"}), nil
	}), testConfig())
	// 与真人委托同时存在的预约仍须停下。排队用例一次性提交三项，实际调度器
	// 每次只取一项，确认较早的暂停没有把后两项从队列里撤掉。
	scheduled := addWork(t, s, c, m, "research")
	if _, err := s.db.Exec("UPDATE work SET due_at=? WHERE id=?", time.Now().Add(time.Hour).UnixMilli(), scheduled.ID); err != nil {
		t.Fatal(err)
	}
	actions := []string{"pause", "remember", "resume"}
	request := func(i int) Work {
		at := int64(i * 2000)
		voicePart(t, s, v, "input", []string{"先暂停研究", "请记得我喜欢桂花", "继续研究"}[i], at)
		return voiceRequest(t, s, v, actions[i], at+300)
	}
	var pending []Work
	if queued {
		for i := range actions {
			pending = append(pending, request(i))
		}
	}
	for i, action := range actions {
		if queued {
			w = pending[i]
		} else {
			w = request(i)
		}
		if action == "remember" {
			paused, err := s.Conversation(c.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range e.Tools.Definitions(m, paused, w) {
				if d.Function.Name == "web" || (d.Function.Name == "schedule_work" && strings.Contains(asJSON(d), `"create"`)) {
					t.Fatal("研究仍可执行", d.Function.Name)
				}
			}
			tool = rememberCall(UserMemoryChange{Action: "upsert", Body: "喜欢桂花", Kind: "requested", SourceIDs: []string{w.SourceID}})
		} else {
			tool = toolCall("apply_instruction", map[string]string{"source_id": w.SourceID, "research": action})
		}
		sawReceipt = false
		e.dispatch(t.Context())
		e.wg.Wait()
		job, err := s.ReadWork(c.ID, w.ID)
		if err != nil || job.Status != "done" || !sawReceipt {
			t.Fatal(action, job, err, sawReceipt)
		}
		current, err := s.Conversation(c.ID)
		if err != nil || current.ResearchPaused != (action != "resume") {
			t.Fatal(action, current, err)
		}
		if prior, err := s.ReadWork(c.ID, scheduled.ID); err != nil || prior.Status != "stopped" {
			t.Fatal("原预约仍能执行", prior, err)
		}
	}
}

// 委托先到时，第二项暂时也指向“先暂停研究”。字幕在暂停生效前后补到都要
// 能开工。模拟成员只使用实际请求里的来源编号，检查后续工具收到的是哪句话。
func TestVoicePauseWithLateTranscript(t *testing.T) {
	for _, tc := range []struct{ action, body, tool string }{
		{"remember", "记住我喜欢桂花", "remember"},
		{"resume", "还是继续研究吧", "apply_instruction"},
	} {
		for _, timing := range []string{"暂停生效前", "暂停生效后"} {
			t.Run(tc.action+"/"+timing, func(t *testing.T) {
				s, c, _, v := voiceFixture(t)
				voicePart(t, s, v, "input", "先暂停研究", 100)
				pause := voiceRequest(t, s, v, "pause", 1000)
				next := voiceRequest(t, s, v, tc.action, 3200)
				if next.SourceID != pause.SourceID {
					t.Fatal("没有复现两项委托暂时引用同一句话的场景")
				}

				// 每次行动调用一次工具，收到回执后结束。两项工作走同一个成员队列。
				called := map[string]bool{}
				e := NewEngine(s, modelFunc(func(_ context.Context, in []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
					wire, _ := memberRequestMessages(in)
					var input struct{ Trigger Work }
					if err := json.Unmarshal([]byte(wire[len(wire)-1].Content), &input); err != nil {
						return ChatMessage{}, err
					}
					w := input.Trigger
					if called[w.ID] {
						return jsonReply(Outcome{Outcome: "已处理"}), nil
					}
					called[w.ID] = true
					action := "pause"
					if w.ID == next.ID {
						action = tc.action
					}
					var call ToolCall
					if action == "remember" {
						call = rememberCall(UserMemoryChange{Action: "upsert", Body: "喜欢桂花", Kind: "requested", SourceIDs: []string{w.SourceID}})
					} else {
						call = toolCall("apply_instruction", map[string]string{"source_id": w.SourceID, "research": action})
					}
					return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{call}}, nil
				}), testConfig())

				if timing == "暂停生效前" {
					voicePart(t, s, v, "input", tc.body, 2400)
				}
				e.dispatch(t.Context())
				e.wg.Wait()
				if room, err := s.Conversation(c.ID); err != nil || !room.ResearchPaused {
					t.Fatal("第一条暂停没有生效", err)
				}
				if timing == "暂停生效后" {
					voicePart(t, s, v, "input", tc.body, 2400)
				}
				e.dispatch(t.Context())
				e.wg.Wait()

				job, err := s.ReadWork(c.ID, next.ID)
				if err != nil || job.Status != "done" || job.Attempts != 1 {
					t.Fatal("后续委托", job.Status, job.Attempts, err)
				}
				msg, err := s.contextSourceMessage("m.id=?", job.SourceID)
				if err != nil || msg.Body != tc.body {
					t.Fatal("开工时未校正原话", msg.Body, err)
				}
				runs, err := s.ToolRuns(c.ID, job.ID)
				if err != nil || len(runs) != 1 || runs[0].Name != tc.tool || runs[0].Status != "succeeded" || !strings.Contains(string(runs[0].Arguments), asJSON(msg.ID)) {
					t.Fatal("工具没有使用后一句原话", runs, err)
				}
				if tc.action == "remember" {
					snapshot, err := s.UserMemorySnapshot(t.Context())
					if err != nil || len(snapshot.Entries) != 1 || !slices.Equal(snapshot.Entries[0].SourceIDs, []string{msg.ID}) {
						t.Fatal("记忆应只引用晚到的那句话", snapshot.Entries, err)
					}
				}
				if room, err := s.Conversation(c.ID); err != nil || room.ResearchPaused != (tc.action == "remember") {
					t.Fatal("记忆保留暂停状态，继续研究应解除暂停", err)
				}
			})
		}
	}
}

// 同一通电话才共用时间轴。等时、缺少时间点以及重拨后的委托按原话排序，
// 按编号点名停止的工作仍由 stop_ids 负责，即使它排在暂停请求之后。
func TestVoicePauseOrder(t *testing.T) {
	s, c, m, v := voiceFixture(t)
	voicePart(t, s, v, "input", "帮我查论文", 100)
	prior := voiceRequest(t, s, v, "prior", 500)
	voicePart(t, s, v, "input", "先暂停研究", 1100)
	pause := voiceRequest(t, s, v, "pause", 2500)

	// 早于暂停发出的委托也可能晚到，此时优先认委托时间。新电话从零计时。
	voicePart(t, s, v, "input", "还有件事情", 2100)
	earlier := voiceRequest(t, s, v, "earlier", 2300)
	tied := voiceRequest(t, s, v, "tied", 2500)
	missing := voiceRequest(t, s, v, "missing", 0)
	named := voiceRequest(t, s, v, "named", 3000)
	if err := s.endVoice(v, 4*time.Second); err != nil {
		t.Fatal(err)
	}
	next := voiceRecord{2, c.ID, m.ID, v.started.Add(5 * time.Second)}
	if err := s.beginVoice(next); err != nil {
		t.Fatal(err)
	}
	voicePart(t, s, next, "input", "继续吧", 100)
	redial := voiceRequest(t, s, next, "redial", 400)

	e := NewEngine(s, nil, testConfig())
	call := toolCall("apply_instruction", map[string]any{"source_id": pause.SourceID, "research": "pause", "stop_ids": []string{named.ID}})
	if result, err := e.Tools.Execute(t.Context(), c, m, pause, call); err != nil || !strings.Contains(result, "succeeded") {
		t.Fatal(result, err)
	}
	for _, tc := range []struct {
		job  Work
		want string
	}{
		{prior, "stopped"}, {earlier, "stopped"}, {named, "stopped"},
		{tied, "pending"}, {missing, "pending"}, {redial, "pending"},
	} {
		got, err := s.ReadWork(c.ID, tc.job.ID)
		if err != nil || got.Status != tc.want {
			t.Errorf("委托 %s 预期 %s，实际 %s，错误 %v", tc.job.ID, tc.want, got.Status, err)
		}
	}
}

// 模拟服务器迟迟没有给上一通结算，核对重拨时实际发给语音服务的历史。
func TestVoiceRedialBeforeSettlement(t *testing.T) {
	s, c, _, v := voiceFixture(t)
	voicePart(t, s, v, "input", "它叫桂花", 0)
	voicePart(t, s, v, "output", "好", 1400)
	seen := make(chan string, 2)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var x struct{ Session struct{ Input []liveMessage } }
		if err := json.NewDecoder(r.Body).Decode(&x); err != nil {
			t.Error(err)
		}
		seen <- asJSON(x.Session.Input)
		http.Error(w, "{}", 400)
	}))
	defer upstream.Close()
	cfg := testConfig()
	cfg.Models.Providers["live"] = modelProvider{BaseURL: upstream.URL, apiKey: "test-only"}
	cfg.Voice.Provider = "live"
	h := NewHandler(NewEngine(s, nil, cfg))
	for i := range 2 {
		res := preferenceRequest(h, "POST", "/api/conversations/"+c.ID+"/voice", map[string]string{"sdp": "offer"})
		select {
		case data := <-seen:
			if strings.Count(data, "它叫桂花") != 1 || !strings.Contains(data, "好") {
				t.Fatal(i, data)
			}
		default:
			t.Fatal(res.Body.String())
		}
		if i == 0 {
			if err := s.endVoice(v, 2*time.Second); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// 最后一句在文字已发送、成员尚未开始回答时到达，不应丢失或重复唤醒。
func TestVoiceLateTranscript(t *testing.T) {
	s, c, _, v := voiceFixture(t)
	voicePart(t, s, v, "input", "我给它取个名字", 10)
	if err := s.AddUserMessage(userMessage(c, "你觉得这名字好吗"), time.Hour); err != nil {
		t.Fatal(err)
	}
	voicePart(t, s, v, "input", "就叫桂花吧", 2200)
	var seen []string
	e := NewEngine(s, modelFunc(func(_ context.Context, in []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		wire, _ := memberRequestMessages(in)
		seen = append(seen, asJSON(wire))
		return jsonReply(Outcome{Outcome: "完成"}), nil
	}), testConfig())
	e.dispatch(t.Context())
	e.wg.Wait()
	if err := s.endVoice(v, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	e.dispatch(t.Context())
	e.wg.Wait()
	if len(seen) != 1 || strings.Count(seen[0], "桂花") != 1 || !strings.Contains(seen[0], "你觉得这名字好吗") {
		t.Fatal(seen)
	}
}

// 账单归属原周，续费读当前额度。原日零点有效的临时额度现在已过期。
func TestVoiceExpiredBudget(t *testing.T) {
	s, _, _ := fixture(t)
	cfg := testConfig()
	cfg.WeeklyBudgetMicros = voiceCost(15)
	cfg.TemporaryBudgetMicros = voiceCost(60)
	at := time.Now().AddDate(0, 0, -7)
	cfg.TemporaryBudgetUntil = at.Add(time.Hour)
	call, err := s.reserveBudget(t.Context(), cfg, voiceCost(15), at, &usageCall{purpose: "voice"})
	if err != nil {
		t.Fatal(err)
	}
	seconds, err := s.extendVoice(cfg, call, 15)
	if err == nil || seconds != 15 {
		t.Fatal(seconds, err)
	}
	var reserved int64
	if err := s.db.QueryRow("SELECT reserved_micros FROM usage_calls WHERE id=?", call.id).Scan(&reserved); err != nil || reserved != voiceCost(15) {
		t.Fatal(reserved, err)
	}
}

// 转写可以迟于委托编号。成员排队时拿到对应原话，执行前要换掉旧来源，
// 同时不把委托之后才问的下一个问题误当成来源。
func TestVoiceDelegationLateSource(t *testing.T) {
	s, c, _, v := voiceFixture(t)
	voicePart(t, s, v, "input", "前一个话题", 0)
	w := voiceRequest(t, s, v, "question", 3600)
	voicePart(t, s, v, "input", "帮我查论文", 3000)
	voicePart(t, s, v, "input", "灵动岛好用吗", 5400)
	var received string
	e := NewEngine(s, modelFunc(func(_ context.Context, in []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		wire, _ := memberRequestMessages(in)
		received = asJSON(wire)
		return jsonReply(Outcome{Outcome: "已处理"}), nil
	}), testConfig())
	e.dispatch(t.Context())
	e.wg.Wait()
	job, err := s.ReadWork(c.ID, w.ID)
	if err != nil || job.Status != "done" || job.SourceID == w.SourceID {
		t.Fatal(job, err)
	}
	var body string
	if err = s.db.QueryRow("SELECT body FROM messages WHERE id=?", job.SourceID).Scan(&body); err != nil || body != "帮我查论文" || !strings.Contains(received, job.SourceID) {
		t.Fatal(body, err, received)
	}
}

// 晚来的开头要排在转写最前面，但不能更换聊天中的锚点、挤掉较新作品或回拨活跃时间。
// 同时核对旧索引下的翻页、搜索与新时间轴的排序。
func TestVoiceLateCardAndPreview(t *testing.T) {
	s, c, m, v := voiceFixture(t)
	voicePart(t, s, v, "output", "第二句", 2400)
	if err := s.syncRoomVoice(c.ID, ""); err != nil {
		t.Fatal(err)
	}
	h := NewHandler(NewEngine(s, nil, testConfig()))
	base := "/api/conversations/" + c.ID
	read := func(path string, dst any) {
		t.Helper()
		res := preferenceRequest(h, "GET", base+path, nil)
		if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), dst) != nil {
			t.Fatal(path, res.Body.String())
		}
	}
	var original chatMessagePage
	read("/messages", &original)
	if len(original.Messages) != 1 {
		t.Fatal(original)
	}
	first := original.Messages[0]
	work := Message{ID: newID("msg"), AuthorID: m.ID, ConversationID: c.ID, Body: "研究报告", CreatedAt: now()}
	if err := s.Publish(work, c.Revision); err != nil {
		t.Fatal(err)
	}
	voicePart(t, s, v, "input", "第一句", 1000)
	if err := s.endVoice(v, 4*time.Second); err != nil {
		t.Fatal(err)
	}
	var current voicePage
	read("/voice/1?index", &current)
	if len(current.Turns) != 2 || current.Turns[0].Body != "第一句" || current.Turns[1].ID != first.ID || current.Last <= first.Seq {
		t.Fatal(current)
	}
	var around chatMessagePage
	read("/messages?around="+current.Turns[0].ID, &around)
	if len(around.Messages) != 2 || around.Messages[0].ID != first.ID || around.Messages[0].VoiceTime.Target != current.Turns[0].ID || around.Messages[0].VoiceTime.Count != 2 {
		t.Fatal(around)
	}
	var old voicePage
	through := strconv.FormatInt(first.Seq, 10)
	read("/voice/1?offset=0&through="+through, &old)
	var before, after []int
	read("/voice/1?q=第二句&through="+through, &before)
	read("/voice/1?q=第二句", &after)
	if len(old.Turns) != 1 || old.Turns[0].ID != first.ID || len(before) != 1 || before[0] != 0 || len(after) != 1 || after[0] != 1 {
		t.Fatal(old, before, after)
	}
	rooms, err := s.Conversations()
	if err != nil {
		t.Fatal(err)
	}
	for _, room := range rooms {
		if room.ID == c.ID {
			if room.LastMessage != work.Body || room.UpdatedAt != work.CreatedAt || room.LastSeq != current.Last {
				t.Fatal(room)
			}
			return
		}
	}
	t.Fatal("找不到原私聊")
}

func TestVoiceConnectionConfig(t *testing.T) {
	_, err := decodeConfig(strings.NewReader("voice:\n  connect_timeout: -1s\n"), func(string) string { return "" })
	if err == nil || !strings.Contains(err.Error(), "voice.connect_timeout") {
		t.Fatal(err)
	}
}
