package dropby

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"drop_by/internal/dropby/tools/workspace"
)

func TestWorkspaceAvailability(t *testing.T) {
	s, c, m := fixture(t)
	box := newToolbox(s, nil, testConfig(), NewHub(), nil)
	if _, ok := box.lookup(m, c, Work{}, "run_command"); ok {
		t.Fatal("未配置时提供了命令")
	}
	box.Config.Capabilities.Workspace.Enabled = true
	if tool, ok := box.lookup(m, c, Work{}, "run_command"); !ok || tool.replay != noReplay {
		t.Fatal("命令不能盲目重放")
	}
	c.ResearchPaused = true
	if _, ok := box.lookup(m, c, Work{}, "run_command"); ok {
		t.Fatal("暂停后仍能执行")
	}
}

// 显式启用时，在真实 Docker 验证持久层、调用身份、标准流和进程终止。
func TestWorkspaceDocker(t *testing.T) {
	if os.Getenv("DROPBY_TEST_DOCKER") == "" {
		t.Skip("需要本机 Docker")
	}
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "research")
	cfg := testConfig()
	cfg.Capabilities.Workspace.Enabled = true
	box := newToolbox(s, nil, cfg, NewHub(), nil)
	u := toolUse{box: box, work: w, member: m}
	env, err := u.container()
	if err != nil {
		t.Fatal(err)
	}
	defer env.Remove(context.Background())
	call := toolCall("run_command", map[string]any{"command": `cat >> file; printf %s "$TEST_VALUE" >/tmp/installed; python3 -c 'print("中文")'; node -p '13*4'; echo diagnostic >&2`, "env": map[string]string{"TEST_VALUE": "installed-value"}, "stdin": "once"})
	for range 2 {
		raw, err := box.Execute(t.Context(), c, m, w, call)
		if err != nil || !strings.Contains(raw, "中文") || !strings.Contains(raw, "diagnostic") || !strings.Contains(raw, "52") {
			t.Fatal(raw, err)
		}
	}
	// 模型中断后工作标记为 failed，用户恢复同一项工作仍可读到文件和安装层。
	if _, err := s.db.Exec("UPDATE work SET status='failed' WHERE id=?", w.ID); err != nil {
		t.Fatal(err)
	}
	box.finishWork(w.ID)
	requestChat(t, NewHandler(NewEngine(s, nil, cfg)), "POST", "/api/work/"+w.ID+"/resume", "{}", 200)
	// 模拟上下文恢复。容器能读取前一次创建的文件并保留失败的完整输出。
	box = newToolbox(s, nil, cfg, NewHub(), nil)
	raw, err := box.Execute(t.Context(), c, m, w, toolCall("run_command", map[string]string{"cwd": "/tmp", "command": "cat installed /work/file; exit 7"}))
	if err != nil || !strings.Contains(raw, "installed-valueonce") || strings.Contains(raw, "onceonce") || !strings.Contains(raw, `"exit_code":7`) {
		t.Fatal(raw, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := box.Execute(ctx, c, m, w, toolCall("run_command", map[string]string{"command": "touch started; sleep 30; touch late"}))
		done <- err
	}()
	deadline := time.After(15 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(env.Dir, "started")); err == nil {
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
	raw, err = box.Execute(t.Context(), c, m, w, toolCall("run_command", map[string]string{"command": "test ! -f late && echo resumed"}))
	if err != nil || !strings.Contains(raw, "resumed") {
		t.Fatal(raw, err)
	}
	if _, err = s.db.Exec("UPDATE work SET status='done' WHERE id=?", w.ID); err != nil {
		t.Fatal(err)
	}
	box.finishWork(w.ID)
	if _, err = os.Stat(env.Dir); !os.IsNotExist(err) {
		t.Fatal("工作已结束但目录仍存在", err)
	}
}

// 留下真实运行的容器，模拟应用被强制退出、没有机会执行 defer。
// 恢复时保留文件及安装层，但不能让上次的进程继续占用工作区。
func TestWorkspaceOrphanRecovery(t *testing.T) {
	if os.Getenv("DROPBY_TEST_DOCKER") == "" {
		t.Skip("需要本机 Docker")
	}
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "research")
	cfg := testConfig()
	cfg.Capabilities.Workspace.Enabled = true
	u := toolUse{box: newToolbox(s, nil, cfg, NewHub(), nil), work: w, member: m}
	container, err := u.container()
	if err != nil {
		t.Fatal(err)
	}
	defer container.Remove(context.Background())
	if _, err = container.Run(t.Context(), workspace.Args{Command: "echo ready >/tmp/before"}, 0); err != nil {
		t.Fatal(err)
	}
	if err = exec.Command("docker", "start", container.Name).Run(); err != nil {
		t.Fatal(err)
	}
	run := ToolRun{WorkID: w.ID, MemberID: m.ID, ConversationID: c.ID, Name: "run_command", Status: "running", Arguments: json.RawMessage("{}"), CreatedAt: now(), CallID: "abandoned"}
	if _, err = s.beginToolRun(&run); err != nil {
		t.Fatal(err)
	}
	if err = s.recoverWorkspace(); err != nil {
		t.Fatal(err)
	}
	data, err := exec.Command("docker", "inspect", "--format", "{{.State.Running}}", container.Name).Output()
	if err != nil || strings.TrimSpace(string(data)) != "false" {
		t.Fatal(string(data), err)
	}
	if err = s.recordedToolRun(&run); err != nil || run.Status != "unconfirmed" {
		t.Fatal(run.Status, err)
	}
	out, err := container.Run(t.Context(), workspace.Args{Command: "cat /tmp/before"}, 0)
	if err != nil || out["stdout"] != "ready\n" {
		t.Fatal(out, err)
	}
	// 暂停中的工作没有在跑的协程，停止后由下次启动补收曾使用的容器。
	for _, state := range []string{"paused", "stopped"} {
		if _, err := s.db.Exec("UPDATE work SET status=? WHERE id=?", state, w.ID); err != nil {
			t.Fatal(err)
		}
		if err := s.recoverWorkspace(); err != nil {
			t.Fatal(err)
		}
		_, statErr := os.Stat(container.Dir)
		inspectErr := exec.Command("docker", "container", "inspect", container.Name).Run()
		if state == "paused" && (statErr != nil || inspectErr != nil) ||
			state == "stopped" && (!os.IsNotExist(statErr) || inspectErr == nil) {
			t.Fatal(state, statErr, inspectErr)
		}
	}
}
