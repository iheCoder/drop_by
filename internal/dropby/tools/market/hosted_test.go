package market_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"drop_by/internal/dropby/tools/discovery"
	"drop_by/internal/dropby/tools/market"
)

// 只替换 HTTP 往返，检索、来源识别、下载和技能回读均走实际入口。
type hostedFiles map[string]string

func (files hostedFiles) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	body, ok := files[r.URL.String()]
	if !ok || r.Method != http.MethodGet {
		return nil, fmt.Errorf("未预期的请求 %s %s", r.Method, r.URL)
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestHostedSkill(t *testing.T) {
	const base = "https://skills.example.org/.well-known/skills/"
	const index = base + "index.json"
	const asset = base + "sample/references/a%20%231.bin"
	files := hostedFiles{
		"https://skills.sh/api/search?limit=11&q=sample": `{"skills":[{"source":"skills.example.org","skillId":"sample","description":"在线说明"}]}`,
		index:                    `{"skills":[{"name":"other","files":["SKILL.md"]},{"name":"sample","files":["SKILL.md","references/a #1.bin"]}]}`,
		base + "sample/SKILL.md": "---\nname: sample\ndescription: 包内说明\n---\n" + strings.Repeat("正文", 24000) + "尾部",
		asset:                    "\x00\xff\x01",
	}
	old := http.DefaultClient
	http.DefaultClient = &http.Client{Transport: files}
	t.Cleanup(func() { http.DefaultClient = old })
	result, err := (market.Config{}).Search(t.Context(), market.Query{Source: "skills.sh", Query: "sample"})
	if err != nil || len(result.Items) != 1 {
		t.Fatal(result, err)
	}
	item := result.Items[0]
	if item.URL != "https://skills.sh/site/skills.example.org/sample" || item.Description != "在线说明" || item.ID != "skills.example.org/sample" {
		t.Fatal(item)
	}
	a := discovery.InstallArgs{Source: item.Source, ID: item.ID}
	dir := filepath.Join(t.TempDir(), "pkg")
	version, err := a.Download(t.Context(), dir)
	if err != nil || !strings.HasPrefix(version, "sha256:") {
		t.Fatal(version, err)
	}
	skill, err := discovery.Inspect(dir)
	if err != nil || skill.Description != "包内说明" {
		t.Fatal(skill, err)
	}
	got, err := skill.Read(discovery.LoadArgs{})
	if err != nil || got["content"] != files[base+"sample/SKILL.md"] {
		t.Fatal("技能正文不完整", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "references", "a #1.bin"))
	if err != nil || string(raw) != files[asset] {
		t.Fatal(raw, err)
	}

	// 官网清单重新排序不改变版本，但参考文件只改最后一个字节也要可识别。
	files[index] = `{"skills":[{"name":"sample","files":["references/a #1.bin","SKILL.md"]}]}`
	if v, err := a.Download(t.Context(), t.TempDir()); err != nil || v != version {
		t.Fatal(v, err)
	}
	files[asset] = "\x00\xff\x02"
	if v, err := a.Download(t.Context(), t.TempDir()); err != nil || v == version {
		t.Fatal(v, err)
	}

	for _, file := range []string{"../escape", "/absolute", "a/../escape", "."} {
		files[index] = fmt.Sprintf(`{"skills":[{"name":"sample","files":["SKILL.md",%q]}]}`, file)
		if _, err := a.Download(t.Context(), t.TempDir()); err == nil || !strings.Contains(err.Error(), "路径无效") {
			t.Fatal(file, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := a.Download(ctx, t.TempDir()); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestHostedID(t *testing.T) {
	for _, id := range []string{"owner/repo", "owner/repo/slug", "user@site.com/a", "site.com/..", "site.com/", "site.com:80/a", ".example/slug"} {
		if market.HostedID(id) {
			t.Fatalf("%q 不应向官网发请求", id)
		}
	}
	if market.SkillURL("owner/repo") != "" || market.SkillURL("owner/repo/slug") != "https://skills.sh/owner/repo/slug" {
		t.Fatal("未正确识别 GitHub 来源")
	}
}

// 真实下载到独立临时目录，只读回技能和参考文件，不执行任何安装包内容。
func TestLiveHostedSkill(t *testing.T) {
	if os.Getenv("DROPBY_TEST_LIVE_SKILL") == "" {
		t.Skip("需访问飞书公开技能目录")
	}
	dir := t.TempDir()
	a := discovery.InstallArgs{Source: "skills.sh", ID: "open.feishu.cn/lark-event"}
	version, err := a.Download(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	skill, err := discovery.Inspect(dir)
	if err != nil || skill.Name != "lark-event" {
		t.Fatal(skill, err)
	}
	refs, err := os.ReadDir(filepath.Join(dir, "references"))
	if err != nil || len(refs) == 0 {
		t.Fatal(refs, err)
	}
	got, err := skill.Read(discovery.LoadArgs{File: "references/" + refs[0].Name()})
	if err != nil || got["content"] == "" {
		t.Fatal("未读回参考文件", err)
	}
	t.Logf("%s %s 参考文件 %d 份，首份 %s，共 %v 字符", skill.Name, version, len(refs), refs[0].Name(), got["next_offset"])
}
