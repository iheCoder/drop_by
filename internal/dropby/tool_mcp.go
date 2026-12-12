package dropby

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"drop_by/internal/dropby/tools/mcptools"
)

// 仅查目录时才启动已配置的服务。一个服务离线不遮蔽其他服务或本机工具。
// 服务名和原生工具名共同标识一项能力，不用展示名猜测调用目标。
func (t *Toolbox) externalTools(ctx context.Context) ([]capabilityCard, []string) {
	var cards []capabilityCard
	var issues []string
	servers := t.Config.Capabilities.MCP
	catalog := map[string][]json.RawMessage{}
	if t.Config.Capabilities.Workspace.Enabled {
		rows, err := t.Store.db.QueryContext(ctx, `SELECT i.name,COALESCE(json_extract(i.spec,'$.tools'),'[]') FROM managed_capabilities m JOIN capability_installs i ON i.id=m.install_id WHERE m.enabled=1 AND m.kind='mcp'`)
		if err != nil {
			issues = append(issues, err.Error())
		} else {
			for rows.Next() {
				var server string
				var raw []byte
				var items []json.RawMessage
				if err := rows.Scan(&server, &raw); err != nil {
					issues = append(issues, err.Error())
					continue
				}
				if err := json.Unmarshal(raw, &items); err != nil {
					issues = append(issues, err.Error())
					continue
				}
				if _, configured := servers[server]; !configured {
					catalog[server] = items
				}
			}
			if err := rows.Err(); err != nil {
				issues = append(issues, err.Error())
			}
			rows.Close()
		}
	}
	for _, server := range slices.Sorted(maps.Keys(servers)) {
		if ctx.Err() != nil {
			break
		}
		items, err := mcptools.List(ctx, servers[server])
		if err != nil {
			slog.Warn("无法获取 MCP 工具目录", "server", server, "error", err)
			issues = append(issues, fmt.Sprintf("MCP 服务 %s 未能载入目录", server))
			continue
		}
		catalog[server] = items
	}
	for _, server := range slices.Sorted(maps.Keys(catalog)) {
		for _, raw := range catalog[server] {
			var info struct {
				Name, Description, Title string
				InputSchema              json.RawMessage
			}
			if json.Unmarshal(raw, &info) != nil || info.Name == "" || len(info.InputSchema) == 0 {
				issues = append(issues, fmt.Sprintf("MCP 服务 %s 返回了缺少名称或参数的工具", server))
				continue
			}
			card := capabilityCard{Kind: "tool", Aliases: []string{server}, ID: "mcp:" + server + ":" + info.Name, Name: info.Name,
				Description: firstValue(info.Description, info.Title), Parameters: info.InputSchema, Declaration: raw}
			if info.Title != "" {
				card.Aliases = append(card.Aliases, info.Title)
			}
			cards = append(cards, card)
		}
	}
	return cards, issues
}

// 业务参数是完整 JSON 对象，不能经过 float64 中转或在外层追加本机字段。
// 读写语义由服务决定，中断后没有完整回执时，按结果未知的写操作处理。
func (u *toolUse) callMCP(a mcptools.Args) (any, error) {
	key, ok := strings.CutPrefix(a.ID, "mcp:")
	server, name, _ := strings.Cut(key, ":")
	cfg, configured := u.box.Config.Capabilities.MCP[server]
	if !ok || name == "" || (!configured && !u.box.Config.Capabilities.Workspace.Enabled) {
		return nil, fmt.Errorf("无法识别外部工具 %q，请用完整 MCP 工具 ID", a.ID)
	}
	if len(a.Arguments) == 0 || a.Arguments[0] != '{' {
		return nil, fmt.Errorf("arguments 应为工具参数对象")
	}
	if !configured {
		spec, err := u.box.Store.managed(u.ctx, "mcp", server)
		if err != nil {
			return nil, err
		}
		var dir string
		if spec.MCP.URL == "" {
			dir, err = u.workspaceDir()
			if err != nil {
				return nil, err
			}
		}
		var cleanup func()
		cfg, cleanup = spec.MCP.Config(spec.Image, dir, u.box.Config.Capabilities.Workspace.Owner)
		defer cleanup()
	}
	raw, err := mcptools.Call(u.ctx, cfg, name, a.Arguments)
	if err != nil {
		u.evidence = raw
		return nil, err
	}
	return raw, nil
}
