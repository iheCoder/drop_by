package dropby

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"drop_by/internal/dropby/model/gemini"
	"drop_by/internal/dropby/model/openai"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

type discoveryWireTool struct {
	Type, Name, Description string
	DeferLoading            bool `json:"defer_loading"`
	Tools                   []discoveryWireTool
	Parameters              json.RawMessage
}

type discoveryRequest struct {
	Store bool
	Input []json.RawMessage
	Tools []discoveryWireTool
}

// 回放元旦投票故障中实际收到的 WebSocket 完成事件。样本保留三项输出的原始结构，
// 替换现场 ID、选项和用量。真人发起投票后，成员必须能投进同一张卡，下一轮还能收到回执。
func TestHostedToolSearchRecordsMemberVote(t *testing.T) {
	s, room, member := fixture(t)
	event, err := os.ReadFile("testdata/openai-hosted-poll.json")
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		// 模拟供应商读取完整工具目录，和实际 Responses 连接一样不套用库默认的 32 KiB 上限。
		conn.SetReadLimit(-1)
		var req discoveryRequest
		if err := wsjson.Read(r.Context(), conn, &req); err != nil {
			t.Error(err)
			return
		}
		reply := event
		switch calls.Add(1) {
		case 1:
			if !strings.Contains(asJSON(req.Input), "msg_example_poll") {
				t.Error("成员没有收到这张投票")
			}
		case 2:
			// 搜索记录原样交还给供应商，实际投票则单独配对本地回执。
			var sawSearch, sawReceipt bool
			for _, raw := range req.Input {
				var item struct {
					Type      string
					CallID    string `json:"call_id"`
					Arguments json.RawMessage
				}
				if err := json.Unmarshal(raw, &item); err != nil {
					t.Error(err)
					return
				}
				switch item.Type {
				case "tool_search_call":
					sawSearch = string(item.Arguments) == `{"paths":["chat_extras"]}`
				case "function_call_output":
					sawReceipt = item.CallID == "cast_vote"
				}
			}
			if !sawSearch || !sawReceipt {
				t.Error("下一次请求缺少原始搜索记录或对应的投票回执", sawSearch, sawReceipt)
			}
			reply = []byte(`{"type":"response.completed","response":{"id":"done","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"{\"outcome\":\"已投票\"}"}]}],"usage":{"input_tokens":80,"output_tokens":10}}}`)
		default:
			t.Error("投票后出现意外的额外模型请求")
			return
		}
		if err := conn.Write(r.Context(), websocket.MessageText, reply); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	cfg := testConfig()
	cfg.setModelEndpoint(server.URL)
	cfg.setSteering(true)
	e := NewEngine(s, &HTTPModel{Store: s, Config: cfg, Client: server.Client()}, cfg)
	poll := mentionedMessage(room, member, "假期去哪儿？")
	poll.ID = "msg_example_poll"
	poll.Card = &ChatCard{Kind: "poll", Options: []string{"山上", "海边"}}
	if err := e.Submit(poll); err != nil {
		t.Fatal(err)
	}
	work := latestChatWork(t, s, room.ID)
	if err := e.process(t.Context(), work); err != nil {
		t.Fatal(err)
	}
	runs, err := s.ToolRuns(room.ID, work.ID)
	if err != nil || calls.Load() != 2 || len(runs) != 1 || runs[0].Name != "chat_card" || runs[0].Status != "succeeded" {
		t.Fatal("预期只有一次成功的本地投票", runs, calls.Load(), err)
	}
	// 发起人提交自己的票后，从正式接口读到两张票及各自的归属和选项。
	result := requestChat(t, NewHandler(e), "PUT", "/api/conversations/"+room.ID+"/messages/"+poll.ID+"/card-entry", `{"option":0}`, 200)
	var card ChatCard
	if err := json.Unmarshal(result.Body.Bytes(), &card); err != nil || len(card.Entries) != 2 {
		t.Fatal("投票结果缺少选票", card, err)
	}
	memberVote, userVote := card.Entries[0], card.Entries[1]
	if memberVote.ActorID != member.ID || memberVote.Option == nil || *memberVote.Option != 1 ||
		userVote.ActorID != "user" || userVote.Option == nil || *userVote.Option != 0 {
		t.Fatal("预期成员投海边，发起人投山上", card.Entries)
	}
}

// 一次完整成员行动包含托管发现、本地写入、断点恢复和成员自己整理窗口。
// 模拟的供应商只产生调用；能否发卡和能否读回回执均由真实 Store 和 Engine 验证。
func TestMemberHostedDiscoverySurvivesRestartAndOrganization(t *testing.T) {
	s, room, member := fixture(t)
	work := addWork(t, s, room, member, "followup")
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/responses" {
			t.Errorf("意外的请求 %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		var req discoveryRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		input := asJSON(req.Input)
		if req.Store || strings.Contains(input, "tool_change") {
			t.Error("请求不应依赖服务端历史或包含本地目录记录")
		}
		switch n := calls.Add(1); n {
		case 1:
			var direct, deferred []string
			search := false
			for _, tool := range req.Tools {
				switch tool.Type {
				case "function":
					direct = append(direct, tool.Name)
				case "namespace":
					for _, child := range tool.Tools {
						deferred = append(deferred, child.Name)
						if !child.DeferLoading || len(child.Parameters) == 0 {
							t.Error("目录应向供应商交付完整的延迟声明", child.Name)
						}
					}
					if tool.Name == "chat_extras" && (!strings.Contains(tool.Description, "接龙") || !strings.Contains(tool.Description, "揭晓")) {
						t.Error("成员看不到互动卡片的用途")
					}
				case "tool_search":
					search = true
				}
			}
			slices.Sort(deferred)
			if !search || len(direct) != 16 || !slices.Contains(direct, "search_capabilities") || !slices.Contains(direct, "load_skill") || !slices.Contains(direct, "send_private") || !slices.Contains(direct, personalFocusTool) || !slices.Contains(direct, "group_chat") ||
				!slices.Equal(deferred, []string{"apply_instruction", "artifact_app", "ask_question", "cancel_work", "chat_card", "install_skill", "save_artifact", "schedule_exploration", "schedule_followup", "set_wakeup_rhythm"}) {
				t.Error("首个群聊请求的直接工具与目录不符", direct, deferred)
			}
			fmt.Fprintf(w, `{"status":"completed","output":[{"type":"tool_search_call","execution":"server","arguments":{"paths":["chat_extras"]}},{"type":"tool_search_output","execution":"server","id":"search1","provider_extra":"recover-me","tools":[{"type":"namespace","name":"chat_extras","tools":[{"type":"function","name":"chat_card"}]}]},{"type":"function_call","namespace":"chat_extras","call_id":"card-once","name":"chat_card","arguments":%q}],"usage":{"input_tokens":200,"output_tokens":30}}`, asJSON(map[string]string{"kind": "reveal", "text": "猜一猜", "reveal": "原始答案"}))
		case 2, 3:
			for _, want := range []string{"recover-me", `"namespace":"chat_extras"`, `"type":"function_call_output"`, `"call_id":"card-once"`, "message_id"} {
				if !strings.Contains(input, want) {
					t.Error("恢复丢失搜索、实际调用或写入回执", want)
				}
			}
			if n == 2 {
				http.Error(w, `{"error":{"message":"synthetic interruption"}}`, http.StatusBadRequest)
				return
			}
			fmt.Fprintf(w, `{"status":"completed","output":[{"type":"function_call","call_id":"organize1","name":"organize_context","arguments":%q}],"usage":{"input_tokens":160,"output_tokens":10}}`, asJSON(map[string]string{"note": "我已经发了谜题。"}))
		case 4:
			if strings.Contains(input, "recover-me") || !strings.Contains(input, "我已经发了谜题") {
				t.Error("成员整理后的回读窗口有误")
			}
			checkRestoredDiscovery(t, req.Input, "chat_card")
			io.WriteString(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"{\"outcome\":\"完成\"}"}]}],"usage":{"input_tokens":100,"output_tokens":6}}`)
		default:
			t.Errorf("意外的第 %d 次模型调用", n)
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	cfg := testConfig()
	cfg.setModelEndpoint(server.URL)
	engine := func() *Engine { return NewEngine(s, &HTTPModel{Config: cfg, Store: s, Client: server.Client()}, cfg) }
	if _, err := engine().memberAction(t.Context(), room, member, work); err == nil || !strings.Contains(err.Error(), "synthetic interruption") {
		t.Fatal("应在发卡成功后的第二次请求遇到预设中断", err)
	}
	cp, err := s.loadAction(work.ID, member.ID)
	if err != nil || !strings.Contains(asJSON(cp.Messages), "recover-me") {
		t.Fatal("原始发现未落盘", err)
	}

	// 同一份断点也能直接交给另一个厂商。它获得本地函数、聊天事实和业务回执。
	defs := engine().Tools.Definitions(member, room, work)
	other := &gemini.Client{}
	raw, err := other.Build(cp.Messages, -1, defs, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"functionDeclarations", "parametersJsonSchema", "先前的工具结果（card-once）", "message_id", "原始答案", "send_private", personalFocusTool} {
		if !bytes.Contains(raw, []byte(want)) {
			t.Error("Gemini 请求丢失定义或工具事实", want)
		}
	}
	for _, leak := range []string{"tool_search", "additional_tools", "recover-me", "defer_loading", "tool_change"} {
		if bytes.Contains(raw, []byte(leak)) {
			t.Error("Gemini 误收了 OpenAI 协议记录", leak)
		}
	}
	if _, err = engine().memberAction(t.Context(), room, member, work); err != nil {
		t.Fatal(err)
	}
	msgs, err := s.Messages(room.ID, 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	cards := 0
	for _, msg := range msgs {
		if msg.Card != nil && msg.Card.Kind == "reveal" && msg.Card.Reveal == "原始答案" {
			cards++
		}
	}
	runs, err := s.ToolRuns(room.ID, work.ID)
	if err != nil || calls.Load() != 4 || cards != 1 || len(runs) != 2 {
		t.Fatal("恢复后业务调用或卡片重复", cards, runs, err)
	}
}

func checkRestoredDiscovery(t *testing.T, input []json.RawMessage, name string) {
	t.Helper()
	var names []string
	for _, raw := range input {
		var item discoveryWireTool
		if err := json.Unmarshal(raw, &item); err != nil {
			t.Error(err)
			return
		}
		if item.Type != "additional_tools" {
			continue
		}
		for _, ns := range item.Tools {
			for _, f := range ns.Tools {
				if f.DeferLoading || len(f.Parameters) == 0 {
					t.Error("应恢复可直接调用的完整参数", f.Name)
				}
				names = append(names, f.Name)
			}
		}
	}
	if !slices.Equal(names, []string{name}) {
		t.Error("恢复了未发现的工具，或漏掉已发现工具", names)
	}
}

func TestDiscoverySceneDefaultsAndCompatibleProviders(t *testing.T) {
	s, group, member := fixture(t)
	box := &Toolbox{Store: s, Config: testConfig()}
	client := &openai.Client{ToolDiscovery: true}
	for _, tc := range []struct {
		room, work    string
		eagerArtifact bool
	}{
		{"group", "chat", false}, {"direct", "chat", false}, {"group", "research", true}, {"personal", "explore", true},
	} {
		t.Run(tc.room+"/"+tc.work, func(t *testing.T) {
			room := group
			room.Kind = tc.room
			defs := box.Definitions(member, room, Work{Kind: tc.work})
			raw, err := client.Build(nil, -1, defs, true, nil)
			if err != nil {
				t.Fatal(err)
			}
			var req discoveryRequest
			if err = json.Unmarshal(raw, &req); err != nil {
				t.Fatal(err)
			}
			direct := map[string]bool{}
			for _, f := range req.Tools {
				if f.Type == "function" {
					direct[f.Name] = true
				}
			}
			if direct["save_artifact"] != tc.eagerArtifact || !direct["send_private"] || !direct[personalFocusTool] {
				t.Fatal("场景错放了基本能力或作品工具", direct)
			}
		})
	}
	raw, err := client.Build(nil, -1, nil, true, nil)
	if err != nil || bytes.Contains(raw, []byte(`"tools"`)) {
		t.Fatal("零工具判断多出了搜索入口", err)
	}
	native := modelProvider{Protocol: responsesProtocol, BaseURL: "https://api.openai.com/v1"}
	compatible := modelProvider{Protocol: responsesProtocol, BaseURL: "https://example.test/v1"}
	if !native.toolDiscoveryEnabled() || compatible.toolDiscoveryEnabled() {
		t.Fatal("官方与兼容接入点默认值不符")
	}
	// 一个暂停研究的群重新开放时，原先缺少的网页能力从此刻直接可用。
	// 预约研究仍由成员按需发现，两个原有交流工具也不必重复追加。
	group.ResearchPaused = true
	work := Work{Kind: "chat"}
	history, err := client.PrepareToolHistory(nil, box.Definitions(member, group, work))
	if err != nil {
		t.Fatal(err)
	}
	group.ResearchPaused = false
	defs := box.Definitions(member, group, work)
	history, err = client.PrepareToolHistory(append(history, ChatMessage{Role: "user", Content: "后台研究已恢复"}), defs)
	if err != nil {
		t.Fatal(err)
	}
	raw, err = client.Build(history, -1, defs, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	var request discoveryRequest
	if err := json.Unmarshal(raw, &request); err != nil {
		t.Fatal(err)
	}
	var added []string
	for _, item := range request.Input {
		var change discoveryWireTool
		if err := json.Unmarshal(item, &change); err != nil {
			t.Fatal(err)
		}
		for _, f := range change.Tools {
			// 暂停时仍可查本机目录。恢复时，在线目录参数随新声明一起追加。
			if f.Name == "search_capabilities" && !strings.Contains(string(f.Parameters), `"online"`) {
				t.Error("恢复后没有在线目录参数")
			}
			added = append(added, f.Name)
		}
	}
	if !slices.Equal(added, []string{"search", "read_page", "search_capabilities"}) {
		t.Fatal("恢复研究后的实际追加不符", added)
	}
}

// 独立 /responses/compact 只返回摘要。模拟一次超额和随后两次生成，
// 检查真正的下一次 input 能用已展开的卡片，暂停的预约和未展开的选择题仍不会被带回。
func TestStandaloneCompactionRestoresDiscoveredTools(t *testing.T) {
	s, room, member := fixture(t)
	var compactions, generations atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req discoveryRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		input := asJSON(req.Input)
		switch r.URL.Path {
		case "/responses/input_tokens":
			if strings.Contains(input, "old-search-event") {
				io.WriteString(w, `{"input_tokens":3200}`)
			} else {
				io.WriteString(w, `{"input_tokens":600}`)
			}
		case "/responses/compact":
			compactions.Add(1)
			if !strings.Contains(input, "old-search-event") {
				t.Error("压缩材料没有原生发现历史")
			}
			io.WriteString(w, `{"output":[{"type":"compaction","encrypted_content":"compact-fixture"}],"usage":{"input_tokens":3200,"output_tokens":30}}`)
		case "/responses":
			generations.Add(1)
			checkRestoredDiscovery(t, req.Input, "chat_card")
			if !strings.Contains(input, "compact-fixture") || strings.Contains(input, "old-search-event") ||
				strings.Index(input, "compact-fixture") > strings.Index(input, "additional_tools") || strings.Contains(input, "schedule_followup") {
				t.Error("摘要、恢复声明和已撤回工具的相对位置有误")
			}
			io.WriteString(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"完成"}]}],"usage":{"input_tokens":600,"output_tokens":2}}`)
		default:
			t.Error(r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	cfg := testConfig()
	cfg.setModelEndpoint(server.URL)
	cfg.editScenes(modelScenes[:], func(scene *modelSettings) { scene.ContextTokenBudget = 2400 })
	model := &HTTPModel{Config: cfg, Store: s, Client: server.Client()}
	backend := &openai.Client{Model: cfg.ChatModelName(), Provider: "OpenAI", BaseURL: server.URL}
	room.ResearchPaused = true
	defs := (&Toolbox{Store: s, Config: cfg}).Definitions(member, room, Work{Kind: "chat"})
	chain := []ChatMessage{
		{Role: "system", Content: member.Profile},
		{Role: "user", Content: strings.Repeat("虚构的已读资料。", 310)},
		{Role: "assistant", NativeSource: backend.Source(), LoadedTools: []string{"chat_card", "schedule_followup"}, ResponseItems: []json.RawMessage{
			json.RawMessage(`{"type":"tool_search_output","id":"old-search-event","tools":[{"type":"namespace","name":"chat_extras","tools":[{"type":"function","name":"chat_card"}]},{"type":"namespace","name":"future_work","tools":[{"type":"function","name":"schedule_followup"}]}]}`),
		}},
		{Role: "user", Content: "当前原话", PendingDelivery: true},
	}
	for range 2 {
		reply, err := completeModel(t.Context(), model, &chain, defs, false)
		if err != nil {
			t.Fatal(err)
		}
		chain = append(chain, reply, ChatMessage{Role: "user", Content: "接着聊"})
	}
	if compactions.Load() != 1 || generations.Load() != 2 {
		t.Fatal("恢复后重复压缩或生成次数错误", compactions.Load(), generations.Load())
	}
}
