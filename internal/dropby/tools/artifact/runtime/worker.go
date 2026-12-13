package appruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
)

const workerArg = "--dropby-artifact-js-worker"

type request struct {
	Source string
	Action string
	State  json.RawMessage `json:"state,omitempty"`
	Actor  json.RawMessage `json:"actor,omitempty"`
	Args   json.RawMessage `json:"args,omitempty"`
}

type response struct {
	Result json.RawMessage `json:"result,omitempty"`
	Error  *string         `json:"error,omitempty"`
}

// 同一个可执行文件兼作一次性运行器。不进入主程序、加载服务配置或打开数据库。
// 仅接受这个专用入口，测试二进制和正常启动的服务都不会误进工作进程。
func init() {
	if len(os.Args) != 2 || os.Args[1] != workerArg {
		return
	}
	var in request
	var out response
	err := json.NewDecoder(os.Stdin).Decode(&in)
	if err == nil {
		out.Result, err = Evaluate(context.Background(), in.Source, in.Action, in.State, in.Actor, in.Args)
	}
	if err != nil {
		message := err.Error()
		out.Error = &message
	}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(out); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

// Run 供服务调用。每次都启动新进程，只传入本次需要的 JSON；不继承服务的环境变量、
// 工作目录和数据库连接。进程边界用于隔离崩溃、在取消时终止整个解释器（含原生函数），
// 不改变操作系统用户，也不替代操作系统的资源配额。
func Run(ctx context.Context, source string, action string, state, actor, args json.RawMessage) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path, err := os.Executable()
	if err != nil {
		return nil, err
	}
	var input bytes.Buffer
	encoder := json.NewEncoder(&input)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(request{source, action, state, actor, args}); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, path, workerArg)
	cmd.Env = []string{}
	cmd.Dir = string(os.PathSeparator)
	cmd.Stdin = &input
	output, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, fmt.Errorf("网页动作进程退出异常: %w", err)
	}
	var out response
	if err := json.Unmarshal(output, &out); err != nil {
		return nil, fmt.Errorf("无法读取网页动作执行结果: %w", err)
	}
	if out.Error != nil {
		return nil, errors.New(*out.Error)
	}
	if len(out.Result) == 0 {
		return nil, errors.New("网页动作进程未返回结果")
	}
	return out.Result, nil
}
