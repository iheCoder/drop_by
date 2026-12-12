package dropby

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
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
	dir, _ := u.workspaceDir()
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
	exec(toolCall("install_skill", map[string]string{"source": "workspace", "path": "/work/mine"}))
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
