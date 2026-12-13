package dropby

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeSkill(t *testing.T, dir, content string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "SKILL.md")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSkillCatalogHTTP(t *testing.T) {
	s, c, m := fixture(t)
	box := NewEngine(s, nil, testConfig())
	defer box.Tools.Close()
	api := NewHandler(box)
	request := func(method, path string, body any, want int) string {
		t.Helper()
		r := httptest.NewRequest(method, "http://localhost/api/"+path, strings.NewReader(asJSON(body)))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		api.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s %d %s", method, path, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	// 新增的包未被复制。修改正文和描述后立即回读，目录只展示检索信息。
	dir := t.TempDir()
	path := writeSkill(t, dir, "---\r\nname: story\r\ndescription: 续写\r\n---\r\n不要展示的原文")
	request("POST", "skills", map[string]string{"path": path}, 200)
	request("POST", "skills", map[string]string{"path": dir}, 400)
	writeSkill(t, dir, "---\nname: story\ndescription: |\n  写小说\ndependencies: [save_artifact]\naliases: [storytelling]\n---\n不要展示的原文")
	request("PATCH", "skills/story", map[string]bool{"enabled": false}, 200)
	if _, err := s.db.Exec("UPDATE conversations SET research_paused=1 WHERE id=?", c.ID); err != nil {
		t.Fatal(err)
	}
	raw := request("GET", "capabilities?conversation_id="+c.ID, nil, 200)
	var list struct{ Items []capability }
	if err := json.Unmarshal([]byte(raw), &list); err != nil || strings.Contains(raw, "不要展示的原文") {
		t.Fatal(err, raw)
	}
	byID := map[string]capability{}
	for _, item := range list.Items {
		byID[item.ID] = item
	}
	item := byID["skill:story"]
	if item.Enabled || !item.Managed || !strings.Contains(item.Description, "写小说") || !slices.Equal(item.Dependencies, []string{"save_artifact"}) {
		t.Fatal(item)
	}
	if byID["tool:search"].Members == nil || len(byID["tool:search"].Members) != 0 || !slices.Equal(byID["tool:send_message"].Members, []string{m.ID}) {
		t.Fatal(raw)
	}
	request("PATCH", "skills/story", map[string]bool{"enabled": true}, 200)
	idx, err := s.skillIndex()
	if err != nil || !idx.entries["story"].available() {
		t.Fatal(idx, err)
	}
	request("DELETE", "skills/story", nil, 200)
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(request("GET", "capabilities", nil, 200), "skill:story") {
		t.Fatal("已移除的技能仍在目录")
	}
}

func TestAutomaticSkillsRetainSettings(t *testing.T) {
	dir := t.TempDir()
	open := func() *Store {
		s, err := OpenStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	const spec = "---\nname: 作品\ndescription: 编写作品\n---\n原文"
	writeSkill(t, filepath.Join(dir, "skills", "bad"), "not yaml")
	writeSkill(t, filepath.Join(dir, "skills", "first"), spec)
	s := open()
	idx, err := s.skillIndex()
	if err != nil || !idx.entries["作品"].available() || len(idx.issues) != 1 {
		t.Fatal(idx, err)
	}
	if err := s.changeSkill("作品", new(bool)); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open()
	defer s.Close()
	idx, err = s.skillIndex()
	if err != nil || idx.entries["作品"].enabled {
		t.Fatal(idx, err)
	}
	// 重名时不靠文件枚举顺序任选其一，也不能删除自动目录里的源文件。
	writeSkill(t, filepath.Join(dir, "skills", "second"), spec)
	idx, err = s.skillIndex()
	if err != nil || !strings.Contains(idx.entries["作品"].issue, "重名") || s.changeSkill("作品", nil) == nil {
		t.Fatal(idx, err)
	}
}
