package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func testSandbox(t *testing.T) Sandbox {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("需要 macOS")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := Sandbox{Work: base + `/work "临时"`, Home: base + "/home", Personal: base + "/personal", Temp: base + "/tmp", Shared: base + "/shared", Tools: base + "/tools", Skills: base + "/skills"}
	for _, dir := range []string{s.Work, s.Home, s.Personal, s.Temp, s.Shared, s.Tools, s.Skills} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// 用真实的 Shell、子进程和符号链接验证读写范围，所有样本都在临时目录。
func TestNativeSandbox(t *testing.T) {
	s := testSandbox(t)
	t.Setenv("DROPBY_PRIVATE_TEST", "not-in-command")
	outside := filepath.Join(filepath.Dir(s.Work), "outside")
	if err := os.WriteFile(outside, []byte("unchanged"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(s.Work, "link")); err != nil {
		t.Fatal(err)
	}
	got, err := s.Run(t.Context(), Args{Command: `set -e
test -z "$DROPBY_PRIVATE_TEST"
test "$(uname)" = Darwin
echo x > "$SHARED_DIR/example"
echo y > "$PERSONAL_DIR/example"
echo z > "$HOME/example"
cat > input; printf "%s" "$X"; cat input
printf '\377' >&2
`, Stdin: "汉字", Env: map[string]string{"X": "hello!"}}, 0)
	if err != nil || got["stdout"] != "hello!汉字" || got["stderr"].(map[string]string)["base64"] != "/w==" {
		t.Fatal(got, err)
	}
	for _, cmd := range []string{`echo write > link`, `sh -c 'echo modified > ../outside'`, `rm ../outside`, `cat ../outside`, `echo change > "$SKILLS_DIR/other"`} {
		got, err = s.Run(t.Context(), Args{Command: cmd}, 0)
		if err == nil || got["exit_code"] == 0 || !strings.Contains(got["stderr"].(string), "Operation not permitted") {
			t.Fatal(cmd, got, err)
		}
	}
	if data, err := os.ReadFile(outside); err != nil || string(data) != "unchanged" {
		t.Fatal(err)
	}
}

func TestNativeStop(t *testing.T) {
	s := testSandbox(t)
	// 命令正常返回和超时取消均不能留下继续写入的同组子进程。
	zero := 0
	got, err := s.Run(t.Context(), Args{Command: `(sleep 0.5; touch late) & printf "%70000s" end; exit 7`, Timeout: &zero}, time.Nanosecond)
	if err == nil || got["exit_code"] != 7 || got["stdout"] != strings.Repeat(" ", 69997)+"end" {
		t.Fatal(err, got["stderr"])
	}
	got, err = s.Run(t.Context(), Args{Command: `echo started; (sleep 0.5; touch late) & wait`}, 250*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) || got["stdout"] != "started\n" {
		t.Fatal(got, err)
	}
	time.Sleep(600 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(s.Work, "late")); !os.IsNotExist(err) {
		t.Fatal("后台程序仍在运行", err)
	}
}

func TestNativeNetwork(t *testing.T) {
	if os.Getenv("DROPBY_TEST_NATIVE_NPM") == "" {
		t.Skip("需要联网与 Node.js")
	}
	s := testSandbox(t)
	got, err := s.Run(t.Context(), Args{Command: `set -e
python3 -c 'print(6*7)'
node -p '6*7'
git --version
curl -fsSL https://registry.npmjs.org/-/ping
npm --version`}, 0)
	if err != nil || !strings.Contains(got["stdout"].(string), "42\n42\n") {
		t.Fatal(got, err)
	}
	t.Log(got)
}
