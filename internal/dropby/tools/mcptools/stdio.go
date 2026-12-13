// Package mcptools 按需连接用户配置的 stdio 或 Streamable HTTP 服务。
package mcptools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"drop_by/internal/dropby/tools/workspace"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type Config struct {
	Sandbox   *workspace.Sandbox `yaml:"-"`
	RemoteURL string             `yaml:"url"`
	Headers   map[string]string  `yaml:"headers"`
	Timeout   *time.Duration     `yaml:"timeout"`
	Command   string             `yaml:"command"`
	Args      []string           `yaml:"args"`
	Env       map[string]string  `yaml:"env"`
}

// 目录查询不应因一台服务无响应而永远等不到其他结果。用户可按服务指定等待时间，
// 显式 0 表示只跟随上层取消。执行动作不套用查目录的默认时间。
func (c Config) withTimeout(ctx context.Context, fallback time.Duration) (context.Context, context.CancelFunc) {
	if c.Timeout != nil {
		fallback = *c.Timeout
	}
	if fallback > 0 {
		return context.WithTimeout(ctx, fallback)
	}
	return context.WithCancel(ctx)
}

// 每次查目录或执行动作使用独立会话。远端地址、请求头或本机命令都来自服务配置，
// 成员选择的业务参数只通过 MCP 发送。取消时本机服务即使不再读写也能结束进程。
func connect(ctx context.Context, c Config) (*mcp.ClientSession, *capture, error) {
	wire := &capture{}
	var startup *os.File
	if c.RemoteURL != "" {
		wire.base = c.remote(wire)
	} else {
		var cmd *exec.Cmd
		if c.Sandbox != nil {
			var err error
			// 启动脚本失败常只留下 EOF。把真正的错误交回给成员便于修正，
			// 不把其他服务或命令的诊断信息混进来。
			startup, err = c.Sandbox.Stream()
			if err != nil {
				return nil, wire, err
			}
			defer startup.Close()
			cmd, err = c.Sandbox.Process(ctx, "", c.Env, c.Command, c.Args...)
			if err != nil {
				return nil, wire, err
			}
			cmd.Stderr = startup
			wire.process = cmd
		} else {
			// 仅保留用户在 YAML 主动指定的原有本机启动方式。
			cmd = exec.CommandContext(ctx, c.Command, c.Args...)
			cmd.Env = os.Environ()
			for k, v := range c.Env {
				cmd.Env = append(cmd.Env, k+"="+v)
			}
		}
		// 完整保留长文本和媒体，取消 SDK 默认的单行大小限制。
		wire.base = &mcp.CommandTransport{Command: cmd, MaxLineLength: -1}
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "Drop By", Version: "1"}, nil)
	session, err := client.Connect(ctx, wire, nil)
	if err != nil && ctx.Err() != nil {
		return nil, wire, ctx.Err()
	}
	if err != nil && startup != nil {
		if _, seekErr := startup.Seek(0, 0); seekErr == nil {
			if data, _ := io.ReadAll(startup); len(data) > 0 {
				err = fmt.Errorf("%w：%s", err, strings.TrimSpace(string(data)))
			}
		}
	}
	return session, wire, err
}

// SDK 负责协商、通知、取消和会话关闭。类型化结果会丢失服务的扩展字段，
// 因此在解码前按请求 ID 留下原始 result。每个会话只按顺序处理一个调用或逐页读取。
type capture struct {
	mcp.Connection
	base    mcp.Transport
	process *exec.Cmd

	mu                    sync.Mutex
	id                    jsonrpc.ID
	method, legacyVersion string
	raw                   json.RawMessage
}

func (s *capture) Connect(ctx context.Context) (mcp.Connection, error) {
	conn, err := s.base.Connect(ctx)
	if err != nil {
		return nil, err
	}
	s.Connection = conn
	return s, nil
}

// SDK 等待服务正常退出后，清理同组中仍在运行的辅助进程。
func (s *capture) Close() error {
	err := s.Connection.Close()
	if s.process != nil && s.process.Process != nil {
		_ = s.process.Cancel()
	}
	return err
}

func (s *capture) Write(ctx context.Context, msg jsonrpc.Message) error {
	if req, ok := msg.(*jsonrpc.Request); ok && req.IsCall() {
		s.mu.Lock()
		s.id, s.method, s.raw = req.ID, req.Method, nil
		s.mu.Unlock()
	}
	return s.Connection.Write(ctx, msg)
}

func (s *capture) Read(ctx context.Context) (jsonrpc.Message, error) {
	msg, err := s.Connection.Read(ctx)
	if res, ok := msg.(*jsonrpc.Response); ok {
		s.mu.Lock()
		if res.ID == s.id {
			switch s.method {
			case "initialize":
				// 自定义连接不具备 SDK 私有的版本回调，旧版 HTTP 后续请求
				// 要沿用服务在 initialize 响应里实际协商的版本。
				var init struct{ ProtocolVersion string }
				if json.Unmarshal(res.Result, &init) == nil {
					s.legacyVersion = init.ProtocolVersion
				}
			case "tools/list", "tools/call":
				s.raw = res.Result
			}
		}
		s.mu.Unlock()
	}
	return msg, err
}

func (s *capture) result() json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.raw
}

// List 只在所有分页都读到后交付目录。空工具列表有效，缺失列表或重复游标表示响应异常。
func List(ctx context.Context, c Config) ([]json.RawMessage, error) {
	ctx, cancel := c.withTimeout(ctx, 30*time.Second)
	defer cancel()
	session, wire, err := connect(ctx, c)
	if err != nil {
		return nil, err
	}
	defer session.Close()

	var tools []json.RawMessage
	seen := map[string]bool{}
	params := &mcp.ListToolsParams{}
	for {
		page, err := session.ListTools(ctx, params)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, err
		}
		var raw struct{ Tools []json.RawMessage }
		if err := json.Unmarshal(wire.result(), &raw); err != nil || raw.Tools == nil {
			return nil, fmt.Errorf("MCP tools/list 未返回有效的工具列表")
		}
		tools = append(tools, raw.Tools...)
		if page.NextCursor == "" {
			return tools, nil
		}
		if seen[page.NextCursor] {
			return nil, fmt.Errorf("MCP tools/list 重复返回相同的分页游标")
		}
		seen[page.NextCursor] = true
		params = &mcp.ListToolsParams{Cursor: page.NextCursor}
	}
}

// Call 在业务失败时仍返回服务原件。协议错误保留 code、message 和完整 data，
// 需要继续交互的响应不冒充执行成功，也不自行填入用户答复或重发。
func Call(ctx context.Context, c Config, name string, args json.RawMessage) (json.RawMessage, error) {
	ctx, cancel := c.withTimeout(ctx, 0)
	defer cancel()
	session, wire, err := connect(ctx, c)
	if err != nil {
		return wire.result(), err
	}
	defer session.Close()
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	raw := wire.result()
	if err != nil {
		if ctx.Err() != nil {
			return raw, ctx.Err()
		}
		var rpc *jsonrpc.Error
		if len(raw) == 0 && errors.As(err, &rpc) {
			raw, _ = json.Marshal(rpc)
		}
		return raw, err
	}
	if result.NeedsInput() {
		return raw, fmt.Errorf("MCP 工具 %q 需要补充输入", name)
	}
	if result.IsError {
		return raw, fmt.Errorf("MCP 工具 %q 返回执行错误", name)
	}
	// SDK 会把漏掉 content 和显式的空数组都解为零项。无结构化结果时，
	// 回到原件区分二者，避免将空对象误报为远端操作成功。
	if len(result.Content) == 0 && result.StructuredContent == nil {
		var body struct{ Content []json.RawMessage }
		if json.Unmarshal(raw, &body) != nil || body.Content == nil {
			return raw, fmt.Errorf("MCP 工具 %q 未返回有效结果", name)
		}
	}
	return raw, nil
}
