package dropby

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket/wsjson"
)

// 从工具请求到实际交付。电话本身和被它恢复的工作都能答复，后者也可能是
// 一项原先只有文字的研究。保持原来的工作 ID 以便回读素材和执行历史。
func TestVoiceResumeDelivery(t *testing.T) {
	for _, tc := range []struct {
		name                            string
		text, hangup, noFirst, ordinary bool
	}{
		{name: "文字接手", text: true},
		{name: "第二通电话接手"},
		{name: "第一次没有口头答复", noFirst: true},
		{name: "第二通先挂断且两次结论相同", hangup: true},
		{name: "电话接手原先的文字研究", ordinary: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, c, m, first := voiceFixture(t)
			const answer = "我还是选第一种。"
			var job Work
			if tc.ordinary {
				job = addWork(t, s, c, m, "research")
			} else {
				voicePart(t, s, first, "input", "帮我比较这两个方案", 10)
				job = voiceRequest(t, s, first, "compare", 200)
			}
			// 模拟器只替换模型。由实际 apply_instruction 恢复工作，核对这轮模型
			// 收到的交付协议，文字通过 send_message，电话通过 reply。
			var source string
			var resumed, posted bool
			e := NewEngine(s, modelFunc(func(ctx context.Context, in []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
				if source == "" {
					o := Outcome{Outcome: "比较完成"}
					if !tc.ordinary && !tc.noFirst {
						o.Reply = answer
					}
					return jsonReply(o), nil
				}
				if !resumed {
					resumed = true
					return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{toolCall("apply_instruction", map[string]any{"source_id": source, "resume_ids": []string{job.ID}})}}, nil
				}
				if ctx.Value(executingWorkKey{}) != job.ID {
					o := Outcome{Outcome: "已恢复"}
					if !tc.text {
						o.Reply = "好，我再看看。"
					}
					return jsonReply(o), nil
				}
				wire, _ := memberRequestMessages(in)
				if strings.Contains(wire[0].Content, voiceDeliveryPrompt) == tc.text {
					t.Errorf("错误的本轮交付协议 %q", wire[0].Content)
				}
				if !tc.text {
					return jsonReply(Outcome{Outcome: "补充完成", Reply: answer}), nil
				}
				if !posted {
					posted = true
					return ChatMessage{Role: "assistant", ToolCalls: []ToolCall{toolCall("send_message", map[string]any{"messages": []string{"这次从文字接着聊。"}})}}, nil
				}
				return jsonReply(Outcome{Outcome: "文字补充完成"}), nil
			}), testConfig())
			run := func() { e.dispatch(t.Context()); e.wg.Wait() }
			run()
			if err := s.endVoice(first, time.Minute); err != nil {
				t.Fatal(err)
			}
			second := voiceRecord{2, c.ID, m.ID, time.Now()}
			var request string
			if tc.text {
				msg := userMessage(c, "继续比较，加上交通费呢？")
				source = msg.ID
				if err := e.Submit(msg); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := s.beginVoice(second); err != nil {
					t.Fatal(err)
				}
				voicePart(t, s, second, "input", "继续比较，加上交通费呢？", 100)
				current := voiceRequest(t, s, second, "continue", 450)
				source, request = current.SourceID, current.ID
			}
			run()
			current, err := s.ReadWork(c.ID, job.ID)
			if err != nil || current.Status != "pending" || current.SourceID != source || current.OriginalSourceID != job.SourceID || current.voiceRequest != request {
				t.Fatal(current, err)
			}
			if tc.hangup {
				if err = s.endVoice(second, time.Second); err != nil {
					t.Fatal(err)
				}
			}
			run()
			current, err = s.ReadWork(c.ID, job.ID)
			if err != nil || current.Status != "done" || current.Attempts != 1 {
				t.Fatal(current, err)
			}
			// 两个结果要分别回到同一次委托。再次检查通知不能重复朗读，挂断后也不能再发私聊。
			if !tc.text && !tc.hangup {
				ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
				defer cancel()
				client, remote := voiceSockets(t, ctx)
				for range 2 {
					if err = s.voiceUpdates(ctx, client, second); err != nil {
						t.Fatal(err)
					}
				}
				for _, want := range []string{"好，我再看看。", answer} {
					var evt map[string]string
					if err = wsjson.Read(ctx, remote, &evt); err != nil || evt["delegation_id"] != "continue" || evt["content"] != want {
						t.Fatal(evt, err)
					}
				}
				if err = s.endVoice(second, 2*time.Second); err != nil {
					t.Fatal(err)
				}
				res := preferenceRequest(NewHandler(e), "GET", "/api/conversations/"+c.ID+"/voice/2?index", nil)
				var page voicePage
				if err = json.Unmarshal(res.Body.Bytes(), &page); err != nil || len(page.Replies) != 2 || page.Replies[1] != answer || page.Live {
					t.Fatal(page, err)
				}
			}
			var chat string
			if err = s.db.QueryRow("SELECT coalesce(group_concat(body,'' ORDER BY seq),'') FROM messages WHERE work_id=? AND author_id=?", job.ID, m.ID).Scan(&chat); err != nil {
				t.Fatal(err)
			}
			var want string
			if !tc.noFirst && !tc.ordinary {
				want = answer
			}
			if tc.text {
				want += "这次从文字接着聊。"
			}
			if tc.hangup {
				want += answer
			}
			if chat != want {
				t.Fatalf("原私聊收到 %q，预期 %q", chat, want)
			}
			// 同一工作的第一轮答复必须保留自己的状态，不能被第二轮改写。
			if !tc.noFirst && !tc.ordinary {
				var body, mode string
				if err = s.db.QueryRow("SELECT body,delivery FROM voice_replies WHERE request_id=? AND work_id=?", job.ID, job.ID).Scan(&body, &mode); err != nil || body != answer || mode != "chat" {
					t.Fatal(body, mode, err)
				}
			}
		})
	}
}

// 一个委托先后恢复两项工作。每项答复独立，重复消费同一轮只送一次。
// 先前的消息仍在原通话，不能因工作改约而搬进新电话的作品列表。
func TestVoiceRoundIdentity(t *testing.T) {
	s, c, m, first := voiceFixture(t)
	voicePart(t, s, first, "input", "查一下", 10)
	a := voiceRequest(t, s, first, "old", 100)
	if err := s.Publish(Message{ID: newID("msg"), AuthorID: m.ID, ConversationID: c.ID, Body: "原消息", workID: a.ID, CreatedAt: now()}, c.Revision); err != nil {
		t.Fatal(err)
	}
	b := addWork(t, s, c, m, "research")
	next := voiceRecord{2, c.ID, m.ID, time.Now()}
	if err := s.beginVoice(next); err != nil {
		t.Fatal(err)
	}
	voicePart(t, s, next, "input", "两份一起更新", 20)
	q := voiceRequest(t, s, next, "both", 200)
	e := NewEngine(s, nil, testConfig())
	if err := e.applyControl(t.Context(), c, q, Control{ResumeIDs: []string{a.ID, b.ID}}); err != nil {
		t.Fatal(err)
	}
	for i, w := range []Work{a, b} {
		current, err := s.ReadWork(c.ID, w.ID)
		if err != nil || current.voiceCall != next.id || current.voiceRequest != q.ID {
			t.Fatal(current, err)
		}
		for range 2 {
			tx, err := s.db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			if err = s.saveVoiceReply(tx, next, w.ID, Outcome{voiceRequest: current.voiceRequest, Reply: fmt.Sprintf("结论%d", i)}); err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
			if err = tx.Commit(); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := s.endVoice(next, time.Second); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		call voiceRecord
		n    int
	}{{first, 1}, {next, 2}} {
		items, err := s.voiceArtifacts(t.Context(), tc.call, 0)
		if err != nil || len(items) != tc.n {
			t.Fatal(tc.call.id, items, err)
		}
	}
}

// 旧表只有工作编号。模拟首轮版本升级，确认当年的答复、单独分享的文字以及
// 正在等待下一次执行的委托各归其位。再次打开不能把文字恢复的工作改回电话。
func TestVoiceDeliveryUpgrade(t *testing.T) {
	s, c, m, v := voiceFixture(t)
	voicePart(t, s, v, "input", "帮我比较两份报价", 10)
	job := voiceRequest(t, s, v, "first", 200)
	if err := s.Publish(Message{ID: newID("msg"), AuthorID: m.ID, ConversationID: c.ID, Body: "收到", workID: job.ID, CreatedAt: now()}, c.Revision); err != nil {
		t.Fatal(err)
	}
	if err := s.endVoice(v, time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DROP INDEX messages_voice_request;
 ALTER TABLE messages DROP COLUMN voice_request_id;
 ALTER TABLE work DROP COLUMN voice_request_id;
 DROP TABLE voice_replies;
 CREATE TABLE voice_replies(work_id TEXT PRIMARY KEY REFERENCES voice_requests(work_id) ON DELETE CASCADE,
 body TEXT NOT NULL,call_only INTEGER NOT NULL,delivery TEXT NOT NULL);
 INSERT INTO voice_replies VALUES(?, '原结论',0,'voice')`, job.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.initVoiceDelivery(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := s.ReadWork(c.ID, job.ID)
	if err != nil || upgraded.voiceCall != v.id || upgraded.voiceRequest != job.ID {
		t.Fatal(upgraded, err)
	}
	if err = s.AddUserMessage(userMessage(c, "继续比一下售后"), time.Hour); err != nil {
		t.Fatal(err)
	}
	e := NewEngine(s, nil, testConfig())
	if err = e.applyControl(t.Context(), c, latestChatWork(t, s, c.ID), Control{ResumeIDs: []string{job.ID}}); err != nil {
		t.Fatal(err)
	}
	if err = s.initVoiceDelivery(); err != nil {
		t.Fatal(err)
	}
	next, err := s.ReadWork(c.ID, job.ID)
	if err != nil || next.voiceCall != 0 || next.voiceRequest != "" {
		t.Fatal(next, err)
	}
	prior, err := s.voiceArtifacts(t.Context(), v, 0)
	if err != nil || len(prior) != 1 {
		t.Fatal(prior, err)
	}
	res := preferenceRequest(NewHandler(e), "GET", "/api/conversations/"+c.ID+"/voice/1?index", nil)
	var page voicePage
	if err = json.Unmarshal(res.Body.Bytes(), &page); err != nil || len(page.Replies) != 1 || page.Replies[0] != "原结论" {
		t.Fatal(page, err)
	}
}
