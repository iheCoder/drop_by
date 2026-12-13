package dropby

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"path/filepath"
	"runtime"
)

// 把 npm 包装进共享工具目录，再从新工作里查找、复用，在工作目录中实际生成可编辑文件。
// 失败的升级不改变已登记版本。整个实验不需要模型密钥。
func TestReusableEnvironment(t *testing.T) {
	if os.Getenv("DROPBY_TEST_NATIVE_NPM") == "" {
		t.Skip("需要 macOS 与 npm")
	}
	s, c, m := fixture(t)
	cfg := testConfig()
	cfg.Capabilities.Workspace.Enabled = true
	e := NewEngine(s, nil, cfg)
	w := addWork(t, s, c, m, "research")
	run := func(name string, args any, status string) string {
		t.Helper()
		raw, err := e.Tools.Execute(t.Context(), c, m, w, toolCall(name, args))
		var rec toolReceipt
		if err != nil || json.Unmarshal([]byte(raw), &rec) != nil || rec.Status != status {
			t.Fatal(err, raw)
		}
		return raw
	}
	run("install_capability", map[string]string{"kind": "environment", "name": "slides", "description": "生成演示文稿", "setup": "npm install --no-audit --no-fund pptxgenjs", "verify": `node -p 'require.resolve("pptxgenjs")'`}, "succeeded")
	spec, err := s.managed(t.Context(), "environment", "slides")
	if err != nil {
		t.Fatal(err)
	}

	w = addWork(t, s, c, m, "research")
	defer func() {
		if _, err := s.db.Exec("UPDATE work SET status='done' WHERE id=?", w.ID); err != nil {
			t.Error(err)
		}
		e.Tools.finishWork(w.ID)
	}()
	if got := run("search_capabilities", map[string]any{"query": "演示文稿", "semantic": false}, "succeeded"); !strings.Contains(got, "environment:slides") {
		t.Fatal(got)
	}
	run("install_capability", map[string]any{"kind": "environment", "name": "slides", "description": "更新", "setup": "true", "verify": "exit 13", "update": true}, "failed")
	if live, err := s.managed(t.Context(), "environment", "slides"); err != nil || live.Directory != spec.Directory {
		t.Fatal(err, live)
	}
	cmd := `node -e 'const Pptx = require("pptxgenjs");const p=new Pptx();p.addSlide().addText("Solar system");p.writeFile({fileName:"planets.pptx"})'`
	run("workspace", map[string]string{"environment": "slides", "command": cmd}, "succeeded")
	run("workspace", map[string]string{"command": `python3 -c 'import zipfile; z=zipfile.ZipFile("planets.pptx");assert z.testzip() is None and b"Solar system" in z.read("ppt/slides/slide1.xml")'`}, "succeeded")
	t.Log(run("workspace", map[string]string{"action": "export", "path": "planets.pptx"}, "succeeded"))
	requestChat(t, NewHandler(e), "PATCH", "/api/managed-environments/slides", `{"enabled":false}`, 200)
	run("workspace", map[string]string{"environment": "slides", "command": "echo disabled"}, "failed")
}

// 删除旧安装目录，数据库中仍有历史记录。先验证旧版能正常回退，
// 再确认它消失之后，恢复操作不会错误地把正在用的第二版替换掉。
func TestRestoreMissingEnvironment(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("需要 macOS")
	}
	s, c, m := fixture(t)
	cfg := testConfig()
	cfg.Capabilities.Workspace.Enabled = true
	e := NewEngine(s, nil, cfg)
	w := addWork(t, s, c, m, "research")
	h := NewHandler(e)
	build := func(version string, update bool) string {
		t.Helper()
		raw, err := e.Tools.Execute(t.Context(), c, m, w, toolCall("install_capability", map[string]any{"kind": "environment",
			"name": "demo", "description": "版本回退", "setup": "echo " + version + " >revision", "update": update,
		}))
		var rec struct{ Result installation }
		if err != nil || json.Unmarshal([]byte(raw), &rec) != nil || rec.Result.ID == "" {
			t.Fatal(raw, err)
		}
		return rec.Result.ID
	}
	first := build("v1", false)
	oldDir := filepath.Join(filepath.Dir(s.path), "tools", first)
	second := build("v2", true)
	restore := func(id string, status int) {
		t.Helper()
		requestChat(t, h, "POST", "/api/install", asJSON(map[string]string{"restore": id}), status)
	}
	restore(first, 200)
	restore(second, 200)
	if err := os.RemoveAll(oldDir); err != nil {
		t.Fatal(err)
	}
	restore(first, 400)
	if live, err := s.managed(t.Context(), "environment", "demo"); err != nil || live.Directory != filepath.Join("tools", second) {
		t.Fatal(live, err)
	}
}
