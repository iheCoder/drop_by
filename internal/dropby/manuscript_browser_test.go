package dropby

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// 复现读者从聊天卡进入长文，跨段替换后保存的全过程。使用真实事件流、临时库和静态资源，
// 不启动后台引擎。只有卡片节点始终不变、且已显示新版本，才能排除更新期间短暂闪回。
func TestManuscriptBrowser(t *testing.T) {
	s, c, m := fixture(t)
	engine := NewEngine(s, nil, testConfig())
	box := Toolbox{Store: s, Hub: engine.Hub, Config: testConfig()}
	w := addWork(t, s, c, m, "research")
	const passage = "她把**旧信**放回[抽屉](https://example.org/抽屉)。"
	content := "# 手稿\r\n\r\n首段\r\n\r\n第二段\r\n\r\n🍊" + passage + "\r\n\n" + passage + "\r\n\r\n末段\r\n\r\n" + strings.Repeat("长文滚动测试。\r\n\r\n", 60)
	result, err := box.Execute(t.Context(), c, m, w, toolCall("save_artifact", map[string]any{"title": "手稿", "content": content}))
	if err != nil {
		t.Fatal(err)
	}
	var saved struct {
		ID string `json:"tool_run_id"`
	}
	if err = json.Unmarshal([]byte(result), &saved); err != nil {
		t.Fatal(err)
	}
	if err = s.Publish(Message{ID: newID("msg"), ConversationID: c.ID, AuthorID: m.ID, Body: "手稿", Evidence: []string{saved.ID}, CreatedAt: now()}, c.Revision); err != nil {
		t.Fatal(err)
	}

	runReaderBrowser(t, engine, "testdata/manuscript-check.js")
	// 标题和未编辑部分的 CRLF 仍须逐字一致。
	list, err := s.Artifacts(c.ID)
	if err != nil || len(list) != 1 || list[0].Content != strings.Replace(content, "首段\r\n\r\n第二段", "合并", 1) {
		t.Fatalf("跨段修改未正确保存: %v", err)
	}

	// 浏览器在第 2 版选中重复的第二句。使用实际交付的范围重新读取，再按原文和出现次序
	// 做一次局部修改，确认角色不需要重写全文，也不会把第一处同名句子改掉。
	msgs, err := s.Messages(c.ID, 0, 10)
	if err != nil || len(msgs) != 2 || msgs[1].ArtifactQuote == nil {
		t.Fatalf("引用未发送: %v, %v", msgs, err)
	}
	q := msgs[1].ArtifactQuote
	src := q.Source
	if q.Version != 2 || q.Text != "她把旧信放回抽屉。" || src == nil || src.OldText != passage || src.Occurrence != 2 {
		t.Fatalf("引用内容或原稿位置错误: %+v %+v", q, src)
	}
	read, err := box.Execute(t.Context(), c, m, w, toolCall("recall", map[string]any{
		"id": q.ArtifactID, "version": q.Version, "offset": src.Offset, "length": src.Length,
	}))
	var page struct{ Result struct{ Artifact Artifact } }
	if err != nil || json.Unmarshal([]byte(read), &page) != nil || page.Result.Artifact.Content != passage {
		t.Fatalf("未读到引用原稿: %s %v", read, err)
	}
	updated, err := box.Execute(t.Context(), c, m, w, toolCall("save_artifact", map[string]any{
		"id": q.ArtifactID, "base_version": q.Version, "edits": []map[string]any{
			{"old_text": src.OldText, "occurrence": src.Occurrence, "new_text": "她把信收好。"},
		},
	}))
	if err != nil {
		t.Fatal(err)
	}
	before := list[0].Content
	at := strings.LastIndex(before, passage)
	history, err := s.ArtifactVersions(q.ArtifactID)
	if err != nil || len(history) != 3 || history[0].Content != before[:at]+"她把信收好。"+before[at+len(passage):] || history[1].Content != before {
		t.Fatalf("局部修改未命中第二处: %s %v", updated, err)
	}
}

func runReaderBrowser(t *testing.T, engine *Engine, checkPath string) {
	t.Helper()
	check, err := os.ReadFile(checkPath)
	if err != nil {
		t.Fatal(err)
	}
	runReaderScript(t, engine, string(check))
}

func runReaderScript(t *testing.T, engine *Engine, check string) {
	t.Helper()
	var chrome string
	for _, name := range []string{"chromium", "chromium-browser", "google-chrome", "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"} {
		if path, err := exec.LookPath(name); err == nil {
			chrome = path
			break
		}
	}
	if chrome == "" {
		t.Skip("本机没有 Chromium 或 Chrome")
	}
	// 检查脚本仅在测试入口注入，测试结果经本地回调传回，不依赖截图或预设的保存耗时。
	index, err := webFiles.ReadFile("web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan string, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(strings.Replace(string(index), "</head>", "<script>"+check+"</script></head>", 1)))
	})
	mux.HandleFunc("POST /result", func(w http.ResponseWriter, r *http.Request) { done <- r.URL.Query().Get("error") })
	mux.Handle("/", NewHandler(engine))
	server := httptest.NewServer(mux)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, chrome, "--headless", "--disable-background-networking", "--no-first-run", "--window-size=1340,860", "--user-data-dir="+t.TempDir(), server.URL)
	// Chrome 会在关闭时写测试配置。让它先收回子进程，避免临时目录清理与落盘并发。
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 5 * time.Second
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); cmd.Wait() }()
	select {
	case msg := <-done:
		if msg != "" {
			t.Fatal(msg)
		}
	case <-ctx.Done():
		t.Fatal("浏览器没有返回检查结果")
	}
}
