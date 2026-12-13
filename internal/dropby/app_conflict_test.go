package dropby

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
)

// 逐条扫描是原冲突语义的对照。索引必须对所有基准版本给出相同答案，
// 包括先按较新的依据查询，再回头处理一份更早的草稿，以及已删除的路径。
func TestAppConflictPaths(t *testing.T) {
	s, c, m := fixture(t)
	id := saveTestApp(t, s, c, m, "<p>画板</p>")
	h := NewHandler(NewEngine(s, nil, testConfig()))
	paths := [][]string{{}, {"a"}, {"a", "b"}, {"a", "c"}, {"a.b"}, {"a", ""}, {"a", "", "/"}, {"other"}}
	for i, path := range paths[:len(paths)-1] {
		readApp(t, h, id, asJSON(appRequest{Op: "patch", Version: 1, Base: new(int64(i)), Changes: []appChange{{Path: path, Value: json.RawMessage(`{"n":1}`)}}}))
	}
	readApp(t, h, id, `{"op":"patch","version":1,"base":7,"changes":[{"path":["a",""],"remove":true},{"path":["a","c"],"remove":true}]}`)
	key := appKey{Room: c.ID, ID: id}
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	events, err := key.history(tx, 0)
	if err != nil {
		t.Fatal(err)
	}
	rev := int64(len(events))
	for _, base := range []int64{6, 3, 0, 1, 2, 4, 5, 7, 8} {
		for _, path := range paths {
			var want error
			for _, event := range events[base:] {
				for _, old := range event.Changes {
					n := min(len(path), len(old.Path))
					if slices.Equal(path[:n], old.Path[:n]) {
						want = errAppConflict
					}
				}
			}
			req := appRequest{appKey: key, Base: &base, Changes: []appChange{{Path: path, Remove: true}}}
			if got := s.checkAppBase(tx, req, rev); got != want {
				t.Fatalf("路径 %q 依据 %d，得到 %v，预期 %v", path, base, got, want)
			}
		}
	}
}

// 模拟 SDK 只读取一次空画布，持续添加从未见过的新图形。旧依据一直为 0，
// 最早的一格仍受保护，不能通过整体推高版本来节省历史读取。
func TestAppIndependentShapeWrites(t *testing.T) {
	s, c, m := fixture(t)
	id := saveTestApp(t, s, c, m, "<p>画布</p>")
	h := NewHandler(NewEngine(s, nil, testConfig()))
	const n = 500
	for i := range n {
		body := fmt.Sprintf(`{"op":"patch","version":1,"auto_bases":[0],"changes":[{"path":["shapes","id_%d"],"value":%d}]}`, i, i)
		if v := readApp(t, h, id, body); v.Revision != int64(i+1) {
			t.Fatal(v)
		}
	}
	// 第二笔开始需要旧依据，此后直接登记已提交的路径，不用每次重新读回历史。
	cached, ok := s.appPaths.Load(appKey{Room: c.ID, ID: id})
	if !ok {
		t.Fatal("没有重用历史路径索引")
	}
	index := cached.(*appPathIndex)
	if index.after != 0 || index.root.subtree != n {
		t.Fatal("索引没有覆盖从最早到最后一次写入的修改")
	}
	for _, key := range []string{"id_0", "id_499"} {
		body := fmt.Sprintf(`{"op":"patch","version":1,"auto_bases":[0,0],"changes":[{"path":["shapes","new"],"value":true},{"path":["shapes","%s"],"remove":true}]}`, key)
		requestChat(t, h, "POST", "/api/artifacts/"+id+"/app", body, 409)
	}
	v := readApp(t, h, id, `{"op":"read","path":["shapes"]}`)
	values := v.Value.(map[string]any)
	if v.Revision != n || len(values) != n || values["id_0"] != float64(0) || values["id_499"] != float64(499) {
		t.Fatal(v)
	}
}

// 冲突检查先遇到旧草稿，随后穿插失败写入、网页动作和整局恢复。
// 重启前后的判定必须一致，且不能把新操作误报为没有入库的那次尝试。
func TestAppConflictIndexLifecycle(t *testing.T) {
	s, c, m := fixture(t)
	id := saveTestApp(t, s, c, m, `<script type="application/dropby+javascript">({actions:{
		paint:{run(){return {changes:[{path:["board","blue"],value:true}]}}}
	}})</script>`)
	h := NewHandler(NewEngine(s, nil, testConfig()))
	call := func(body string) appSnapshot { return readApp(t, h, id, body) }
	reject := func(body string, status int) {
		t.Helper()
		requestChat(t, h, "POST", "/api/artifacts/"+id+"/app", body, status)
	}

	call(`{"op":"patch","version":1,"base":0,"changes":[{"path":["board","red"],"value":true}]}`)
	call(`{"op":"patch","version":1,"base":0,"changes":[{"path":["other"],"value":1}]}`)
	reject(`{"op":"patch","version":1,"base":2,"changes":[{"path":["draft"],"value":1},{"path":["other","bad"],"value":2}]}`, 400)
	call(`{"op":"invoke","action":"paint"}`)
	const stale = `{"op":"patch","version":1,"base":2,"changes":[{"path":["board","blue"],"remove":true}]}`
	reject(stale, 409)
	call(`{"op":"patch","version":1,"base":2,"changes":[{"path":["draft"],"value":2}]}`)
	call(`{"op":"restore","base":4,"target":1}`)
	const oldDraft = `{"op":"patch","version":1,"base":4,"changes":[{"path":["new"],"value":1}]}`
	reject(oldDraft, 409)

	// 已经清空的索引只从数据库按需重建，不能跨存档串用。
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
	reject(oldDraft, 409)
	reject(stale, 409)
	call(`{"op":"patch","version":1,"instance":"另一份","base":0,"changes":[{"path":["new"],"value":1}]}`)
	call(`{"op":"patch","version":1,"instance":"另一份","base":0,"changes":[{"path":["board","red"],"value":1}]}`)
	if got := call(`{"op":"read"}`); got.Revision != 5 || asJSON(got.Value) != `{"board":{"red":true}}` {
		t.Fatal(got)
	}
}
