package dropby

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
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
	dropby.state.subscribe('shared',value=>{check.checked=!!value;check.dataset.loaded='yes'});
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
