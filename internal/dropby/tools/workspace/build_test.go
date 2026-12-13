package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// 使用本机沙盒执行安装和验证，检查不同阶段的状态、输出和可见目录。
func TestBuildStages(t *testing.T) {
	parent := testSandbox(t)
	for i, tc := range []struct{ setup, verify, failure string }{
		{"echo ok > marker", "cat marker", ""},
		{"echo ok > marker", "", ""},
		{"printf partial; printf diagnostic >&2; exit 13", "touch should-not-run", "setup"},
		{"echo ok > marker", "printf partial; printf diagnostic >&2; exit 13", "verify"},
	} {
		dir := filepath.Join(parent.Tools, "pkg"+strconv.Itoa(i))
		pkg, err := InstallDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		out, err := pkg.Build(t.Context(), `test -z "$PERSONAL_DIR" && test "$PWD" = "$PACKAGE_DIR" || exit 10; `+tc.setup, tc.verify, 0)
		if tc.failure != "" {
			failed := out[tc.failure].(map[string]any)
			if err == nil || failed["exit_code"] != 13 || failed["stdout"] != "partial" || failed["stderr"] != "diagnostic" || tc.failure == "setup" && out["verify"] != nil {
				t.Fatal(err, out)
			}
		} else if err != nil || tc.verify == "" && out["verify"] != nil || tc.verify != "" && !strings.Contains(out["verify"].(map[string]any)["stdout"].(string), "ok") {
			t.Fatal(err, out)
		}
	}
}

func TestBuildCancel(t *testing.T) {
	parent := testSandbox(t)
	pkg, err := InstallDir(filepath.Join(parent.Tools, "cancel"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := pkg.Build(ctx, "touch started; sleep 60", "touch verified", 0); done <- err }()
	deadline := time.After(5 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(pkg.Work, "started")); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatal(err)
		case <-deadline:
			t.Fatal("未启动安装")
		case <-time.After(20 * time.Millisecond):
		}
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(pkg.Work, "verified")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}
