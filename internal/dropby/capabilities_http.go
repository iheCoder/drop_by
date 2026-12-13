package dropby

import (
	"net/http"
	"strings"
)

type capability struct {
	Title        string   `json:"title,omitempty"`
	ID           string   `json:"id"`
	Kind         string   `json:"kind"`
	Name         string   `json:"name"`
	Description  string   `json:"description"`
	Source       string   `json:"source"`
	Enabled      bool     `json:"enabled"`
	Installable  bool     `json:"installable,omitempty"`
	Managed      bool     `json:"managed"`
	Issue        string   `json:"issue,omitempty"`
	Aliases      []string `json:"aliases,omitempty"`
	Dependencies []string `json:"dependencies,omitempty"`
	Members      []string `json:"members"`
}

func (a *API) capabilities(w http.ResponseWriter, r *http.Request) {
	s, box := a.engine.Store, a.engine.Tools
	fetch := box.discoverSkills
	if r.URL.Query().Get("kind") == "skill" {
		fetch = s.skillIndex
	}
	idx, err := fetch()
	if err != nil {
		a.fail(w, err)
		return
	}
	var items []capability
	for _, name := range idx.names() {
		e := idx.entries[name]
		items = append(items, capability{ID: "skill:" + name, Kind: "skill", Name: name, Description: e.Description, Source: e.Root,
			Enabled: e.enabled, Managed: e.managed, Installable: e.installable, Issue: e.issue, Aliases: e.Aliases, Dependencies: e.Dependencies})
	}

	// 斜杠选择器只要技能名称、别名和说明，不必展开成员工具。
	if r.URL.Query().Get("kind") == "skill" {
		respond(w, 200, map[string]any{"items": items, "issues": idx.issues})
		return
	}
	// 全局目录包含尚未配置的内置能力。限定到聊天时，再按真实成员重新取声明，
	// 因而暂停研究、临时分工等变化也会在下一次打开时生效。
	room := r.URL.Query().Get("conversation_id")
	byTool := map[string][]string{}
	if room != "" {
		c, err := s.Conversation(room)
		if err != nil {
			a.fail(w, err)
			return
		}
		for _, id := range c.MemberIDs {
			m, err := s.Member(id)
			if err != nil {
				a.fail(w, err)
				return
			}
			for _, d := range box.Definitions(m, c, Work{Kind: "chat", ConversationID: c.ID, MemberID: id}) {
				byTool[d.Function.Name] = append(byTool[d.Function.Name], id)
			}
		}
	}
	for _, tool := range box.catalog(Member{}, Conversation{}, Work{}, true) {
		f := tool.definition.Function
		item := capability{Title: actionTitles[f.Name], ID: "tool:" + f.Name, Kind: "tool", Name: f.Name, Description: f.Description, Source: "Drop By 内置", Enabled: true}
		switch f.Name {
		case "apply_instruction":
			item.Title = "落实真人指令"
		case "chat_card":
			item.Title = "处理互动卡片"
		case "group_chat":
			item.Title = "查看群聊说明"
		case "run_command", "workspace_file", "build_environment", "install_mcp":
			item.Enabled = box.Config.Capabilities.Workspace.Enabled
			if f.Name == "run_command" {
				item.Description = "在 Mac 沙盒中直接编写、运行和验证程序。可联网下载依赖，保留个人项目，也可以只做一次临时计算。"
			}
		case "call_mcp_tool":
			item.Enabled = box.Config.Capabilities.Workspace.Enabled || len(box.Config.Capabilities.MCP) > 0
		case "browser":
			item.Enabled = box.browser != nil
		case "search", "read_page":
			item.Enabled = box.Config.SearchKey != ""
		}
		if room != "" {
			item.Members = append([]string{}, byTool[f.Name]...)
		}
		items = append(items, item)
	}
	if box.Config.Capabilities.Workspace.Enabled && (room == "" || len(byTool["run_command"]) > 0) {
		envs, err := s.environments(r.Context())
		if err != nil {
			idx.issues = append(idx.issues, err.Error())
		}
		for _, env := range envs {
			items = append(items, capability{ID: env.ID, Kind: "tool", Name: env.Name, Description: env.Description, Enabled: true, Source: "运行环境", Members: byTool["run_command"]})
		}
	}
	if room == "" || len(byTool["call_mcp_tool"]) > 0 {
		external, issues := box.externalTools(r.Context())
		idx.issues = append(idx.issues, issues...)
		for _, card := range external {
			server, _, _ := strings.Cut(strings.TrimPrefix(card.ID, "mcp:"), ":")
			items = append(items, capability{ID: card.ID, Kind: "tool", Name: card.Name, Description: card.Description, Enabled: true, Source: "MCP · " + server, Members: byTool["call_mcp_tool"]})
		}
	}
	respond(w, 200, map[string]any{"items": items, "issues": idx.issues})
}

func (a *API) changeSkill(w http.ResponseWriter, r *http.Request) {
	s := a.engine.Store
	var err error
	switch r.Method {
	case http.MethodPost:
		var body struct {
			Path string `json:"path"`
		}
		if !readBody(w, r, &body) {
			return
		}
		err = s.importSkill(body.Path)
	case http.MethodPatch:
		var body struct {
			Enabled *bool `json:"enabled"`
		}
		if !readBody(w, r, &body) {
			return
		}
		if body.Enabled == nil {
			respond(w, 400, map[string]string{"error": "缺少 enabled"})
			return
		}
		err = s.changeSkill(r.PathValue("name"), body.Enabled)
	case http.MethodDelete:
		err = s.changeSkill(r.PathValue("name"), nil)
	}
	if err != nil {
		respond(w, 400, map[string]string{"error": err.Error()})
		return
	}
	respond(w, 200, map[string]bool{"ok": true})
}
