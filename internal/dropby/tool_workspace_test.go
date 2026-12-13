package dropby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

func TestWorkspaceAvailability(t *testing.T) {
	s, c, m := fixture(t)
	box := newToolbox(s, nil, testConfig(), NewHub(), nil)
	if _, ok := box.lookup(m, c, Work{}, "workspace"); ok {
		t.Fatal("未配置时提供了命令")
	}
	box.Config.Capabilities.Workspace.Enabled = true
	if tool, ok := box.lookup(m, c, Work{}, "workspace"); !ok || tool.replay != noReplay {
		t.Fatal("命令不能盲目重放")
	}
	c.ResearchPaused = true
	if _, ok := box.lookup(m, c, Work{}, "workspace"); ok {
		t.Fatal("暂停后仍能执行")
	}
}

// 真实运行命令，验证持久化文件、调用身份、标准流和进程终止。
func TestWorkspaceMac(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("需要 macOS")
	}
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "research")
	cfg := testConfig()
	cfg.Capabilities.Workspace.Enabled = true
	box := newToolbox(s, nil, cfg, NewHub(), nil)
	u := toolUse{box: box, work: w, member: m}
	env, err := u.workspacePaths()
	if err != nil {
		t.Fatal(err)
	}

	call := toolCall("workspace", map[string]any{"command": `cat >> file; printf %s "$TEST_VALUE" >"$HOME/installed"; python3 -c 'print("中文")'; echo $((13*4)); echo diagnostic >&2`, "env": map[string]string{"TEST_VALUE": "installed-value"}, "stdin": "once"})
	for range 2 {
		raw, err := box.Execute(t.Context(), c, m, w, call)
		if err != nil || !strings.Contains(raw, "中文") || !strings.Contains(raw, "diagnostic") || !strings.Contains(raw, "52") {
			t.Fatal(raw, err)
		}
	}
	// 模型中断后工作标记为 failed，用户恢复同一项工作仍可读到文件和个人目录。
	if _, err := s.db.Exec("UPDATE work SET status='failed' WHERE id=?", w.ID); err != nil {
		t.Fatal(err)
	}
	box.finishWork(w.ID)
	requestChat(t, NewHandler(NewEngine(s, nil, cfg)), "POST", "/api/work/"+w.ID+"/resume", "{}", 200)
	// 模拟上下文恢复。成员能读取前一次创建的文件并保留失败的完整输出。
	box = newToolbox(s, nil, cfg, NewHub(), nil)
	raw, err := box.Execute(t.Context(), c, m, w, toolCall("workspace", map[string]string{"cwd": "$HOME", "command": `cat installed "$WORK_DIR/file"; exit 7`}))
	if err != nil || !strings.Contains(raw, "installed-valueonce") || strings.Contains(raw, "onceonce") || !strings.Contains(raw, `"exit_code":7`) {
		t.Fatal(raw, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := box.Execute(ctx, c, m, w, toolCall("workspace", map[string]string{"command": "touch started; sleep 30; touch late"}))
		done <- err
	}()
	deadline := time.After(15 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(env.Work, "started")); err == nil {
			break
		}
		select {
		case <-deadline:
			t.Fatal("未启动")
		case <-time.After(40 * time.Millisecond):
		}
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	raw, err = box.Execute(t.Context(), c, m, w, toolCall("workspace", map[string]string{"command": "test ! -f late && echo resumed"}))
	if err != nil || !strings.Contains(raw, "resumed") {
		t.Fatal(raw, err)
	}
	if _, err = s.db.Exec("UPDATE work SET status='done' WHERE id=?", w.ID); err != nil {
		t.Fatal(err)
	}
	box.finishWork(w.ID)
	if _, err = os.Stat(env.Work); !os.IsNotExist(err) {
		t.Fatal("工作已结束但目录仍存在", err)
	}
}

// 服务在未拿到回执时意外退出。重启时保留现场，不能重新执行写操作。
func TestWorkspaceOrphanRecovery(t *testing.T) {
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "research")
	u := toolUse{box: newToolbox(s, nil, testConfig(), NewHub(), nil), work: w, member: m}
	env, err := u.workspacePaths()
	if err != nil {
		t.Fatal(err)
	}
	run := ToolRun{WorkID: w.ID, MemberID: m.ID, ConversationID: c.ID, Name: "workspace", Status: "running", Arguments: json.RawMessage("{}"), CreatedAt: now(), CallID: "abandoned"}
	if _, err = s.beginToolRun(&run); err != nil {
		t.Fatal(err)
	}
	if err = s.recoverWorkspace(); err != nil {
		t.Fatal(err)
	}
	if err = s.recordedToolRun(&run); err != nil || run.Status != "unconfirmed" {
		t.Fatal(run.Status, err)
	}
	// 暂停后再停止的工作由下一次启动补收。只清理临时目录。
	for _, state := range []string{"paused", "stopped"} {
		if _, err := s.db.Exec("UPDATE work SET status=? WHERE id=?", state, w.ID); err != nil {
			t.Fatal(err)
		}
		if err := s.recoverWorkspace(); err != nil {
			t.Fatal(err)
		}
		_, statErr := os.Stat(env.Work)
		_, personalErr := os.Stat(env.Personal)
		if state == "paused" && (statErr != nil || personalErr != nil) ||
			state == "stopped" && (!os.IsNotExist(statErr) || personalErr != nil) {
			t.Fatal(state, statErr, personalErr)
		}
	}
}

// 模拟供应商只请求一次命令，不查找、不加载、不安装任何技能。核对延迟声明、
// 真实进程回执和下一次输入，避免只测工具表中有 workspace 这个名字。
func TestStandaloneCommandOnWire(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("需要 macOS")
	}
	s, c, m := fixture(t)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/input_tokens") {
			fmt.Fprint(w, `{"input_tokens":1000}`)
			return
		}
		var req discoveryRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		switch calls.Add(1) {
		case 1:
			deferred := false
			for _, def := range req.Tools {
				if def.Name == "workspace" {
					t.Error("命令不应直接提供")
				}
				for _, child := range def.Tools {
					if child.Name == "workspace" && child.DeferLoading && strings.Contains(string(child.Parameters), "stdin") {
						deferred = true
					}
				}
			}
			if !deferred {
				t.Error("无法按需发现工作区")
			}
			args := asJSON(map[string]any{"command": `read n; printf '实算%s' "$((n * FACTOR))"`, "stdin": "21\n", "env": map[string]string{"FACTOR": "2"}, "cwd": "$PERSONAL_DIR"})
			fmt.Fprintf(w, `{"status":"completed","output":[{"type":"tool_search_call","execution":"server","arguments":{"paths":["local_workspace"]}},{"type":"tool_search_output","execution":"server","id":"workspace-loaded","tools":[{"type":"namespace","name":"local_workspace","tools":[{"type":"function","name":"workspace"}]}]},{"type":"function_call","namespace":"local_workspace","call_id":"calc","name":"workspace","arguments":%q}],"usage":{"input_tokens":300,"output_tokens":50}}`, args)
		case 2:
			if !strings.Contains(asJSON(req.Input), "实算42") {
				t.Error("未回传真实命令结果")
			}
			fmt.Fprint(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"{\"outcome\":\"验证完成\"}"}]}],"usage":{"input_tokens":200,"output_tokens":10}}`)
		default:
			t.Error("额外模型调用")
		}
	}))
	defer server.Close()
	cfg := testConfig()
	cfg.Capabilities.Workspace.Enabled = true
	cfg.setModelEndpoint(server.URL)
	e := NewEngine(s, &HTTPModel{Config: cfg, Store: s, Client: server.Client()}, cfg)
	w := addWork(t, s, c, m, "followup")
	if _, err := e.memberAction(t.Context(), c, m, w); err != nil {
		t.Fatal(err)
	}
	runs, err := s.ToolRuns(c.ID, w.ID)
	if err != nil || calls.Load() != 2 || len(runs) != 1 || runs[0].Name != "workspace" || !strings.Contains(runs[0].Result, "实算42") {
		t.Fatal(err, calls.Load(), runs)
	}
}

// 临时工作结束后同一成员能接着写项目，另一成员能读到明确共享的副本。
// 读取现成技能脚本无需复制整包，命令也不能直接打开数据库。
func TestMemberWorkspaceBoundaries(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("需要 macOS")
	}
	s, _, m := fixture(t)
	cfg := testConfig()
	cfg.Capabilities.Workspace.Enabled = true
	e := NewEngine(s, nil, cfg)
	other := Member{ID: "second", Name: "另一成员", CreatedAt: now()}
	if err := s.AddMember(other); err != nil {
		t.Fatal(err)
	}
	c, err := s.CreateConversation("协作", "group", []string{m.ID, other.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	run := func(member Member, w Work, command string) string {
		t.Helper()
		raw, err := e.Tools.Execute(t.Context(), c, member, w, toolCall("workspace", map[string]string{"command": command}))
		if err != nil || !strings.Contains(raw, `"status":"succeeded"`) {
			t.Fatal(raw, err)
		}
		return raw
	}
	w := addWork(t, s, c, m, "chat")
	src := t.TempDir()
	writeSkill(t, src, "---\nname: example\ndescription: 测试\n---\n")
	if err := os.WriteFile(filepath.Join(src, "calc.sh"), []byte("echo 42"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.importSkill(src); err != nil {
		t.Fatal(err)
	}
	run(m, w, `set -e; touch scratch; sh "$SKILLS_DIR/example/calc.sh" > "$PERSONAL_DIR/result"; cp "$PERSONAL_DIR/result" "$SHARED_DIR/copy"; echo done > "$HOME/setting"`)
	if _, err := s.db.Exec("UPDATE work SET status='done' WHERE id=?", w.ID); err != nil {
		t.Fatal(err)
	}
	e.Tools.finishWork(w.ID)
	w = addWork(t, s, c, m, "chat")
	run(m, w, `test ! -e scratch && test "$(cat "$HOME/setting")" = done && test "$(cat "$PERSONAL_DIR/result")" = 42`)
	raw, err := e.Tools.Execute(t.Context(), c, m, w, toolCall("workspace", map[string]string{"action": "export", "path": "$PERSONAL_DIR/result"}))
	var saved struct{ Result workspaceTransfer }
	if err != nil || json.Unmarshal([]byte(raw), &saved) != nil || saved.Result.URL == "" {
		t.Fatal(err, raw)
	}
	checkWorkspaceDownload(t, NewHandler(e), saved.Result.URL, "result", []byte("42\n"))
	w = addWork(t, s, c, other, "chat")
	run(other, w, `test "$(cat "$SHARED_DIR/copy")" = 42 && test ! -e "$HOME/setting" && ! cat "$SHARED_DIR/../members/member_wei/workspace/result" && ! head -c 1 "$SHARED_DIR/../dropby.sqlite"`)
}

// 即使尚未启用，用户也能从个人中心找到命令及其启用方式。
// 在已启用的聊天中按成员真实可用范围展示，开关不影响技能目录。
func TestCommandCatalog(t *testing.T) {
	s, c, m := fixture(t)
	e := NewEngine(s, nil, testConfig())
	h := NewHandler(e)
	for _, enabled := range []bool{false, true} {
		e.Tools.Config.Capabilities.Workspace.Enabled = enabled
		var list struct{ Items []capability }
		if err := json.Unmarshal(requestChat(t, h, "GET", "/api/capabilities?conversation_id="+c.ID, "", 200).Body.Bytes(), &list); err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, item := range list.Items {
			if item.ID != "tool:workspace" {
				continue
			}
			n++
			if item.Enabled != enabled || item.Kind != "tool" || enabled && (len(item.Members) != 1 || item.Members[0] != m.ID) || !enabled && len(item.Members) != 0 {
				t.Fatal(item)
			}
		}
		if n != 1 {
			t.Fatal("命令没有独立展示", n)
		}
	}
}
