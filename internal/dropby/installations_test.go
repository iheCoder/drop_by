package dropby

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestInstallFromDirectoryAndRestore(t *testing.T) {
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "research")
	cfg := testConfig()
	cfg.Capabilities.Workspace.Enabled = true
	e := NewEngine(s, nil, cfg)
	old := http.DefaultClient
	defer func() { http.DefaultClient = old }()
	var count int
	// 目录中存在两个技能，下载固定版本、复制脚本、点名、更新与恢复都应指向同一个包。
	http.DefaultClient = &http.Client{Transport: directoryTransport(func(r *http.Request) (*http.Response, error) {
		count++
		if r.URL.Host != "codeload.github.com" || !strings.HasPrefix(r.URL.Path, "/org/repo/zip/") {
			t.Fatal(r.URL)
		}
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		version := filepath.Base(r.URL.Path)
		z.SetComment(version)
		for name, data := range map[string]string{"skills/layout/SKILL.md": "---\nname: layout\ndescription: 排版\n---\n" + version, "skills/layout/scripts/run.py": "print(42)", "other/SKILL.md": "---\nname: other\ndescription: other\n---"} {
			f, _ := z.Create("repo-main/" + name)
			io.WriteString(f, data)
		}
		z.Close()
		return &http.Response{StatusCode: 200, Body: io.NopCloser(&b)}, nil
	})}
	exec := func(call ToolCall) string {
		t.Helper()
		raw, err := e.Tools.Execute(t.Context(), c, m, w, call)
		if err != nil || !strings.Contains(raw, `"status":"succeeded"`) {
			t.Fatal(raw, err)
		}
		return raw
	}
	first := toolCall("install_skill", map[string]any{"source": "skills.sh", "id": "org/repo/layout", "ref": "v1"})
	raw := exec(first)
	if exec(first) != raw || count != 1 {
		t.Fatal("重复下载")
	}
	exec(toolCall("workspace_file", map[string]string{"action": "skill", "name": "layout", "path": "包"}))
	u := toolUse{box: e.Tools, work: w, member: m}
	paths, _ := u.workspacePaths()
	dir := paths.Work
	data, err := os.ReadFile(filepath.Join(dir, "包/scripts/run.py"))
	if err != nil || string(data) != "print(42)" {
		t.Fatal(err, string(data))
	}
	h := NewHandler(e)
	requestChat(t, h, "POST", "/api/install", `{"source":"skills.sh","id":"org/repo/layout","ref":"v2","update":true}`, 200)
	if got := s.requestedSkills("/layout"); len(got) != 1 || !strings.HasSuffix(got[0].Content, "v2") {
		t.Fatal(got)
	}
	var versions struct{ Items []installation }
	json.Unmarshal(requestChat(t, h, "GET", "/api/installations", "", 200).Body.Bytes(), &versions)
	if len(versions.Items) != 2 || !versions.Items[0].Active || versions.Items[1].Active {
		t.Fatal(versions)
	}
	requestChat(t, h, "POST", "/api/install", asJSON(map[string]string{"restore": versions.Items[1].ID}), 200)
	if got := s.requestedSkills("/layout"); len(got) != 1 || !strings.HasSuffix(got[0].Content, "v1") || count != 2 {
		t.Fatal(got)
	}
	// 自建技能脱离工作区后仍存在。
	writeSkill(t, filepath.Join(dir, "mine"), "---\nname: mine\ndescription: 新方法\n---\n记住这段脚本")
	exec(toolCall("install_skill", map[string]string{"source": "workspace", "path": "mine"}))
	os.RemoveAll(dir)
	if !strings.Contains(exec(toolCall("load_skill", map[string]string{"name": "mine"})), "记住这段脚本") {
		t.Fatal("自建技能未保存")
	}

	// 提示中的候选应能直接复制到导入框。零命中也要能纠正路径。
	for _, path := range []string{"", "wrong"} {
		raw := requestChat(t, h, "POST", "/api/install", asJSON(map[string]string{"source": "github", "id": "org/repo", "path": path}), 400).Body.String()
		if strings.Contains(raw, "repo-main/") || !strings.Contains(raw, "skills/layout") || !strings.Contains(raw, "other") {
			t.Fatal(raw)
		}
	}
	requestChat(t, h, "POST", "/api/install", `{"source":"github","id":"org/repo","path":"other"}`, 200)
	if got := s.requestedSkills("/other"); len(got) != 1 || got[0].Name != "other" {
		t.Fatal(got)
	}
}

// 通过实际入口下载公开的演示文稿技能，不运行第三方安装脚本。
func TestLiveSkillPackage(t *testing.T) {
	if os.Getenv("DROPBY_TEST_LIVE_SKILL") == "" {
		t.Skip("需访问 GitHub 公开目录")
	}
	s, c, m := fixture(t)
	e := NewEngine(s, nil, testConfig())
	raw, err := e.Tools.Execute(t.Context(), c, m, addWork(t, s, c, m, "chat"), toolCall("install_skill", map[string]string{"source": "skills.sh", "id": "anthropics/skills/pptx"}))
	if err != nil || !strings.Contains(raw, `"name":"pptx"`) {
		t.Fatal(raw, err)
	}
	if got := s.requestedSkills("/pptx"); len(got) != 1 || !strings.Contains(got[0].Content, "pptxgenjs") {
		t.Fatal("未加载")
	}
	t.Log(raw)
}

// 手动放入不需要安装记录。自建版本、外部目录和手放的包从同一层直接读，
// 切换版本或移除登记时不得把旧版本重新发现，也不能影响原件。
func TestUnifiedSkillDirectory(t *testing.T) {
	s, c, m := fixture(t)
	cfg := testConfig()
	cfg.Capabilities.Workspace.Enabled = true
	e := NewEngine(s, nil, cfg)
	w := addWork(t, s, c, m, "research")
	u := toolUse{box: e.Tools, work: w, member: m}
	paths, err := u.workspacePaths()
	work := paths.Work
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(filepath.Dir(s.path), "skills")
	local := t.TempDir()
	writeSkill(t, local, "---\nname: local\ndescription: 本地链接\n---\nlinked")
	if err := s.importSkill(local); err != nil {
		t.Fatal(err)
	}
	writeSkill(t, filepath.Join(base, "manual"), "---\nname: manual\ndescription: 直接放入\n---\nmanual")
	install := func(rev string, update bool) installation {
		t.Helper()
		writeSkill(t, filepath.Join(work, "created"), "---\nname: created\ndescription: 自建\n---\n"+rev)
		raw, err := e.Tools.Execute(t.Context(), c, m, w, toolCall("install_skill", map[string]any{"source": "workspace", "path": "created", "update": update}))
		var saved struct{ Result installation }
		if err != nil || json.Unmarshal([]byte(raw), &saved) != nil || !saved.Result.Active {
			t.Fatal(raw, err)
		}
		return saved.Result
	}
	first := install("one", false)
	if err := s.changeSkill("created", new(bool)); err != nil {
		t.Fatal(err)
	}
	second := install("two", true)
	idx, err := s.skillIndex()
	if err != nil || len(idx.entries) != 3 || len(idx.issues) > 0 || idx.entries["created"].enabled || second.Enabled {
		t.Fatal(idx, second, err)
	}
	for name, suffix := range map[string]string{"local": "linked", "manual": "manual", "created": "two"} {
		entry := idx.entries[name]
		raw, err := os.ReadFile(filepath.Join(base, name, "SKILL.md"))
		if err != nil || entry.issue != "" || entry.Root != filepath.Join(base, name) || !strings.HasSuffix(string(raw), suffix) {
			t.Fatal(entry, err)
		}
	}
	if err := s.changeSkill("created", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(base, "created")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	idx, err = s.skillIndex()
	if err != nil || len(idx.entries) != 2 || len(idx.issues) != 0 {
		t.Fatal(idx, err)
	}
	h := NewHandler(e)
	requestChat(t, h, "POST", "/api/install", asJSON(map[string]string{"restore": first.ID}), 200)
	if got := s.requestedSkills("/created"); len(got) != 1 || !strings.HasSuffix(got[0].Content, "one") {
		t.Fatal(got)
	}
	// 手动替换目录后，更新失败不能覆盖新原件。
	if err := os.Remove(filepath.Join(base, "created")); err != nil {
		t.Fatal(err)
	}
	file := writeSkill(t, filepath.Join(base, "created"), "---\nname: created\ndescription: 手放\n---\nkeep")
	// 入口被替换后，不能把新文件误当成数据库中的历史版本交给成员。
	if got := s.requestedSkills("/created"); len(got) != 1 || got[0].Content != "" {
		t.Fatal(got)
	}
	requestChat(t, h, "POST", "/api/install", asJSON(map[string]string{"restore": second.ID}), 400)
	if data, err := os.ReadFile(file); err != nil || !strings.HasSuffix(string(data), "keep") {
		t.Fatal(err)
	}
}

// 成员不必在运行命令前加载技能，但能直接读的包应和 /点名、load_skill 一致。
// 停用、切换版本后再运行命令，旧链接和保留的历史文件都不能绕过当前选择。
func TestCommandSkillSelection(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("需要 macOS")
	}
	s, c, m := fixture(t)
	cfg := testConfig()
	cfg.Capabilities.Workspace.Enabled = true
	e := NewEngine(s, nil, cfg)
	w := addWork(t, s, c, m, "chat")
	run := func(name string, args any) string {
		t.Helper()
		raw, err := e.Tools.Execute(t.Context(), c, m, w, toolCall(name, args))
		if err != nil || !strings.Contains(raw, `"status":"succeeded"`) {
			t.Fatal(raw, err)
		}
		return raw
	}
	writeSkill(t, filepath.Join(s.skillsDir(), "my notes"), "---\nname: notes\ndescription: 笔记\n---\nnotes")
	if raw := run("load_skill", map[string]string{"name": "notes"}); !strings.Contains(raw, `"directory":"$SKILLS_DIR/my notes"`) {
		t.Fatal(raw)
	}
	install := func(version string) string {
		t.Helper()
		run("run_command", map[string]string{"command": `mkdir -p pkg && printf '%s\n' --- 'name: demo' 'description: 示例' --- ` + version + ` > pkg/SKILL.md`})
		raw := run("install_skill", map[string]any{"source": "workspace", "path": "pkg", "update": version != "one"})
		var saved struct{ Result installation }
		if err := json.Unmarshal([]byte(raw), &saved); err != nil || saved.Result.ID == "" {
			t.Fatal(raw, err)
		}
		return saved.Result.ID
	}
	first := install("one")
	second := install("two")
	run("run_command", map[string]string{"command": `grep -q '^two' "$SKILLS_DIR/demo/SKILL.md" && grep -q '^notes' "$SKILLS_DIR/my notes/SKILL.md" && ! cat "$SKILLS_DIR/.versions/` + first + `/SKILL.md"`})
	// 当多数技能可用时，合并读取规则也应排除停用项和旧版本。
	for _, name := range []string{"alpha", "beta", "gamma", "delta", "epsilon"} {
		writeSkill(t, filepath.Join(s.skillsDir(), name), "---\nname: "+name+"\ndescription: 测试\n---\nactive")
	}
	for _, name := range []string{"demo", "notes"} {
		if err := s.changeSkill(name, new(bool)); err != nil {
			t.Fatal(err)
		}
	}
	run("run_command", map[string]string{"command": `grep -q '^active' "$SKILLS_DIR/alpha/SKILL.md" && ! cat "$SKILLS_DIR/demo/SKILL.md" && ! cat "$SKILLS_DIR/my notes/SKILL.md"`})
	on := true
	if err := s.changeSkill("demo", &on); err != nil {
		t.Fatal(err)
	}
	run("install_skill", map[string]string{"restore": first})
	run("run_command", map[string]string{"command": `grep -q '^one' "$SKILLS_DIR/demo/SKILL.md" && ! cat "$SKILLS_DIR/.versions/` + second + `/SKILL.md"`})
}
