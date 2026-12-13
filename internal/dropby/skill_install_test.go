package dropby

import (
	"path/filepath"
	"strings"
	"testing"
)

// 旧配置可继续启动。只有真正导入过的包能被发现，升级不会擅自启用
// 原候选目录里的其他技能。历史绝对路径的开关与移除登记也应继续生效。
func TestSkillLibraryUpgrade(t *testing.T) {
	s, c, m := fixture(t)
	lib := t.TempDir()
	dir := filepath.Join(lib, "pkg")
	writeSkill(t, dir, "---\nname: edit\ndescription: 校对错别字\n---\n正文标记")
	cfg, err := decodeConfig(strings.NewReader("capabilities:\n  skill_library: "+asJSON(lib)+"\n  suggestions: 3\n"), func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	e := NewEngine(s, nil, cfg)
	w := addWork(t, s, c, m, "chat")
	h := NewHandler(e)
	search := func() string {
		t.Helper()
		raw, err := e.Tools.Execute(t.Context(), c, m, w, toolCall("search_capabilities", map[string]string{"kind": "skill"}))
		if err != nil || !strings.Contains(raw, `"status":"succeeded"`) {
			t.Fatal(raw, err)
		}
		return raw
	}
	if strings.Contains(search(), "skill:edit") || strings.Contains(requestChat(t, h, "GET", "/api/capabilities", "", 200).Body.String(), "skill:edit") {
		t.Fatal("旧库被当成候选或自动启用")
	}
	if tool, ok := e.Tools.lookup(m, c, w, "install_capability"); !ok || strings.Contains(asJSON(tool.definition.Function.Parameters), `"name":`) {
		t.Fatal("安装仍依赖本机库或不能从网络安装")
	}
	if raw, err := e.Tools.Execute(t.Context(), c, m, w, toolCall("install_capability", map[string]string{"kind": "skill", "name": "edit"})); err != nil || !strings.Contains(raw, `"status":"failed"`) {
		t.Fatal(raw, err)
	}
	if _, err := s.db.Exec("INSERT INTO skill_settings(name,directory,enabled) VALUES('edit',?,1)", dir); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(search(), "skill:edit") {
		t.Fatal("历史登记不可见")
	}
	if got := s.requestedSkills("/edit"); len(got) != 1 || !strings.Contains(got[0].Content, "正文标记") {
		t.Fatal(got)
	}
	requestChat(t, h, "PATCH", "/api/skills/edit", `{"enabled":false}`, 200)
	if strings.Contains(search(), "skill:edit") {
		t.Fatal("停用后仍可见")
	}
	requestChat(t, h, "DELETE", "/api/skills/edit", "", 200)
	if strings.Contains(search(), "skill:edit") {
		t.Fatal("移除后重新出现")
	}
	requestChat(t, h, "POST", "/api/skills", asJSON(map[string]string{"path": dir}), 200)
	if !strings.Contains(search(), "skill:edit") {
		t.Fatal("原位导入失效")
	}
}
