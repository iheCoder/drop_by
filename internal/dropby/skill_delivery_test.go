package dropby

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func TestSlashSelectionBeforeFencedCode(t *testing.T) {
	// 点选的前缀独立成行后，代码内的斜杠不参与点名，围栏后的正文仍可点名。
	for _, fence := range []string{"```", "~~~"} {
		names := slashNames("/table\n" + fence + "sh\n/story\n" + fence + "\n/edit")
		if strings.Join(names, " ") != "table edit" {
			t.Fatal(names)
		}
	}
}

func writeStorySkill(t *testing.T, s *Store, body string) string {
	t.Helper()
	dir := filepath.Join(filepath.Dir(s.path), "skills", "story")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	text := "---\nname: story\ndescription: test\n---\n" + body
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	return text
}

// 群里既有真人旧请求也有同伴写下的斜杠。只有新真人消息在正式行动时点名。
// 首次生成失败后技能文件有更新。旧消息从断点恢复，工具期间的新消息用新版本。
func TestRequestedSkillDeliveryAndRecovery(t *testing.T) {
	s, room, m := fixture(t)
	writeStorySkill(t, s, "第一版的尾注")
	old := userMessage(room, "/story 旧请求")
	peer := userMessage(room, "/story 同伴意见")
	peer.AuthorID = m.ID
	fresh := userMessage(room, "/story 接着上次写")
	for _, msg := range []Message{old, peer, fresh} {
		if err := s.Publish(msg, room.Revision); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.db.QueryRow("SELECT min(seq),max(seq) FROM messages WHERE conversation_id=?", room.ID).Scan(&old.Seq, &fresh.Seq); err != nil {
		t.Fatal(err)
	}
	if err := s.recordObservation(room, m.ID, old.Seq, nil, nil); err != nil {
		t.Fatal(err)
	}
	work := addWork(t, s, room, m, "chat")
	work.SourceID, work.Instruction = fresh.ID, fresh.Body
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model string
			Input json.RawMessage
			Tools []json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		raw := string(req.Input)
		if req.Model == "gpt-6-luna" {
			if !strings.Contains(raw, fresh.Body) || strings.Contains(raw, "requested_skills") || len(req.Tools) > 0 {
				t.Error("群聊接话判断应保留原话，不加载技能或工具")
			}
			io.WriteString(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"{\"join\":true}"}]}],"usage":{"input_tokens":20,"output_tokens":8}}`)
			return
		}
		n := calls.Add(1)
		if strings.Count(raw, fresh.Body) != 1 {
			t.Error("点名消息原文丢失或重复", n)
		}
		switch n {
		case 1, 2:
			if strings.Count(raw, "第一版的尾注") != 1 || strings.Contains(raw, "新版的尾注") {
				t.Error("点名没有准确保留首份技能正文", n)
			}
			if n == 1 {
				w.WriteHeader(400)
				return
			}
			if err := s.Publish(userMessage(room, "/story 还要一个结尾"), room.Revision); err != nil {
				t.Error(err)
			}
			io.WriteString(w, `{"status":"completed","output":[{"type":"function_call","name":"whiteboard","call_id":"look","arguments":"{\"action\":\"list\"}"}],"usage":{"input_tokens":1000,"output_tokens":50}}`)
			return
		case 3:
			if strings.Count(raw, "第一版的尾注") != 1 || strings.Count(raw, "新版的尾注") != 1 || !strings.Contains(raw, "还要一个结尾") {
				t.Error("工具后的追加点名没有准确交付")
			}
		case 4:
			if strings.Contains(raw, "requested_skills") || strings.Contains(raw, "版的尾注") || !strings.Contains(raw, "还要一个结尾") {
				t.Error("完成后的窗口应只保留点名原话")
			}
		default:
			t.Error("意外请求", n)
		}
		io.WriteString(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"{\"outcome\":\"好\"}"}]}],"usage":{"input_tokens":1000,"output_tokens":20}}`)
	}))
	defer server.Close()
	cfg := testConfig()
	cfg.setModelEndpoint(server.URL)
	cfg.editScenes([]modelScene{sceneQuickDecision}, func(s *modelSettings) { s.Model = "gpt-6-luna" })
	model := &HTTPModel{Config: cfg, Store: s, Client: server.Client()}
	e := NewEngine(s, model, cfg)
	if joined, err := e.groupInterest(t.Context(), room, m, work, old.Seq, fresh.Seq); err != nil || !joined {
		t.Fatalf("判断失败 %v", err)
	}
	if _, err := e.memberAction(t.Context(), room, m, work); err == nil {
		t.Fatal("首次正式请求应失败")
	}
	writeStorySkill(t, s, "新版的尾注")
	e = NewEngine(s, model, cfg)
	if _, err := e.memberAction(t.Context(), room, m, work); err != nil {
		t.Fatal(err)
	}
	next := addWork(t, s, room, m, "followup")
	if _, err := e.memberAction(t.Context(), room, m, next); err != nil || calls.Load() != 4 {
		t.Fatalf("恢复或接续失败 %v，调用 %d", err, calls.Load())
	}
	rows, err := s.Messages(room.ID, 0, 10)
	if err != nil || len(rows) != 4 || rows[2].Body != fresh.Body || strings.Contains(asJSON(rows), "requested_skills") {
		t.Fatalf("聊天记录被改写 %v", err)
	}
}

// 私聊实时追加直接进入 steering，绕过了工具后的增量读取。检查序列化的
// update 与沿用的聊天原文容器，确认技能正文完整、已确认的游标只前进一次。
func TestRequestedSkillSteering(t *testing.T) {
	s, _, m := fixture(t)
	room, err := s.CreateConversation(m.Name, "direct", []string{m.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	text := writeStorySkill(t, s, strings.Repeat("细节", 4000)+"落款")
	incoming := userMessage(room, "/story 换个开头")
	if err := s.Publish(incoming, room.Revision); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig()
	cfg.setSteering(true)
	e := NewEngine(s, modelFunc(func(ctx context.Context, _ []ChatMessage, _ []ToolDefinition, _ bool) (ChatMessage, error) {
		input := ctx.Value(steeringKey{}).(*steeringInput)
		// 预估放不下时保持未读，不能只把正文之外的消息标成交付成功。
		input.RemainingInput = new(100)
		if updates, err := input.Read(); err != nil || len(updates) != 0 {
			t.Fatal("超长插话应留给下个完整窗口", err)
		}
		input.RemainingInput = new(100_000)
		updates, err := input.Read()
		if err != nil || len(updates) != 1 {
			t.Fatalf("追加失败 %v", err)
		}
		block := ChatMessage{Role: "user", Content: "真人追加的消息：" + asJSON(updates)}
		_, batch, ok := messageBlock(block)
		if !ok || len(batch) != 1 || batch[0].Body != incoming.Body || len(batch[0].RequestedSkills) != 1 || batch[0].RequestedSkills[0].Content != text {
			t.Fatal("追加未完整交付原话与技能")
		}
		if strings.Contains(asJSON(completedHistory([]ChatMessage{block})), "落款") {
			t.Fatal("追加的技能在行动结束后仍留在窗口")
		}
		input.Applied[updates[0].ID] = true
		return jsonReply(Outcome{}), nil
	}), cfg)
	var chain []ChatMessage
	var seen int64
	if _, err := e.completeMemberModel(t.Context(), room, &seen, &chain, nil); err != nil || seen == 0 {
		t.Fatalf("未确认追加交付 %v", err)
	}
}

// 真正超过可用窗口才收起正文。模拟供应商按原文件的字符位置指定最后一段，
// 后继输入应配对这一段与工具调用，且不能再次灌入已换出的超长原文。
func TestRequestedSkillOverCapacity(t *testing.T) {
	s, room, m := fixture(t)
	const tail = "最后一句留白"
	text := writeStorySkill(t, s, strings.Repeat("大段材料", 16000)+tail)
	msg := userMessage(room, "/story 写个续篇")
	if err := s.Publish(msg, room.Revision); err != nil {
		t.Fatal(err)
	}
	work := addWork(t, s, room, m, "chat")
	work.SourceID, work.Instruction = msg.ID, msg.Body
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Input json.RawMessage }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		raw := string(req.Input)
		tooBig := strings.Contains(raw, "大段材料")
		switch r.URL.Path {
		case "/responses/input_tokens":
			tokens := 8000
			if tooBig {
				tokens = 80000
			}
			fmt.Fprintf(w, `{"input_tokens":%d}`, tokens)
		case "/responses":
			if tooBig || !strings.Contains(raw, msg.Body) || !strings.Contains(raw, "load_skill") || !strings.Contains(raw, "尚未交付") {
				t.Error("超限时应保留原话和技能分段回读入口")
			}
			if calls.Add(1) == 1 {
				args := asJSON(map[string]any{"name": "story", "offset": utf8.RuneCountInString(text) - utf8.RuneCountInString(tail), "limit": utf8.RuneCountInString(tail)})
				fmt.Fprintf(w, `{"status":"completed","output":[{"type":"function_call","name":"load_skill","call_id":"skill_tail","arguments":%q}],"usage":{"input_tokens":8000,"output_tokens":50}}`, args)
				return
			}
			if !strings.Contains(raw, tail) || strings.Count(raw, "skill_tail") != 2 {
				t.Error("未读回技能尾段或未配对结果")
			}
			io.WriteString(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"{\"outcome\":\"已读\"}"}]}],"usage":{"input_tokens":8000,"output_tokens":20}}`)
		default:
			t.Error("无历史时不需要额外压缩", r.URL.Path)
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	cfg := testConfig()
	cfg.setModelEndpoint(server.URL)
	cfg.editScenes(modelScenes[:], func(s *modelSettings) { s.ContextTokenBudget = 25000 })
	e := NewEngine(s, &HTTPModel{Config: cfg, Store: s, Client: server.Client()}, cfg)
	if _, err := e.memberAction(t.Context(), room, m, work); err != nil || calls.Load() != 2 {
		t.Fatalf("分段读取失败 %v，调用 %d", err, calls.Load())
	}
}

// 相邻多项按用户指定顺序交付，正文中的目录、链接、代码示例和未安装名称不触发读取。
// 已停用时显式说明状态，避免成员误认为看过技能。
func TestRequestedSkillsOnlyFromExplicitText(t *testing.T) {
	s, _, _ := fixture(t)
	for _, name := range []string{"draft", "draft-review", "写作", "off", "example", "draft!"} {
		writeSkill(t, filepath.Join(filepath.Dir(s.path), "skills", name), "---\nname: "+name+"\ndescription: 测试\n---\n内容 "+name)
	}
	if err := s.changeSkill("off", new(bool)); err != nil {
		t.Fatal(err)
	}
	body := "请用 /draft-review /写作，接着写 /draft-review /off /missing /draft!\nhttps://test.local/example /example/path \x60foo /example bar\x60\n~~~md\n/example\n~~~\n@小禾 /draft"
	card := Message{AuthorID: "user", Body: "/draft", Card: &ChatCard{Kind: "poll"}}
	s.attachRequestedSkills(&card)
	if len(card.RequestedSkills) > 0 {
		t.Fatal("卡片标题不应触发技能")
	}
	got := s.requestedSkills(body)
	if len(got) != 5 || got[0].Name != "draft-review" || got[1].Name != "写作" || got[2].Issue == "" || got[2].Content != "" || got[3].Name != "draft!" || got[4].Name != "draft" {
		t.Fatal(got)
	}
}
