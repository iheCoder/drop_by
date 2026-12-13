package dropby

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// 走正式 multipart 入口，混排文件、原图和音频。空正文也要能单独发附件。
func uploadWorkspaceFiles(t *testing.T, h http.Handler, c Conversation, data []byte) Message {
	t.Helper()
	var b, picture bytes.Buffer
	if err := png.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 10, 10))); err != nil {
		t.Fatal(err)
	}
	form := multipart.NewWriter(&b)
	if err := form.WriteField("message", `{}`); err != nil {
		t.Fatal(err)
	}
	for _, file := range []struct {
		name     string
		contents []byte
	}{
		{"开支.csv", data}, {"图.png", picture.Bytes()}, {"声音.mp3", []byte("音频原件")}, {"空白.html", nil},
	} {
		part, err := form.CreateFormFile("attachments", file.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = part.Write(file.contents); err != nil {
			t.Fatal(err)
		}
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "http://localhost/api/conversations/"+c.ID+"/messages", &b)
	req.Header.Set("Content-Type", form.FormDataContentType())
	out := httptest.NewRecorder()
	h.ServeHTTP(out, req)
	var sent Message
	if out.Code != 201 || json.Unmarshal(out.Body.Bytes(), &sent) != nil || len(sent.Images) != 1 || len(sent.Media) != 3 || sent.Media[0].Position != 0 || sent.Media[1].Position != 2 || sent.Media[2].Position != 3 {
		t.Fatal(out.Code, out.Body.String())
	}
	return sent
}

// 核对原件下载和跨块区间下载，文件名不因中文或空格被浏览器替换。
func checkWorkspaceDownload(t *testing.T, h http.Handler, path, name string, data []byte) {
	t.Helper()
	out := requestChat(t, h, "GET", path, "", 200)
	typ, params, err := mime.ParseMediaType(out.Header().Get("Content-Disposition"))
	if err != nil || typ != "attachment" || params["filename"] != name || !bytes.Equal(out.Body.Bytes(), data) || out.Header().Get("Content-Type") != "application/octet-stream" {
		t.Fatal("下载文件与原件不符", path, err)
	}
	if len(data) <= mediaBlockSize+3 {
		return
	}
	req := httptest.NewRequest("GET", "http://localhost"+path, nil)
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", mediaBlockSize-2, mediaBlockSize+2))
	out = httptest.NewRecorder()
	h.ServeHTTP(out, req)
	if out.Code != 206 || !bytes.Equal(out.Body.Bytes(), data[mediaBlockSize-2:mediaBlockSize+3]) {
		t.Fatal("跨块读取失败", path)
	}
}

// 模拟正式模型依次取原件、导出新文件、把下载链接发到聊天。只模拟生成文件那一步，
// 其余均使用网页上传、实际 HTTP 请求与回执、成员工作区、SQLite 快照和原件下载。
func TestWorkspaceFileRoundTrip(t *testing.T) {
	s, c, m := fixture(t)
	cfg := testConfig()
	cfg.DataDir = filepath.Dir(s.path)
	cfg.Capabilities.Workspace.Enabled = true
	data := bytes.Repeat([]byte("2026,家庭开支记录\r\n"), 76000)
	outData := append(bytes.Clone(data), []byte("工作区生成的末行")...)
	var calls atomic.Int32
	var msg Message
	var dir, download string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/input_tokens") {
			io.WriteString(w, `{"input_tokens":5000}`)
			return
		}
		var req discoveryRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		input := asJSON(req.Input)
		if strings.Contains(input, "家庭开支记录") || strings.Contains(input, dir) {
			t.Error("文件正文或宿主路径进入了模型窗口")
		}
		call := func(id, name string, args any) {
			fmt.Fprintf(w, `{"status":"completed","output":[{"type":"function_call","call_id":%q,"name":%q,"arguments":%q}],"usage":{"input_tokens":120,"output_tokens":14}}`, id, name, asJSON(args))
		}
		switch calls.Add(1) {
		case 1:
			if !strings.Contains(asJSON(req.Tools), "workspace") || !strings.Contains(asJSON(req.Tools), `"enum":["run","import","export"]`) || !strings.Contains(input, msg.Media[0].URL) {
				t.Error("文件传递动作或附件地址不符")
			}
			call("get", "workspace", map[string]string{"action": "import", "url": msg.Media[0].URL, "path": "输入/开支.csv"})
		case 2:
			raw, err := os.ReadFile(filepath.Join(dir, "输入", "开支.csv"))
			if err != nil || !bytes.Equal(raw, data) || !strings.Contains(input, "输入/开支.csv") {
				t.Error("导入文件有误", err)
			}
			if err = os.WriteFile(filepath.Join(dir, "汇总 结果.csv"), outData, 0600); err != nil {
				t.Error(err)
			}
			call("put", "workspace", map[string]string{"action": "export", "path": "汇总 结果.csv"})
		case 3:
			var raw string
			if err := s.db.QueryRow("SELECT json_extract(result,'$.url') FROM tool_runs WHERE member_id=? AND call_id='put' AND status='succeeded'", m.ID).Scan(&raw); err != nil || raw == "" || !strings.Contains(input, raw) {
				t.Error("导出回执缺失", err)
			}
			download = raw
			if err := os.Remove(filepath.Join(dir, "汇总 结果.csv")); err != nil {
				t.Error(err)
			}
			call("share", "send_message", map[string]any{"messages": []string{"[下载汇总](" + raw + ")"}})
		case 4:
			io.WriteString(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"{\"outcome\":\"完成\"}"}]}],"usage":{"input_tokens":150,"output_tokens":10}}`)
		default:
			t.Error("出现多余调用")
		}
	}))
	defer server.Close()
	cfg.setModelEndpoint(server.URL)
	e := NewEngine(s, &HTTPModel{Config: cfg, Store: s, Client: server.Client()}, cfg)
	defer e.Tools.Close()
	h := NewHandler(e)
	msg = uploadWorkspaceFiles(t, h, c, data)
	checkWorkspaceDownload(t, h, msg.Media[0].URL, "开支.csv", data)
	checkWorkspaceDownload(t, h, msg.Media[2].URL, "空白.html", nil)
	work := latestChatWork(t, s, c.ID)
	u := &toolUse{ctx: t.Context(), box: e.Tools, work: work, room: c, member: m}
	var err error
	paths, err := u.workspacePaths()
	dir = paths.Work
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.memberAction(t.Context(), c, m, work); err != nil || calls.Load() != 4 {
		t.Fatal(err, calls.Load())
	}
	chat, err := s.Messages(c.ID, 0, -1)
	if err != nil || len(chat) != 2 || asJSON(chat[0].Media) != asJSON(msg.Media) || chat[1].Body != "[下载汇总]("+download+")" {
		t.Fatal("聊天历史缺少附件或分享", err)
	}
	checkWorkspaceDownload(t, h, download, "汇总 结果.csv", outData)
	// 同一份原件换回旧工具名，历史聊天里的地址仍能下载。
	if _, err := s.db.Exec("UPDATE tool_runs SET name='workspace_file' WHERE call_id='put'"); err != nil {
		t.Fatal(err)
	}
	checkWorkspaceDownload(t, h, download, "汇总 结果.csv", outData)
}

func TestWorkspaceFileAccessAndReplay(t *testing.T) {
	s, c, m := fixture(t)
	cfg := testConfig()
	cfg.DataDir = filepath.Dir(s.path)
	cfg.Capabilities.Workspace.Enabled = true
	e := NewEngine(s, nil, cfg)
	defer e.Tools.Close()
	h := NewHandler(e)
	msg := uploadWorkspaceFiles(t, h, c, []byte("附件原文"))
	work := addWork(t, s, c, m, "chat")
	call := func(action, path, source string) ToolCall {
		return toolCall("workspace", map[string]string{"action": action, "path": path, "url": source})
	}
	exec := func(c Conversation, m Member, w Work, cmd ToolCall, status string) workspaceTransfer {
		t.Helper()
		raw, err := e.Tools.Execute(t.Context(), c, m, w, cmd)
		var result struct {
			Status string
			Result workspaceTransfer
		}
		if err != nil || json.Unmarshal([]byte(raw), &result) != nil || result.Status != status {
			t.Fatalf("%v %s", err, raw)
		}
		return result.Result
	}
	// 同名重试只取旧回执。覆盖工作区文件不改变已经保存的快照。
	exec(c, m, work, call("import", "原图.png", msg.Images[0].URL), "succeeded")
	exec(c, m, work, call("import", "音频", msg.Media[1].URL), "succeeded")
	save := call("export", "音频", "")
	item := exec(c, m, work, save, "succeeded")
	exec(c, m, work, call("import", "音频", msg.Media[0].URL), "succeeded")
	if again := exec(c, m, work, save, "succeeded"); again != item {
		t.Fatal("重放生成了新文件")
	}
	checkWorkspaceDownload(t, h, item.URL, "音频", []byte("音频原件"))
	exec(c, m, work, call("export", "../dropby.sqlite", ""), "failed")
	exec(c, m, work, call("import", "/etc/out", msg.Media[0].URL), "failed")
	exec(c, m, work, call("import", "out", "https://example.org/secret"), "failed")
	other := Member{ID: "other", Name: "同伴", CreatedAt: now()}
	if err := s.AddMember(other); err != nil {
		t.Fatal(err)
	}
	room, err := s.CreateConversation("一起讨论", "group", []string{m.ID, other.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	job := addWork(t, s, room, other, "chat")
	// 同伴不能凭地址读取未参加聊天的附件，作者在新聊天分享后只获得分享的文件。
	for _, source := range []string{msg.Media[0].URL, msg.Images[0].URL, item.URL} {
		exec(room, other, job, call("import", "未分享", source), "failed")
	}
	exec(c, m, work, toolCall("send_message", map[string]any{"conversation_id": room.ID, "messages": []string{"[录音](" + item.URL + ")"}}), "succeeded")
	exec(room, other, job, call("import", "分享的录音", item.URL), "succeeded")
	exec(room, other, job, call("import", "未分享", msg.Media[0].URL), "failed")
	c.ResearchPaused = true
	if _, err := e.Tools.Execute(context.Background(), c, m, work, call("export", "音频", "")); err == nil {
		t.Fatal("暂停后不应执行新操作")
	}
	if again := exec(c, m, work, save, "succeeded"); again != item {
		t.Fatal("暂停后未恢复原调用的回执")
	}
}

// 从真实的聊天上传开始，经 macOS 处理到下载。工作目录删除后仍能逐字节读取成果。
func TestWorkspaceNativeTransfer(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("需要 macOS")
	}
	s, c, m := fixture(t)
	cfg := testConfig()
	cfg.Capabilities.Workspace.Enabled = true
	e := NewEngine(s, nil, cfg)
	h := NewHandler(e)
	msg := uploadWorkspaceFiles(t, h, c, []byte("1,2,3\n"))
	c, _ = s.Conversation(c.ID)
	work := addWork(t, s, c, m, "research")
	exec := func(name string, args any) json.RawMessage {
		raw, err := e.Tools.Execute(t.Context(), c, m, work, toolCall(name, args))
		var receipt toolReceipt
		if err != nil || json.Unmarshal([]byte(raw), &receipt) != nil || receipt.Status != "succeeded" {
			t.Fatal(raw, err)
		}
		return receipt.Result
	}
	exec("workspace", map[string]string{"action": "import", "url": msg.Media[0].URL, "path": "输入.csv"})
	exec("workspace", map[string]string{"command": `python3 -c 'print(sum(map(int,open("输入.csv").read().split(","))))' > 结果.txt`})
	var saved workspaceTransfer
	if err := json.Unmarshal(exec("workspace", map[string]string{"action": "export", "path": "结果.txt"}), &saved); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("UPDATE work SET status='done' WHERE id=?", work.ID); err != nil {
		t.Fatal(err)
	}
	e.Tools.finishWork(work.ID)
	checkWorkspaceDownload(t, h, saved.URL, "结果.txt", []byte("6\n"))
}
