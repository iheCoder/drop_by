package dropby

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestMemberInstallsOnlyFromConfiguredLibrary(t *testing.T) {
	s, c, m := fixture(t)
	cfg := testConfig()
	e := NewEngine(s, nil, cfg)
	work := addWork(t, s, c, m, "chat")
	if _, ok := e.Tools.lookup(m, c, work, "install_skill"); ok {
		t.Fatal("没有安装来源时不应暴露安装工具")
	}
	lib := t.TempDir()
	dir := filepath.Join(lib, "pkg")
	writeSkill(t, dir, "---\nname: edit\ndescription: 校对错别字\n---\n正文标记")
	cfg.Capabilities.SkillLibrary = lib
	e = NewEngine(s, nil, cfg)
	run := func(call ToolCall, status string) string {
		t.Helper()
		raw, err := e.Tools.Execute(t.Context(), c, m, work, call)
		var r toolReceipt
		if err != nil || json.Unmarshal([]byte(raw), &r) != nil || r.Status != status {
			t.Fatal(raw, err)
		}
		return raw
	}
	// 发现不等于安装。任意路径和未安装内容均不可读取。
	raw := run(toolCall("search_capabilities", map[string]any{"query": "校对", "semantic": false}), "succeeded")
	if !strings.Contains(raw, `"installable":true`) || strings.Contains(raw, "正文标记") {
		t.Fatal(raw)
	}
	run(toolCall("install_skill", map[string]any{"name": dir}), "failed")
	run(toolCall("load_skill", map[string]any{"name": "edit"}), "failed")
	call := toolCall("install_skill", map[string]string{"name": "edit"})
	saved := run(call, "succeeded")
	if !strings.Contains(run(toolCall("load_skill", map[string]string{"name": "edit"}), "succeeded"), "正文标记") {
		t.Fatal("安装后仍不可读")
	}
	// 开关优先于任何后续的发现、重复安装和旧回执。
	if err := s.changeSkill("edit", new(bool)); err != nil {
		t.Fatal(err)
	}
	if got := run(call, "succeeded"); got != saved {
		t.Fatal(got)
	}
	run(toolCall("install_skill", map[string]string{"name": "edit"}), "failed")
	run(toolCall("load_skill", map[string]string{"name": "edit"}), "failed")
	if got := run(toolCall("search_capabilities", map[string]string{"kind": "skill"}), "succeeded"); strings.Contains(got, "skill:edit") {
		t.Fatal(got)
	}
}

func TestSkillSuggestionsScope(t *testing.T) {
	s, _, _ := fixture(t)
	cfg := testConfig()
	cfg.Capabilities.Suggestions = new(1)
	e := NewEngine(s, nil, cfg)
	for _, name := range []string{"story", "style"} {
		writeSkill(t, filepath.Join(filepath.Dir(s.path), "skills", name), "---\nname: "+name+"\ndescription: 小说续写\n---\n正文")
	}
	messages := []Message{{AuthorID: "user", Seq: 1, Body: "小说续写"}}
	suggest := func(seen int64) []string { return e.skillSuggestions(t.Context(), Work{Kind: "chat"}, messages, seen) }
	if len(suggest(0)) != 1 || len(suggest(1)) != 0 {
		t.Fatal("建议条数或已读范围错误")
	}
	messages[0].RequestedSkills = s.requestedSkills("/style")
	if len(suggest(0)) != 0 {
		t.Fatal("明确点名时不再自动推荐")
	}
	messages[0].RequestedSkills = nil
	e.Config.Capabilities.Suggestions = new(0)
	if len(suggest(0)) != 0 {
		t.Fatal("已关闭推荐")
	}
}
