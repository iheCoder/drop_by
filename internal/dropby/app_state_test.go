package dropby

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func saveTestApp(t *testing.T, s *Store, c Conversation, m Member, source string) string {
	t.Helper()
	box := Toolbox{Store: s, Hub: NewHub()}
	out, err := box.saveArtifact(t.Context(), c, m, Work{}, Artifact{Title: "互动作品", Content: source, Format: "html"})
	if err != nil {
		t.Fatal(err)
	}
	return out.(map[string]any)["artifact_id"].(string)
}

func readApp(t *testing.T, handler http.Handler, id, body string) appSnapshot {
	t.Helper()
	out := requestChat(t, handler, "POST", "/api/artifacts/"+id+"/app", body, 200)
	var snap appSnapshot
	if err := json.Unmarshal(out.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	return snap
}

func TestAppPersistsAcrossRestart(t *testing.T) {
	s, c, m := fixture(t)
	const source = `<script src="/assets/dropby.js"></script><input type="checkbox">`
	id := saveTestApp(t, s, c, m, source)
	h := NewHandler(NewEngine(s, nil, testConfig()))
	path := "/api/artifacts/" + id
	requestChat(t, h, "GET", "/assets/dropby.js", "", 200)
	requestChat(t, h, "GET", path+"/preview?version=1&room="+c.ID, "", 200)
	got := readApp(t, h, id, `{"op":"read"}`)
	if got.Revision != 0 || asJSON(got.Value) != "{}" || got.Actor.ID != "user" {
		t.Fatal(got)
	}
	// 重复保存默认值也不应提前建立存档。
	readApp(t, h, id, `{"op":"patch","version":1,"base":0,"changes":[{"path":[],"value":{}}]}`)
	var count int
	if err := s.db.QueryRow("SELECT (SELECT count(*) FROM app_states)+(SELECT count(*) FROM app_events)").Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}

	// 同时测试路径中含点、空键、null、数组及不会被局部更新改写的超大整数。
	readApp(t, h, id, `{"op":"patch","version":1,"base":0,"changes":[{"path":["a.b",""],"value":true},{"path":["n"],"value":null},{"path":["x"],"value":[1234567891234567891]}]}`)
	requestChat(t, h, "POST", path+"/app", `{"op":"patch","version":1,"base":1,"changes":[{"path":["n"],"remove":true},{"path":["x","y"],"value":false}]}`, 400)
	requestChat(t, h, "POST", path+"/app", `{"op":"patch","version":1,"base":1,"actor":{"id":"someone"}}`, 400)
	requestChat(t, h, "POST", path+"/app", `{"op":"read","room":"elsewhere"}`, 404)
	if v := readApp(t, h, id, `{"op":"read","path":["n"]}`); !v.Found || v.Value != nil || v.Revision != 1 {
		t.Fatal(v)
	}
	readApp(t, h, id, `{"op":"patch","version":1,"base":1,"changes":[{"path":["n"],"remove":true}]}`)
	dir := filepath.Dir(s.path)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	h = NewHandler(NewEngine(again, nil, testConfig()))
	got = readApp(t, h, id, `{"op":"read","path":["a.b",""]}`)
	if got.Value != true || got.Revision != 2 {
		t.Fatal(got)
	}
	if v := readApp(t, h, id, `{"op":"read","path":["n"]}`); v.Found {
		t.Fatal(v)
	}
	raw := requestChat(t, h, "POST", path+"/app", `{"op":"read","path":["x"]}`, 200).Body.String()
	if !strings.Contains(raw, "1234567891234567891") {
		t.Fatal(raw)
	}
	if v := readApp(t, h, id, `{"op":"read","instance":"另一局"}`); v.Revision != 0 {
		t.Fatal(v)
	}
	versions, err := again.ArtifactVersions(id)
	if err != nil || len(versions) != 1 || versions[0].Content != source {
		t.Fatal(versions, err)
	}
}

func TestAppConcurrentChangesAndReplay(t *testing.T) {
	s, c, m := fixture(t)
	id := saveTestApp(t, s, c, m, "<p>共同记录</p>")
	engine := NewEngine(s, nil, testConfig())
	h := NewHandler(engine)
	chat, stop := engine.Hub.Subscribe()
	defer stop()
	apps, closeApps := engine.Hub.subscribe(engine.Hub.apps)
	defer closeApps()
	// 两个客户端从空存档同时起步。即使先收到别人的进度，也可按自己的原始依据提交。
	first := `{"op":"patch","version":1,"base":0,"request_id":"one","changes":[{"path":["checks","a"],"value":true}]}`
	readApp(t, h, id, first)
	readApp(t, h, id, `{"op":"patch","version":1,"base":0,"changes":[{"path":["checks","b"],"value":true}]}`)
	if v := readApp(t, h, id, first); v.Revision != 1 {
		t.Fatal("未复用原回执", v)
	}
	url := "/api/artifacts/" + id + "/app"
	requestChat(t, h, "POST", url, strings.Replace(first, "true", "false", 1), 400)
	// 自动依据按提交顺序逐项提供，缺项或超出当前版本都不能跳过冲突判断。
	for _, bases := range []string{`[]`, `[2]`, `[2,-1]`, `[3,2]`} {
		requestChat(t, h, "POST", url, `{"op":"patch","version":1,"auto_bases":`+bases+`,"changes":[{"path":["x"],"value":1},{"path":["y"],"value":2}]}`, 409)
	}
	for _, path := range []string{`[]`, `["checks"]`, `["checks","a"]`, `["checks","b","one"]`} {
		requestChat(t, h, "POST", url, `{"op":"patch","version":1,"base":0,"changes":[{"path":["other"],"value":1},{"path":`+path+`,"remove":true}]}`, 409)
	}
	if v := readApp(t, h, id, `{"op":"read"}`); asJSON(v.Value) != `{"checks":{"a":true,"b":true}}` {
		t.Fatal(v)
	}
	if len(chat) != 0 || len(apps) != 2 {
		t.Fatalf("聊天通知 %d 次，应用通知 %d 次", len(chat), len(apps))
	}
	out := readApp(t, h, id, `{"op":"history","after":1}`)
	var events []appEvent
	if err := json.Unmarshal([]byte(asJSON(out.Value)), &events); err != nil || len(events) != 1 || events[0].Actor.ID != "user" || events[0].Revision != 2 || events[0].Changes[0].Path[1] != "b" {
		t.Fatal(out, err)
	}
	// 缓慢的前台连接丢失中间通知后仍能得知要全量重读。
	for i := 0; i < cap(apps); i++ {
		engine.Hub.appChanged(appKey{Room: c.ID, ID: id})
	}
	if <-apps != "{}" {
		t.Fatal("慢连接丢了最后的更新")
	}
}

// 经真实阅读器和另一张独立网页操作同一存档。服务端只靠状态事件通知两个浏览器页面。
func TestAppBrowser(t *testing.T) {
	s, c, m := fixture(t)
	engine := NewEngine(s, nil, testConfig())
	box := Toolbox{Store: s, Hub: engine.Hub, Config: testConfig()}
	w := addWork(t, s, c, m, "research")
	const source = `<!doctype html><meta name="dropby:summary" content="summary"><script src="/assets/dropby.js"></script>
	<h1>一起出发</h1><p>检查旅行准备进度</p><input type="checkbox">
	<script>
	const check=document.querySelector('input');
	dropby.state.subscribe('',state=>{check.checked=!!state.shared;check.dataset.loaded='yes'});
	check.onchange=()=>dropby.state.patch([{path:'shared',value:check.checked},{path:'summary',value:check.checked?'已整理':'未整理'}]);
	</script>`
	result, err := box.Execute(t.Context(), c, m, w, toolCall("save_artifact", map[string]any{"title": "出发清单", "format": "html", "content": source}))
	if err != nil {
		t.Fatal(err)
	}
	var saved struct {
		ID string `json:"tool_run_id"`
	}
	if err = json.Unmarshal([]byte(result), &saved); err != nil {
		t.Fatal(err)
	}
	if err = s.Publish(Message{ID: newID("msg"), ConversationID: c.ID, AuthorID: m.ID, Body: "一起打包", Evidence: []string{saved.ID}, CreatedAt: now()}, c.Revision); err != nil {
		t.Fatal(err)
	}
	runReaderBrowser(t, engine, "testdata/app-check.js")
}

// 换版、迁移和回退分别核对。旧程序不能改新存档，恢复数据时也不重新跑随机动作。
func TestAppVersionsAndSlots(t *testing.T) {
	s, c, m := fixture(t)
	engine := NewEngine(s, nil, testConfig())
	h := NewHandler(engine)
	id := saveTestApp(t, s, c, m, `<script src="/assets/dropby.js"></script>`)
	path := "/api/artifacts/" + id + "/app"
	call := func(body string) appSnapshot { return readApp(t, h, id, body) }
	call(`{"op":"patch","version":1,"base":0,"changes":[{"path":["points"],"value":8}]}`)
	call(`{"op":"create","instance":"旧格式","from":"","base":1}`)
	// 第二版自己提供迁移动作。仅加载和发现不改数据，动作才将整数改成对象。
	const next = `<script src="/assets/dropby.js"></script>
	<script type="application/dropby+javascript">
	({actions:{migrate:{run({state,args}) {
		if(args.fromVersion!==1||args.toVersion!==2) throw Error("版次不匹配")
		return {changes:[{path:["points"],value:{total:state.points}}],result:"ok"}
	}}}})</script>`
	_, err := engine.Tools.saveArtifact(t.Context(), c, m, Work{}, Artifact{ID: id, Content: next, Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	if v := call(`{"op":"read","path":["points"]}`); v.Version != 2 || v.Revision != 1 || v.Value != float64(8) {
		t.Fatal(v)
	}
	requestChat(t, h, "POST", path, `{"op":"patch","base":1,"version":1,"changes":[{"path":[],"remove":true}]}`, 409)
	if v := call(`{"op":"instances"}`); !strings.Contains(asJSON(v.Value), `"version":1`) {
		t.Fatal(v)
	}
	call(`{"op":"invoke","base":1,"version":2,"action":"migrate","args":{"fromVersion":1,"toVersion":2}}`)
	if v := call(`{"op":"read","path":["points","total"]}`); v.Revision != 2 || v.Value != float64(8) {
		t.Fatal(v)
	}
	// 复制一份旧格式，先改其他字段再迁移。另一客户端的同一迁移必须因依据落后而失败。
	old := call(`{"op":"patch","instance":"旧格式","base":1,"version":2,"changes":[{"path":["other"],"value":true}]}`)
	if old.DataVersion != 1 || old.Version != 2 {
		t.Fatal(old)
	}
	const migration = `{"op":"invoke","instance":"旧格式","base":2,"version":2,"action":"migrate","args":{"fromVersion":1,"toVersion":2}}`
	if v := call(migration); v.DataVersion != 2 {
		t.Fatal(v)
	}
	requestChat(t, h, "POST", path, migration, 409)
	// 一局从头开始，一局保留副本。创建重试和同名新请求的结果不同。
	create := `{"op":"create","instance":"周末","request_id":"new","from":"","base":2,"version":2}`
	call(create)
	call(create)
	requestChat(t, h, "POST", path, `{"op":"create","instance":"周末"}`, 400)
	call(`{"op":"create","instance":"从头开始"}`)
	if v := call(`{"op":"instances"}`); len(v.Value.([]any)) != 4 {
		t.Fatal(v)
	}
	if v := call(`{"op":"read","instance":"从头开始"}`); v.Revision != 0 || asJSON(v.Value) != "{}" {
		t.Fatal(v)
	}
	requestChat(t, h, "POST", path, `{"op":"restore","base":1,"target":0}`, 409)
	requestChat(t, h, "POST", path, `{"op":"restore","base":2,"target":23}`, 400)
	call(`{"op":"restore","base":2,"target":1}`)
	if v := call(`{"op":"read","path":["points"]}`); v.Revision != 3 || v.Value != float64(8) {
		t.Fatal(v)
	}
	if v := call(`{"op":"at","target":2,"path":["points","total"]}`); v.Value != float64(8) {
		t.Fatal(v)
	}
	if v := call(`{"op":"read","instance":"周末","path":["points","total"]}`); v.Value != float64(8) || v.Revision != 1 {
		t.Fatal(v)
	}
	// 把网页恢复到旧程序不改变当前进度，旧存档仍可恢复。
	requestChat(t, h, "POST", "/api/conversations/"+c.ID+"/artifacts/"+id, `{"base_version":2,"restore_version":1}`, 200)
	if v := call(`{"op":"read"}`); v.Version != 3 || v.Revision != 3 {
		t.Fatal(v)
	}
	call(`{"op":"restore","base":3,"target":0}`)
	if v := call(`{"op":"read"}`); v.Revision != 4 || asJSON(v.Value) != "{}" {
		t.Fatal(v)
	}
}

// 一版作品被带到另一个群时，程序可共用，两边的数据和后续未分享的改稿互不串联。
func TestAppSharedTemplate(t *testing.T) {
	s, c, m := fixture(t)
	other, err := s.CreateConversation("同一个模板", "group", []string{m.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(s, nil, testConfig())
	h := NewHandler(engine)
	w := addWork(t, s, c, m, "research")
	id := shareApp(t, engine.Tools, c, m, w, "studio", "拼贴工坊")
	msgs, err := s.Messages(c.ID, 0, 10)
	if err != nil || len(msgs) != 1 {
		t.Fatal(msgs, err)
	}
	first := msgs[0]
	first.ID, first.ConversationID = newID("msg"), other.ID
	if err = s.Publish(first, other.Revision); err != nil {
		t.Fatal(err)
	}
	readApp(t, h, id, `{"op":"patch","version":1,"base":0,"changes":[{"path":["mine"],"value":true}]}`)
	if _, err = engine.Tools.saveArtifact(t.Context(), c, m, w, Artifact{ID: id, Version: 1, Content: "<p>私下的新稿</p>"}); err != nil {
		t.Fatal(err)
	}
	request := func(op string) appSnapshot {
		return readApp(t, h, id, asJSON(map[string]any{"op": op, "room": other.ID}))
	}
	if v := request("read"); v.Revision != 0 || v.Version != 1 || asJSON(v.Value) != "{}" {
		t.Fatal(v)
	}
	if v := request("describe"); !strings.Contains(asJSON(v.Value), "palette") {
		t.Fatal(v)
	}
	readApp(t, h, id, asJSON(map[string]any{"op": "invoke", "room": other.ID, "action": "place", "version": 1, "args": map[string]any{"x": 2, "y": 5, "tile": "arc", "color": "green"}}))
	if v := readApp(t, h, id, `{"op":"read"}`); v.Version != 2 || asJSON(v.Value) != `{"mine":true}` {
		t.Fatal(v)
	}
}

// 原来勾选的物品再次勾选没有实际变化。第一次响应丢失后重试，不能覆盖中间的取消。
func TestAppNoChangeRetry(t *testing.T) {
	s, c, m := fixture(t)
	e := NewEngine(s, nil, testConfig())
	h := NewHandler(e)
	id := shareApp(t, e.Tools, c, m, addWork(t, s, c, m, "research"), "checklist", "清单")
	const body = `{"op":"invoke","version":1,"request_id":"again","action":"check","args":{"taskId":"tent","done":true}}`
	readApp(t, h, id, strings.Replace(body, "again", "first", 1))
	readApp(t, h, id, body)
	readApp(t, h, id, strings.NewReplacer("again", "undo", "true", "false").Replace(body))
	if v := readApp(t, h, id, body); v.Revision != 1 {
		t.Fatal(v)
	}
	if v := readApp(t, h, id, `{"op":"read","path":["checks","tent","user"]}`); v.Found || v.Revision != 2 {
		t.Fatal(v)
	}
}

// 同时到达的独立修改不丢失。同一条操作即使两个请求同时到达，也只能执行一次。
func TestAppConcurrentRequests(t *testing.T) {
	s, c, m := fixture(t)
	id := saveTestApp(t, s, c, m, `<script type="application/dropby+javascript">({actions:{add:{run({state}) {
	return {changes:[{path:["n"],value:(state.n||0)+1}]}
	}}}})</script>`)
	key := appKey{Room: c.ID, ID: id}
	start, done := make(chan struct{}), make(chan error, 4)
	for _, req := range []string{"x", "x", "y", "z"} {
		go func() {
			<-start
			_, err := s.appState(t.Context(), appRequest{appKey: key, Op: "invoke", Action: "add", RequestID: req}, appActor{"user", "你"}, 0, nil)
			done <- err
		}()
	}
	close(start)
	for range 4 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	snap, err := s.appState(t.Context(), appRequest{appKey: key, Op: "read"}, appActor{"user", "你"}, 0, nil)
	if err != nil || snap.Revision != 3 || asJSON(snap.Value) != `{"n":3}` {
		t.Fatal(snap, err)
	}
}

// 两个独立网页从实际预览地址加载 SDK，经过正式接口提交和回读。
// 测试页面不主动订阅全量数据，便于区分脚本真正看到的版本和服务端最新版本。
func TestAppSDKBrowser(t *testing.T) {
	s, c, m := fixture(t)
	saveTestApp(t, s, c, m, `<script src="/assets/dropby.js"></script>
	<script type="application/dropby+javascript">({actions:{ping:{run(){return {result:"ok"}}}}})</script>`)
	runReaderBrowser(t, NewEngine(s, nil, testConfig()), "testdata/app-sdk-check.js")
}

// 同一请求跨页面或服务重启后，SDK 可能重新推导出一组不同的路径进度。
// 仍需复用整批操作原回执，且不能放松对显式 base、内容或顺序的核对。
func TestAppRetryAcrossRestart(t *testing.T) {
	s, c, m := fixture(t)
	h := NewHandler(NewEngine(s, nil, testConfig()))
	id := saveTestApp(t, s, c, m, "<p>打包</p>")
	const first = `{"op":"patch","version":1,"request_id":"pack","auto_bases":[0,0],"changes":[{"path":["bag"],"value":true},{"path":["map"],"value":true}]}`
	const explicit = `{"op":"patch","version":1,"request_id":"undo","base":1,"changes":[{"path":["bag"],"remove":true}]}`
	original := readApp(t, h, id, first)
	readApp(t, h, id, explicit)
	dir := filepath.Dir(s.path)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	h = NewHandler(NewEngine(again, nil, testConfig()))
	retry := strings.Replace(first, "[0,0]", "[2,1]", 1)
	if got := readApp(t, h, id, retry); asJSON(got) != asJSON(original) {
		t.Fatal(got)
	}
	for _, changed := range []string{
		strings.Replace(explicit, `"base":1`, `"base":2`, 1),
		strings.Replace(retry, "true", "false", 1),
		strings.NewReplacer("bag", "map", "map", "bag").Replace(retry),
	} {
		requestChat(t, h, "POST", "/api/artifacts/"+id+"/app", changed, 400)
	}
	if got := readApp(t, h, id, `{"op":"read"}`); got.Revision != 2 || asJSON(got.Value) != `{"map":true}` {
		t.Fatal(got)
	}
}

// 两个存档的内容都是 {}。升级网页后复制，只有曾经写入的那份需要保留旧格式。
func TestAppCopyClearedSlot(t *testing.T) {
	s, c, m := fixture(t)
	e := NewEngine(s, nil, testConfig())
	h := NewHandler(e)
	id := saveTestApp(t, s, c, m, "<p>待办</p>")
	call := func(body string) appSnapshot { return readApp(t, h, id, body) }
	call(`{"op":"create","instance":"空白"}`)
	call(`{"op":"patch","version":1,"base":0,"changes":[{"path":["task"],"value":"出发"}]}`)
	call(`{"op":"patch","version":1,"base":1,"changes":[{"path":["task"],"remove":true}]}`)
	const next = `<script src="/assets/dropby.js"></script><script type="application/dropby+javascript">
	({actions:{migrate:{run(){return {changes:[{path:["tasks"],value:[]}]}}}}})</script>`
	if _, err := e.Tools.saveArtifact(t.Context(), c, m, Work{}, Artifact{ID: id, Version: 1, Content: next}); err != nil {
		t.Fatal(err)
	}
	call(`{"op":"create","instance":"空白副本","from":"空白","base":0}`)
	if v := call(`{"op":"history","instance":"空白副本"}`); v.Revision != 0 || v.DataVersion != 0 || len(v.Value.([]any)) != 0 {
		t.Fatal(v)
	}
	if v := call(`{"op":"create","instance":"副本","from":"","base":2}`); v.Revision != 1 || v.DataVersion != 1 {
		t.Fatal("清空后的副本丢失了原格式", v)
	}

	// 从磁盘重新打开，核对存档面板使用的列表和操作记录。副本从自己的第 1 条记录开始。
	dir := filepath.Dir(s.path)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	e = NewEngine(again, nil, testConfig())
	h = NewHandler(e)
	var slots []appSlot
	if err := json.Unmarshal([]byte(asJSON(call(`{"op":"instances"}`).Value)), &slots); err != nil {
		t.Fatal(err)
	}
	var copySlot appSlot
	for _, slot := range slots {
		if slot.Instance == "副本" {
			copySlot = slot
		}
	}
	if copySlot.Version != 2 || copySlot.Revision != 1 || copySlot.DataVersion != 1 {
		t.Fatal(slots)
	}
	log := call(`{"op":"history","instance":"副本"}`)
	events := log.Value.([]any)
	if log.DataVersion != 1 || len(events) != 1 || events[0].(map[string]any)["action"] != "复制进度" {
		t.Fatal(log)
	}

	// 只迁移副本。历史回读和恢复都应得到最初复制的空对象及其旧格式，源存档保持不变。
	call(`{"op":"invoke","instance":"副本","action":"migrate","version":2,"base":1,"args":{"fromVersion":1,"toVersion":2}}`)
	if v := call(`{"op":"read","instance":"副本"}`); v.Revision != 2 || v.DataVersion != 2 || asJSON(v.Value) != `{"tasks":[]}` {
		t.Fatal(v)
	}
	if v := call(`{"op":"at","instance":"副本","target":1}`); v.DataVersion != 1 || asJSON(v.Value) != "{}" {
		t.Fatal(v)
	}
	call(`{"op":"restore","instance":"副本","base":2,"target":1}`)
	if v := call(`{"op":"read","instance":"副本"}`); v.Revision != 3 || v.DataVersion != 1 || asJSON(v.Value) != "{}" {
		t.Fatal(v)
	}
	if v := call(`{"op":"read"}`); v.Revision != 2 || v.DataVersion != 1 || asJSON(v.Value) != "{}" {
		t.Fatal(v)
	}

	// 同一副本恢复到旧格式后，读者仍能从存档面板发起迁移。
	t.Run("browser", func(t *testing.T) {
		runReaderBrowser(t, e, "testdata/app-copy-check.js")
		if v := readApp(t, h, id, `{"op":"read","instance":"副本"}`); v.Revision != 4 || v.DataVersion != 2 || asJSON(v.Value) != `{"tasks":[]}` {
			t.Fatal(v)
		}
	})
}
