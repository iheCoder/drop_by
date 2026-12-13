package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Sandbox 的目录由 Drop By 根据数据库、成员和工作确定。cwd 和 env 可以
// 选择命令的运行方式，但不会给进程增加任何目录权限。
type Sandbox struct {
	Work, Home, Personal, Shared, Temp string
	Skills, Tools, Package             string
	// skills 的当前可用目录，不包括停用项、冲突项和历史包。
	ReadableSkills, ExcludedSkills []string
}

// 仅把程序及其运行所需的系统文件、指定的资料目录交给子进程。
// 路径以参数传给 Seatbelt，含空格、引号的目录名不会改变规则。
// 网络允许对外请求；进程可在同一沙盒里派生子进程和传递信号。
const macPolicy = `(version 1)
(deny default)
(allow process-exec process-fork)
(allow signal (target same-sandbox))
(allow process-info* (target same-sandbox))
(allow sysctl-read mach-lookup)
(allow network-outbound network-inbound network-bind)
(allow file-read-metadata)
(allow file-read* (literal "/") (literal "/Library/Preferences/com.apple.dt.Xcode.plist"))
(allow file-read* file-map-executable
  (subpath "/System") (subpath "/usr") (subpath "/bin") (subpath "/sbin")
  (subpath "/Applications/Xcode.app") (subpath "/Library/Developer")
  (subpath "/opt/homebrew") (subpath "/private/etc") (subpath "/private/var/db/timezone") (subpath "/Library/Apple")
  (subpath "/dev"))
(allow file-write-data (literal "/dev/null"))
`

// HOME、工具搜索路径和下载缓存均从本次工作或安装目录派生，
// 不把应用进程中的密钥、用户的 Shell 配置和登录状态复制给命令。
func (s Sandbox) environment(extra map[string]string) []string {
	prefix := s.Home
	if s.Package != "" && s.Package == s.Work {
		prefix = s.Package
	}
	env := map[string]string{
		"HOME": s.Home, "TMPDIR": s.Temp, "LANG": "en_US.UTF-8",
		"WORK_DIR": s.Work, "PERSONAL_DIR": s.Personal, "SHARED_DIR": s.Shared,
		"SKILLS_DIR": s.Skills, "TOOLS_DIR": s.Tools, "PACKAGE_DIR": s.Package,
		"NPM_CONFIG_PREFIX": prefix, "PYTHONUSERBASE": prefix,
	}
	var path, node []string
	for _, root := range []string{s.Package, s.Home, s.Tools} {
		if root == "" {
			continue
		}
		path = append(path, root+"/bin", root+"/node_modules/.bin")
		node = append(node, root+"/node_modules", root+"/lib/node_modules")
	}
	env["PATH"] = strings.Join(append(path, "/opt/homebrew/bin", "/usr/local/bin", "/Library/Developer/CommandLineTools/usr/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"), ":")
	env["NODE_PATH"] = strings.Join(node, ":")
	maps.Copy(env, extra)
	var list []string
	for _, k := range slices.Sorted(maps.Keys(env)) {
		list = append(list, k+"="+env[k])
	}
	return list
}

// 文件工具和 cwd 共用这些目录。命令正文由 Shell 自己解释。
func (s Sandbox) Dirs() map[string]string {
	return map[string]string{"$WORK_DIR": s.Work, "$PERSONAL_DIR": s.Personal, "$SHARED_DIR": s.Shared, "$HOME": s.Home}
}

// 命令、安装脚本和本地 MCP 使用同一条启动路径。系统沙盒缺失或策略
// 编译失败时直接返回错误，不会退回无约束的宿主 Shell。
func (s Sandbox) Process(ctx context.Context, cwd string, env map[string]string, program string, argv ...string) (*exec.Cmd, error) {
	if runtime.GOOS != "darwin" {
		return nil, errors.New("本机命令需要 macOS 的 sandbox-exec")
	}
	for key, dir := range s.Dirs() {
		if cwd == key || strings.HasPrefix(cwd, key+"/") {
			cwd = dir + strings.TrimPrefix(cwd, key)
			break
		}
	}
	if !filepath.IsAbs(cwd) {
		cwd = filepath.Join(s.Work, cwd)
	}
	var policy strings.Builder
	policy.WriteString(macPolicy)
	var args []string
	add := func(dir, action string) {
		if dir == "" {
			return
		}
		key := fmt.Sprintf("DIR%d", len(args))
		args = append(args, "-D", key+"="+dir)
		fmt.Fprintf(&policy, "(%s (subpath (param %q)))\n", action, key)
	}
	const read = "allow file-read* file-map-executable"
	for _, dir := range []string{s.Work, s.Home, s.Personal, s.Shared, s.Temp} {
		add(dir, read+" file-write*")
	}
	// 可列出技能入口，读取正文只开放当前版本。共享工具保留 PATH 和
	// NODE_PATH 对应的公共目录，其他安装版本由 environment 显式选择。
	if s.Skills != "" {
		args = append(args, "-D", "SKILLS="+s.Skills)
		policy.WriteString("(allow file-read* (literal (param \"SKILLS\")))\n")
	}
	if s.Tools != "" {
		for _, sub := range []string{"bin", "node_modules", "lib/node_modules"} {
			add(filepath.Join(s.Tools, sub), read)
		}
	}
	add(s.Package, read)
	for _, dir := range s.ReadableSkills {
		add(dir, read)
	}
	for _, dir := range s.ExcludedSkills {
		add(dir, "deny file-read-data file-map-executable")
	}
	args = append(args, "-p", policy.String(), "--", program)
	cmd := exec.CommandContext(ctx, "/usr/bin/sandbox-exec", append(args, argv...)...)
	cmd.Dir = cwd
	cmd.Env = s.environment(env)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return stopGroup(cmd) }
	return cmd, nil
}

func stopGroup(cmd *exec.Cmd) error {
	err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	return err
}

func (s Sandbox) Run(ctx context.Context, a Args, timeout time.Duration) (map[string]any, error) {
	if a.Timeout != nil {
		if *a.Timeout < 0 || int64(*a.Timeout) > int64((1<<63-1)/time.Second) {
			return nil, errors.New("timeout_seconds 超出有效范围")
		}
		timeout = time.Duration(*a.Timeout) * time.Second
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	cmd, err := s.Process(ctx, a.Cwd, a.Env, "/bin/sh", "-c", a.Command)
	if err != nil {
		return nil, err
	}
	// Shell 退出时子进程可能还持有标准流。先结束同组进程，再读取完整结果。
	// 用匿名临时文件承接标准流，避免 Wait 因后台进程未关管道而阻塞。
	stdout, err := s.Stream()
	if err != nil {
		return nil, err
	}
	defer stdout.Close()
	stderr, err := s.Stream()
	if err != nil {
		return nil, err
	}
	defer stderr.Close()
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if a.Stdin != "" {
		stdin, err := s.Stream()
		if err != nil {
			return nil, err
		}
		defer stdin.Close()
		if _, err = stdin.WriteString(a.Stdin); err != nil {
			return nil, err
		}
		if _, err = stdin.Seek(0, 0); err != nil {
			return nil, err
		}
		cmd.Stdin = stdin
	}
	err = cmd.Run()
	if cmd.ProcessState == nil {
		return nil, err
	}
	_ = stopGroup(cmd)
	result := map[string]any{"exit_code": cmd.ProcessState.ExitCode()}
	for k, f := range map[string]*os.File{"stdout": stdout, "stderr": stderr} {
		if _, seekErr := f.Seek(0, 0); seekErr != nil {
			return result, seekErr
		}
		var buf bytes.Buffer
		if _, readErr := buf.ReadFrom(f); readErr != nil {
			return result, readErr
		}
		result[k] = output(buf.Bytes())
	}
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	if err != nil {
		return result, fmt.Errorf("命令执行失败 %w", err)
	}
	return result, nil
}

// Stream 仅在进程持有描述符时存在，不在工作区留下输入、日志或中间输出。
func (s Sandbox) Stream() (*os.File, error) {
	f, err := os.CreateTemp(s.Temp, ".stream-")
	if err != nil {
		return nil, err
	}
	if err = os.Remove(f.Name()); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
