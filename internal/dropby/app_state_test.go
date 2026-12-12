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
