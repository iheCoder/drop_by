package workspace

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 仅替换 docker 命令，真实走容器创建、分阶段启动、停止、提交和回收路径。
// 在模拟进程内输出长文本和无法直接表示为 UTF-8 的字节，以检查完整回执。
func buildDockerLog(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	trace := filepath.Join(dir, "trace")
	t.Setenv("BUILD_TEST_TRACE", trace)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	const script = `#!/bin/sh
printf '%s\n' "$*" >> "$BUILD_TEST_TRACE"
case "$1" in
  container) echo created ;;
  exec)
    case "$6" in
      install) printf "%70000s" 'end'; printf '\377' >&2 ;;
      verify) printf checked ;;
      fail) printf partial; printf diagnostic >&2; exit 13 ;;
      wait) printf waiting; touch "$BUILD_TEST_TRACE.started"; exec sleep 60 ;;
      *) exit 15 ;;
    esac ;;
  commit) echo sha256:example ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return trace
}

func TestBuildStages(t *testing.T) {
	for _, tc := range []struct{ setup, verify, failure string }{
		{"install", "verify", ""},
		{"install", "", ""},
		{"fail", "verify", "setup"},
		{"install", "fail", "verify"},
	} {
		t.Run(tc.setup+"_"+tc.verify, func(t *testing.T) {
			trace := buildDockerLog(t)
			cfg := Config{Image: "custom:base"}
			result, err := cfg.Build(t.Context(), "dropby-env:version", tc.setup, tc.verify)
			log, readErr := os.ReadFile(trace)
			if readErr != nil {
				t.Fatal(readErr)
			}
			lines := strings.Split(strings.TrimSpace(string(log)), "\n")
			first := strings.Fields(lines[0])
			if len(first) < 3 || first[0] != "create" || first[1] != "--name" || !strings.HasPrefix(first[2], "dropby-build-") || strings.Contains(lines[0], "/work") || !strings.Contains(lines[0], "custom:base") {
				t.Fatalf("没有从指定镜像独立创建无挂载容器 %s", log)
			}
			name := first[2]
			if lines[len(lines)-1] != "rm -fv "+name || strings.Count(string(log), "create ") != 1 {
				t.Fatalf("未回收新建容器或中途切换容器 %s", log)
			}
			if tc.failure != "" {
				failed := result[tc.failure].(map[string]any)
				if err == nil || failed["exit_code"] != 13 || failed["stdout"] != "partial" || failed["stderr"] != "diagnostic" || strings.Contains(string(log), "commit ") || tc.failure == "setup" && result["verify"] != nil {
					t.Fatalf("失败阶段丢失现场或仍继续执行 %s %v", log, err)
				}
				return
			}
			if err != nil || result["image_id"] != "sha256:example" || lines[len(lines)-2] != "commit "+name+" dropby-env:version" {
				t.Fatalf("未提交已验证的容器 %s %v", log, err)
			}
			setup := result["setup"].(map[string]any)
			if setup["stdout"] != strings.Repeat(" ", 69997)+"end" || setup["stderr"].(map[string]string)["base64"] != "/w==" || setup["exit_code"] != 0 {
				t.Fatal("安装回执有裁剪或字节改变")
			}
			if tc.verify == "" {
				if _, ok := result["verify"]; ok {
					t.Error("未要求验证却生成了回执")
				}
			} else if result["verify"].(map[string]any)["stdout"] != "checked" {
				t.Error("缺少验证回执")
			}
		})
	}
}

// 取消已经启动的脚本，仍要终止容器内的进程并清理构建容器。
func TestBuildCancel(t *testing.T) {
	trace := buildDockerLog(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := (Config{}).Build(ctx, "dropby-env:cancel", "wait", "verify")
		done <- err
	}()
	deadline := time.After(5 * time.Second)
	for {
		if _, err := os.Stat(trace + ".started"); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("安装提前退出 %v", err)
		case <-deadline:
			t.Fatal("安装没有启动")
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("取消原因被覆盖 %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("取消后未停止")
	}
	log, err := os.ReadFile(trace)
	if err != nil || !strings.Contains(string(log), "kill dropby-build-") || !strings.Contains(string(log), "rm -fv dropby-build-") || strings.Contains(string(log), "commit ") {
		t.Fatalf("取消后进程或容器未清理 %s %v", log, err)
	}
}

// 显式启用时在真实 Docker 拉取 npm 包。保存镜像后销毁构建容器，
// 再启用另一个带空白 /work 的工作容器，确认可直接生成有效的 PPTX 文件。
func TestBuildDockerNPM(t *testing.T) {
	if os.Getenv("DROPBY_TEST_DOCKER_NPM") == "" {
		t.Skip("需要本机 Docker 和 npm 公网连接")
	}
	tag := "dropby-env:test-" + strings.ToLower(rand.Text())
	t.Cleanup(func() {
		if _, err := docker(context.Background(), "image", "rm", tag); err != nil {
			t.Error("清理测试镜像", tag, err)
		}
	})
	setup := `test ! -e /work && npm install --no-audit --no-fund pptxgenjs && ln -s /opt/dropby/node_modules /node_modules`
	verify := `node -e 'const Pptx = require("pptxgenjs"); console.log("pptxgenjs", new Pptx().version)'`
	result, err := (Config{}).Build(t.Context(), tag, setup, verify)
	if err != nil {
		t.Fatal(result, err)
	}
	t.Log("已生成镜像", result)
	c := Container{Name: "dropby-build-test-" + rand.Text(), Image: tag, Dir: t.TempDir()}
	t.Cleanup(func() {
		if err := c.Remove(context.Background()); err != nil {
			t.Error("清理测试工作容器", err)
		}
	})
	cmd := `node -e 'const Pptx = require("pptxgenjs"); const deck = new Pptx(); deck.addSlide().addText("Drop By"); deck.writeFile({fileName:"demo.pptx"})' && python3 -c 'import zipfile; z=zipfile.ZipFile("demo.pptx"); assert z.testzip() is None and b"Drop By" in z.read("ppt/slides/slide1.xml"); print("PPTX OK",len(z.namelist()))'`
	run, err := c.Run(t.Context(), Args{Command: cmd}, 0)
	if err != nil || !strings.Contains(run["stdout"].(string), "PPTX OK") {
		t.Fatal(run, err)
	}
	t.Log("独立工作容器使用结果", run)
}
