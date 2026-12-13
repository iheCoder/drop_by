package dropby

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

func TestSkillFolderUpload(t *testing.T) {
	s, _, _ := fixture(t)
	h := NewHandler(NewEngine(s, nil, testConfig()))
	type file struct{ path, content string }
	upload := func(query string, files []file, broken bool, want int) []byte {
		t.Helper()
		var buf bytes.Buffer
		form := multipart.NewWriter(&buf)
		for _, f := range files {
			p, err := form.CreateFormFile(url.PathEscape(f.path), filepath.Base(f.path))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(p, f.content); err != nil {
				t.Fatal(err)
			}
		}
		if !broken {
			if err := form.Close(); err != nil {
				t.Fatal(err)
			}
		}
		req := httptest.NewRequest("POST", "http://localhost/api/skills/upload"+query, &buf)
		req.Header.Set("Content-Type", form.FormDataContentType())
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("want %d, got %d: %s", want, rec.Code, rec.Body)
		}
		return rec.Body.Bytes()
	}
	// 预览和安装按 YAML 正式名称识别，文件夹名只作为来源记录。
	entry := file{"读书 + 100%/SKILL.md", "---\nname: notes\ndescription: 读书笔记\n---\n正文"}
	files := []file{entry}
	var preview map[string]string
	if err := json.Unmarshal(upload("?preview=1", files, false, 200), &preview); err != nil || preview["name"] != "notes" || preview["description"] != "读书笔记" {
		t.Fatal(err, preview)
	}
	if len(s.requestedSkills("/notes")) != 0 {
		t.Fatal("预览不应安装")
	}
	// 包含嵌套二进制文件，跨过浏览器单次枚举 100 项的边界。
	for n := 0; n < 121; n++ {
		files = append(files, file{fmt.Sprintf("读书 + 100%%/参考/%d.bin", n), string([]byte{byte(n), 255, 0})})
	}
	var installed installation
	if err := json.Unmarshal(upload("", files, false, 200), &installed); err != nil || !installed.Active || installed.Origin != "读书 + 100%" || installed.Source != "local" {
		t.Fatal(err, installed)
	}
	check := func() {
		t.Helper()
		if len(s.requestedSkills("/notes")) != 1 {
			t.Fatal("斜杠未找到技能")
		}
		for _, f := range files {
			path, err := filepath.Rel(installed.Origin, f.path)
			if err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(filepath.Join(s.skillsDir(), "notes", path))
			if err != nil || string(got) != f.content {
				t.Fatal(path, err)
			}
		}
	}
	check()
	// 不完整传输、缺少入口、混入其他目录和重复安装都不能影响当前版本。
	for _, bad := range [][]file{{files[1]}, {entry, {"读书 + 100%/../escape", "x"}}, {entry, {"other/file", "x"}}, {entry, entry}, {entry}, {{"bad/SKILL.md", "invalid"}}} {
		upload("", bad, false, 400)
	}
	upload("", files, true, 400)
	versions, err := os.ReadDir(filepath.Join(s.skillsDir(), ".versions"))
	if err != nil || len(versions) != 1 || versions[0].Name() != installed.ID {
		t.Fatal(err, versions)
	}
	check()
	requestChat(t, h, "DELETE", "/api/skills/notes", "", 200)
	if len(s.requestedSkills("/notes")) != 0 {
		t.Fatal("移除后仍然可用")
	}
	requestChat(t, h, "POST", "/api/install", asJSON(map[string]string{"restore": installed.ID}), 200)
	check()
}
