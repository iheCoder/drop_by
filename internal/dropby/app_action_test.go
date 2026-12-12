package dropby

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"drop_by/internal/dropby/tools/artifact"
)

// 三个作品全部走正式的保存和分享工具。平台无须了解有哪些物品、谁能掷骰或画布有多大。
func shareApp(t *testing.T, box *Toolbox, c Conversation, m Member, w Work, file, title string) string {
	t.Helper()
	source, err := os.ReadFile("testdata/apps/" + file + ".html")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := box.Execute(t.Context(), c, m, w, toolCall("save_artifact", map[string]any{"format": "html", "title": title, "content": string(source)}))
	var saved struct {
		ID     string `json:"tool_run_id"`
		Result struct {
			ID string `json:"artifact_id"`
		}
	}
	if err != nil || json.Unmarshal([]byte(raw), &saved) != nil || saved.Result.ID == "" {
		t.Fatalf("%s %v", raw, err)
	}
	intro := map[string]string{
		"studio":    "我先铺好底色了。挑一格，拼上你喜欢的图案吧。",
		"flight":    "飞行棋开桌了，谁先来掷骰子？",
		"checklist": "露营清单放这儿了，大家勾自己的那份吧。",
	}
	// 仅清单选择在消息内使用。飞行棋和画布省略参数，仍从预览打开完整页面。
	send := map[string]any{"messages": []string{intro[file]}, "evidence": []string{saved.ID}}
	if file == "checklist" {
		send["inline"] = true
	}
	sent, err := box.Execute(t.Context(), c, m, w, toolCall("send_message", send))
	var receipt toolReceipt
	if err != nil || json.Unmarshal([]byte(sent), &receipt) != nil || receipt.Status != "succeeded" {
		t.Fatal(sent, err)
	}
	return saved.Result.ID
}

func TestAppMemberActions(t *testing.T) {
	s, c, people := groupWithMembers(t, 2)
	engine := NewEngine(s, nil, testConfig())
	box, h := engine.Tools, NewHandler(engine)
	works := []Work{addWork(t, s, c, people[0], "research"), addWork(t, s, c, people[1], "research")}
	call := func(person int, call ToolCall, expected string) toolReceipt {
		t.Helper()
		result, err := box.Execute(t.Context(), c, people[person], works[person], call)
		var receipt toolReceipt
		if err != nil || json.Unmarshal([]byte(result), &receipt) != nil || receipt.Status != expected {
			t.Fatalf("%s %s %v", call.Function.Arguments, result, err)
		}
		return receipt
	}
	invoke := func(person int, id, action string, args any) toolReceipt {
		t.Helper()
		return call(person, toolCall(artifact.AppName, map[string]any{"op": "invoke", "id": id, "action": action, "args": args}), "succeeded")
	}
	checklist := shareApp(t, box, c, people[0], works[0], "checklist", "海边露营")
	flight := shareApp(t, box, c, people[1], works[1], "flight", "云上航线")
	studio := shareApp(t, box, c, people[0], works[0], "studio", "拼贴工坊")
	chat, stop := engine.Hub.Subscribe()
	defer stop()

	// 还没有页面打开。先发现操作，再由两个成员和真人独立勾选，检查谁做了什么。
	for _, spec := range []struct{ id, field string }{{checklist, "taskId"}, {flight, "plane"}, {studio, "rotation"}} {
		receipt := call(1, toolCall(artifact.AppName, map[string]any{"op": "describe", "id": spec.id}), "succeeded")
		if !strings.Contains(string(receipt.Result), spec.field) {
			t.Fatalf("找不到参数 %s", receipt.Result)
		}
	}
	for person := range people {
		invoke(person, checklist, "check", map[string]any{"taskId": "tent", "done": true})
	}
	body := `{"op":"invoke","version":1,"request_id":"one-click","action":"check","args":{"taskId":"tent","done":true}}`
	readApp(t, h, checklist, body)
	readApp(t, h, checklist, body)
	snap := readApp(t, h, checklist, `{"op":"read","path":["checks","tent"]}`)
	if snap.Revision != 3 || len(snap.Value.(map[string]any)) != 3 {
		t.Fatal(snap)
	}
	history := readApp(t, h, checklist, `{"op":"history"}`)
	for i, id := range []string{people[0].ID, people[1].ID, "user"} {
		event := history.Value.([]any)[i].(map[string]any)
		if event["actor"].(map[string]any)["id"] != id || event["action"] != "check" {
			t.Fatal(event)
		}
	}
	// 一次掷骰回执重放不改变游戏，越过轮次的角色也只能看到作品返回的规则错误。
	invoke(0, flight, "join", nil)
	invoke(1, flight, "join", nil)
	invoke(1, flight, "start", nil)
	roll := toolCall(artifact.AppName, map[string]any{"id": flight, "op": "invoke", "action": "roll"})
	if got := call(1, roll, "failed"); !strings.Contains(string(got.Result), "轮到") {
		t.Fatal(string(got.Result))
	}
	first := call(0, roll, "succeeded")
	if again := call(0, roll, "succeeded"); asJSON(first) != asJSON(again) {
		t.Fatal(again)
	}
	invoke(0, flight, "move", map[string]any{"plane": 1})
	if v := readApp(t, h, flight, `{"op":"read","path":["game","die"]}`); v.Revision != 5 || v.Value != float64(0) {
		t.Fatal(v)
	}
	requestChat(t, h, "POST", "/api/artifacts/"+flight+"/app", `{"op":"invoke","version":1,"action":"roll","base":3}`, 409)

	// 回读完整参数和结果，包含调用方自选的颜色、坐标、旋转及原始作者。
	placed := invoke(1, studio, "place", map[string]any{"x": 2, "y": 5, "tile": "arc", "color": "green", "rotation": 3})
	read := call(1, toolCall("read_tool_result", map[string]any{"id": placed.ID}), "succeeded")
	if !strings.Contains(string(read.Result), "green") || !strings.Contains(string(read.Result), "B5") {
		t.Fatal(string(read.Result))
	}
	got := call(0, toolCall(artifact.AppName, map[string]any{"id": studio, "op": "read", "path": []string{"tiles", "B5", "by", "id"}}), "succeeded")
	if !strings.Contains(string(got.Result), people[1].ID) {
		t.Fatal(string(got.Result))
	}
	invoke(0, studio, "erase", map[string]any{"x": 2, "y": 5})
	if v := readApp(t, h, studio, `{"op":"read","path":["tiles","B5"]}`); v.Found {
		t.Fatal(v)
	}
	if len(chat) != 1 {
		t.Fatalf("仅普通 read_tool_result 会发聊天通知，实际 %d", len(chat))
	}
}

func TestAppActionTimeout(t *testing.T) {
	s, c, m := fixture(t)
	id := saveTestApp(t, s, c, m, `<script type="application/dropby+javascript">({actions:{loop:{run(){while(true){}}}}})</script>`)
	cfg := testConfig()
	cfg.AppActionTimeout = 100 * time.Millisecond
	h := NewHandler(NewEngine(s, nil, cfg))
	raw := requestChat(t, h, "POST", "/api/artifacts/"+id+"/app", `{"op":"invoke","action":"loop"}`, 400)
	if !strings.Contains(raw.Body.String(), "100ms") {
		t.Fatal(raw.Body.String())
	}
	if v := readApp(t, h, id, `{"op":"read"}`); v.Revision != 0 {
		t.Fatal(v)
	}
}

// 供人工体验的隔离入口。仅显式运行测试时启用，不读取正式库，不启动调度或调用付费模型。
func TestAppShowcase(t *testing.T) {
	if os.Getenv("DROPBY_APP_SHOWCASE") != "1" {
		t.Skip("按需启动本机作品体验页")
	}
	dir := os.Getenv("DROPBY_APP_SHOWCASE_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	engine := NewEngine(s, nil, testConfig())
	rooms, err := s.Conversations()
	if err != nil {
		t.Fatal(err)
	}
	if len(rooms) == 0 {
		people := []Member{
			{ID: "wei", Name: "阿苇", AvatarIcon: "cat", Color: "jade", CreatedAt: now()},
			{ID: "lin", Name: "林川", AvatarIcon: "sun", Color: "apricot", CreatedAt: now()},
			{ID: "yun", Name: "小云", AvatarIcon: "cloud", Color: "blue", CreatedAt: now()},
		}
		for _, m := range people {
			if err = s.AddMember(m); err != nil {
				t.Fatal(err)
			}
		}
		c, err := s.CreateConversation("周末俱乐部", "group", []string{"wei", "lin", "yun"}, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		for i, sample := range []struct{ file, title string }{{"studio", "拼贴工坊 · 一起做张海报"}, {"flight", "云上航线 · 多人飞行棋"}, {"checklist", "海边露营 · 行前清单"}} {
			m := people[i]
			work := addWork(t, s, c, m, "research")
			id := shareApp(t, engine.Tools, c, m, work, sample.file, sample.title)
			if sample.file == "checklist" {
				out, err := engine.Tools.Execute(t.Context(), c, m, work, toolCall(artifact.AppName, map[string]any{"op": "invoke", "id": id, "action": "check", "args": map[string]any{"taskId": "tent", "done": true}}))
				if err != nil || !strings.Contains(out, "succeeded") {
					t.Fatal(out, err)
				}
			}
			if _, err = s.db.Exec("UPDATE work SET status='done',instruction=? WHERE id=?", sample.title, work.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	port := os.Getenv("DROPBY_APP_SHOWCASE_PORT")
	if port == "" {
		port = "18227"
	}
	t.Fatal(http.ListenAndServe("127.0.0.1:"+port, NewHandler(engine)))
}
