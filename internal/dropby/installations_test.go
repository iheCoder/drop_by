package dropby

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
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
	// 目录中存在两个技能，下载固定版本、读取脚本、点名、更新与恢复都应指向同一个包。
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
	first := toolCall("install_capability", map[string]any{"kind": "skill", "source": "skills.sh", "id": "org/repo/layout", "ref": "v1"})
	raw := exec(first)
	if exec(first) != raw || count != 1 {
		t.Fatal("重复下载")
	}
	if got := exec(toolCall("load_skill", map[string]string{"name": "layout", "file": "scripts/run.py"})); !strings.Contains(got, "print(42)") {
		t.Fatal(got)
	}
	u := toolUse{box: e.Tools, work: w, member: m}
	paths, err := u.workspacePaths()
	if err != nil {
		t.Fatal(err)
	}
	dir := paths.Work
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
	exec(toolCall("install_capability", map[string]string{"kind": "skill", "source": "workspace", "path": "mine"}))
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

// 市场 ID 和仓库目录保持不变，只有 v2 的 SKILL.md 改了正式名称。
// 安装、更新和恢复都不能借新名称绕过用户的停用选择。
func TestMarketSkillRename(t *testing.T) {
	old := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = old })
	http.DefaultClient = &http.Client{Transport: directoryTransport(func(r *http.Request) (*http.Response, error) {
		version, name := filepath.Base(r.URL.Path), "slides"
		if version == "v2" {
			name = "slides-next"
		}
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		f, err := z.Create("repo-main/skills/slides/SKILL.md")
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(f, "---\nname: "+name+"\ndescription: 幻灯片\n---\n"+version)
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(&b)}, nil
	})}
	for _, action := range []string{"install", "update", "restore"} {
		t.Run(action, func(t *testing.T) {
			s, c, m := fixture(t)
			e := NewEngine(s, nil, testConfig())
			h := NewHandler(e)
			install := func(args any) installation {
				t.Helper()
				var result installation
				if err := json.Unmarshal(requestChat(t, h, "POST", "/api/install", asJSON(args), 200).Body.Bytes(), &result); err != nil {
					t.Fatal(err)
				}
				return result
			}
			args := map[string]any{"source": "skills.sh", "id": "org/repo/slides", "ref": "v1"}
			first := install(args)
			args["ref"] = "v2"
			current := first
			if action == "restore" {
				// 主动移除后，历史版本不应阻挡安装新版。此时恢复 v1 也不能让两个版本并存。
				requestChat(t, h, "DELETE", "/api/skills/slides", "", 200)
				current = install(args)
				args = map[string]any{"restore": first.ID}
			}
			requestChat(t, h, "PATCH", "/api/skills/"+current.Name, `{"enabled":false}`, 200)
			history := func() string { return requestChat(t, h, "GET", "/api/installations", "", 200).Body.String() }
			snapshots := func() []string {
				t.Helper()
				files, err := filepath.Glob(filepath.Join(s.skillsDir(), ".versions", "*", "SKILL.md"))
				if err != nil {
					t.Fatal(err)
				}
				return files
			}
			before, files := history(), snapshots()
			var failure string
			if action == "update" {
				// 成员需要从实际工具回执看出冲突的来源和两个名称，以便自行选择其他版本。
				args["update"] = true
				toolArgs := maps.Clone(args)
				toolArgs["kind"] = "skill"
				w := addWork(t, s, c, m, "chat")
				raw, err := e.Tools.Execute(t.Context(), c, m, w, toolCall("install_capability", toolArgs))
				if err != nil || !strings.Contains(raw, `"status":"failed"`) {
					t.Fatal(raw, err)
				}
				failure = raw
			} else {
				failure = requestChat(t, h, "POST", "/api/install", asJSON(args), 400).Body.String()
			}
			if !strings.Contains(failure, "org/repo/slides") || !strings.Contains(failure, "slides-next") || !strings.Contains(failure, "登记为 "+current.Name+"，") {
				t.Fatal(failure)
			}

			// 失败不能留下新快照、切换目录或修改原登记与历史。旧版本随后仍可重新启用。
			if !slices.Equal(files, snapshots()) || history() != before {
				t.Fatal(files, snapshots(), before, history())
			}
			idx, err := s.skillIndex()
			entry := idx.entries[current.Name]
			if err != nil || len(idx.entries) != 1 || !entry.managed || entry.enabled || entry.issue != "" {
				t.Fatal(idx, err)
			}
			if action == "update" {
				args["ref"] = "v1-patch"
				if updated := install(args); updated.Enabled || !updated.Active {
					t.Fatal(updated)
				}
				requestChat(t, h, "PATCH", "/api/skills/slides", `{"enabled":true}`, 200)
				if got := s.requestedSkills("/slides"); len(got) != 1 || !strings.HasSuffix(got[0].Content, "v1-patch") {
					t.Fatal(got)
				}
			}
		})
	}
}

// 通过实际入口下载公开的演示文稿技能，不运行第三方安装脚本。
func TestLiveSkillPackage(t *testing.T) {
	if os.Getenv("DROPBY_TEST_LIVE_SKILL") == "" {
		t.Skip("需访问 GitHub 公开目录")
	}
	s, c, m := fixture(t)
	e := NewEngine(s, nil, testConfig())
	raw, err := e.Tools.Execute(t.Context(), c, m, addWork(t, s, c, m, "chat"), toolCall("install_capability", map[string]string{"kind": "skill", "source": "skills.sh", "id": "anthropics/skills/pptx"}))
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
		raw, err := e.Tools.Execute(t.Context(), c, m, w, toolCall("install_capability", map[string]any{"kind": "skill", "source": "workspace", "path": "created", "update": update}))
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
		run("workspace", map[string]string{"command": `mkdir -p pkg && printf '%s\n' --- 'name: demo' 'description: 示例' --- ` + version + ` > pkg/SKILL.md`})
		raw := run("install_capability", map[string]any{"kind": "skill", "source": "workspace", "path": "pkg", "update": version != "one"})
		var saved struct{ Result installation }
		if err := json.Unmarshal([]byte(raw), &saved); err != nil || saved.Result.ID == "" {
			t.Fatal(raw, err)
		}
		return saved.Result.ID
	}
	first := install("one")
	// 在现有命令沙盒里复制版本链接和手放的包，改副本不能改变原件。
	run("workspace", map[string]string{"command": `set -e
cp -RH "$SKILLS_DIR/demo" working
cp -RH "$SKILLS_DIR/my notes" notes
echo changed >> working/SKILL.md
grep -q '^changed' working/SKILL.md
grep -q '^notes' notes/SKILL.md
! grep -q '^changed' "$SKILLS_DIR/demo/SKILL.md"`})
	second := install("two")
	run("workspace", map[string]string{"command": `grep -q '^two' "$SKILLS_DIR/demo/SKILL.md" && grep -q '^notes' "$SKILLS_DIR/my notes/SKILL.md" && ! cat "$SKILLS_DIR/.versions/` + first + `/SKILL.md"`})
	// 当多数技能可用时，合并读取规则也应排除停用项和旧版本。
	for _, name := range []string{"alpha", "beta", "gamma", "delta", "epsilon"} {
		writeSkill(t, filepath.Join(s.skillsDir(), name), "---\nname: "+name+"\ndescription: 测试\n---\nactive")
	}
	for _, name := range []string{"demo", "notes"} {
		if err := s.changeSkill(name, new(bool)); err != nil {
			t.Fatal(err)
		}
	}
	run("workspace", map[string]string{"command": `grep -q '^active' "$SKILLS_DIR/alpha/SKILL.md" && ! cat "$SKILLS_DIR/demo/SKILL.md" && ! cat "$SKILLS_DIR/my notes/SKILL.md"`})
	on := true
	if err := s.changeSkill("demo", &on); err != nil {
		t.Fatal(err)
	}
	run("install_capability", map[string]string{"kind": "skill", "restore": first})
	run("workspace", map[string]string{"command": `grep -q '^one' "$SKILLS_DIR/demo/SKILL.md" && ! cat "$SKILLS_DIR/.versions/` + second + `/SKILL.md"`})
}

// 模拟一个包含多个技能的仓库。技能安装仍走解包、登记和切换目录的真实流程。
func mockSkillRepository(t *testing.T) {
	t.Helper()
	old := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = old })
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, name := range []string{"pptx", "pdf", "misc"} {
		f, err := z.Create("repo-main/skills/" + name + "/SKILL.md")
		if err != nil {
			t.Fatal(err)
		}
		if name == "misc" {
			name = "notes"
		}
		io.WriteString(f, "---\nname: "+name+"\ndescription: 文档\n---\n"+name)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	http.DefaultClient = &http.Client{Transport: directoryTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(b.Bytes()))}, nil
	})}
}

func TestCapabilityCenterBrowser(t *testing.T) {
	mockSkillRepository(t)
	s, _, _ := fixture(t)
	e := NewEngine(s, nil, testConfig())
	h := NewHandler(e)
	requestChat(t, h, "POST", "/api/install", `{"source":"skills.sh","id":"anthropics/skills/pptx"}`, 200)
	requestChat(t, h, "PATCH", "/api/skills/pptx", `{"enabled":false}`, 200)
	runReaderBrowser(t, e, "testdata/capabilities-check.js")

	// 浏览器应当只启用已有技能，没有给它安装第二个版本。
	var count int
	if err := s.db.QueryRow("SELECT count(*) FROM capability_installs").Scan(&count); err != nil || count != 1 || len(s.requestedSkills("/pptx")) != 1 {
		t.Fatal(count, err)
	}
}

// 只允许在原 ID 的候选里用 path 消歧，仍支持目录名和技能正式名称不同，
// 以及明确只给 GitHub 仓库的场景。
func TestSkillSourceAndPreference(t *testing.T) {
	mockSkillRepository(t)
	t.Run("wrong-path", func(t *testing.T) {
		s, c, m := fixture(t)
		e := NewEngine(s, nil, testConfig())
		w := addWork(t, s, c, m, "chat")
		args := map[string]string{"kind": "skill", "source": "skills.sh", "id": "org/repo/pptx", "path": "skills/pdf"}
		raw, err := e.Tools.Execute(t.Context(), c, m, w, toolCall("install_capability", args))
		if err != nil || !strings.Contains(raw, `"status":"failed"`) || !strings.Contains(raw, "skills/pptx") || strings.Contains(raw, "skills/misc") {
			t.Fatal(raw, err)
		}
		var count int
		if err := s.db.QueryRow("SELECT count(*) FROM capability_installs").Scan(&count); err != nil || count != 0 || len(s.requestedSkills("/pptx /pdf")) != 0 {
			t.Fatal("错误的路径留下登记", count, err)
		}
		args["path"] = "skills/pptx"
		if raw, err = e.Tools.Execute(t.Context(), c, m, w, toolCall("install_capability", args)); err != nil || !strings.Contains(raw, `"name":"pptx"`) {
			t.Fatal(raw, err)
		}
		for _, slug := range []string{"notes", "misc"} {
			s, _, _ := fixture(t)
			requestChat(t, NewHandler(NewEngine(s, nil, testConfig())), "POST", "/api/install", asJSON(map[string]string{"source": "skills.sh", "id": "org/repo/" + slug, "path": "skills/misc"}), 200)
			if len(s.requestedSkills("/notes")) != 1 {
				t.Fatal(slug)
			}
		}
	})
	t.Run("github-multiple-skills", func(t *testing.T) {
		// 普通仓库地址只标识项目，同一仓库的不同技能可以同时安装。
		s, _, _ := fixture(t)
		h := NewHandler(NewEngine(s, nil, testConfig()))
		for _, dir := range []string{"skills/pptx", "skills/pdf"} {
			requestChat(t, h, "POST", "/api/install", asJSON(map[string]string{"source": "github", "id": "org/repo", "path": dir}), 200)
		}
		if got := s.requestedSkills("/pptx /pdf"); len(got) != 2 {
			t.Fatal(got)
		}
	})
	// 实际目录在时禁止覆盖；移走后，开关只说明用户的选择，不能阻碍安装。
	for _, source := range []string{"skills.sh", "github", "local", "workspace"} {
		for _, on := range []bool{false, true} {
			t.Run(source+asJSON(on), func(t *testing.T) {
				s, c, m := fixture(t)
				cfg := testConfig()
				cfg.Capabilities.Workspace.Enabled = true
				e := NewEngine(s, nil, cfg)
				h := NewHandler(e)
				manual := filepath.Join(s.skillsDir(), "draft")
				writeSkill(t, manual, "---\nname: pptx\ndescription: 原稿\n---\n手放")
				requestChat(t, h, "PATCH", "/api/skills/pptx", asJSON(map[string]bool{"enabled": on}), 200)
				params := map[string]any{"source": "skills.sh", "id": "org/repo/pptx", "update": on}
				requestChat(t, h, "POST", "/api/install", asJSON(params), 400)
				moved := filepath.Join(filepath.Dir(s.path), "moved")
				if err := os.Rename(manual, moved); err != nil {
					t.Fatal(err)
				}
				switch source {
				case "local":
					requestChat(t, h, "POST", "/api/skills", asJSON(map[string]string{"path": moved}), 200)
				case "workspace":
					w := addWork(t, s, c, m, "chat")
					u := toolUse{box: e.Tools, member: m, work: w}
					paths, err := u.workspacePaths()
					if err != nil {
						t.Fatal(err)
					}
					writeSkill(t, filepath.Join(paths.Work, "new"), "---\nname: pptx\ndescription: 自建\n---\n")
					raw, err := e.Tools.Execute(t.Context(), c, m, w, toolCall("install_capability", map[string]string{"kind": "skill", "source": "workspace", "path": "new"}))
					if err != nil || !strings.Contains(raw, `"enabled":`+asJSON(on)) {
						t.Fatal(raw, err)
					}
				default:
					if source == "github" {
						params["source"], params["id"], params["path"] = "github", "org/repo", "skills/pptx"
					}
					raw := requestChat(t, h, "POST", "/api/install", asJSON(params), 200).Body.String()
					if !strings.Contains(raw, `"enabled":`+asJSON(on)) {
						t.Fatal(raw)
					}
				}
				idx, err := s.skillIndex()
				entry := idx.entries["pptx"]
				if err != nil || !entry.managed || entry.issue != "" || entry.available() != on {
					t.Fatal(entry, err)
				}
				requestChat(t, h, "POST", "/api/install", `{"source":"skills.sh","id":"org/repo/pptx"}`, 400)
			})
		}
	}
}
