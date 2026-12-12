package dropby

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"drop_by/internal/dropby/tools/discovery"
	"drop_by/internal/dropby/tools/market"
)

// 搜索结果不包含磁盘路径、技能正文或内部得分。排序只决定先展示什么，
// 选不选、要不要补查另一种能力仍由当前行动的成员决定。
type capabilityCard struct {
	Online       *market.Item    `json:"online,omitempty"`
	Declaration  json.RawMessage `json:"declaration,omitempty"`
	Installable  bool            `json:"installable,omitempty"`
	ID           string          `json:"id"`
	Kind         string          `json:"kind"`
	Name         string          `json:"name"`
	Description  string          `json:"description"`
	Aliases      []string        `json:"aliases,omitempty"`
	Dependencies []string        `json:"dependencies,omitempty"`
	Missing      []string        `json:"unavailable_dependencies,omitempty"`
	Parameters   any             `json:"parameters,omitempty"`
}

func (u *toolUse) searchCapabilities(a discovery.SearchArgs) (any, error) {
	if a.Kind != "" && a.Kind != "tool" && a.Kind != "skill" {
		return nil, fmt.Errorf("kind 请选择 tool 或 skill")
	}
	// 和执行时取同一批工具。搜索中即便明确写出名称，也不扩展成员的权限。
	defs := u.box.Definitions(u.member, u.room, u.work)
	var cards []capabilityCard
	var issues []string
	if a.OnlineOnly && len(a.Online) == 0 {
		return nil, fmt.Errorf("online_only 需要指定 online 查询")
	}
	if len(a.Online) > 0 && u.room.ResearchPaused {
		return nil, fmt.Errorf("此聊天已暂停研究，仍可查本机目录")
	}
	available := map[string]bool{}
	if !a.OnlineOnly {
		for _, def := range defs {
			f := def.Function
			available[f.Name], available["tool:"+f.Name] = true, true
			if a.Kind != "skill" {
				cards = append(cards, capabilityCard{ID: "tool:" + f.Name, Kind: "tool", Name: f.Name, Description: f.Description, Parameters: f.Parameters})
			}
		}
		if a.Kind != "tool" {
			idx, err := u.box.discoverSkills()
			if err != nil {
				return nil, err
			}
			// 异常可见，但目录报错可能含绝对路径，原始错误只展示给本机用户。
			if len(idx.issues) > 0 {
				issues = append(issues, fmt.Sprintf("%d 个技能或目录无法解析，详情见个人中心", len(idx.issues)))
			}
			for _, name := range idx.names() {
				e := idx.entries[name]
				if e.issue != "" && (e.enabled || e.installable) {
					issues = append(issues, "技能 "+name+" 不可用，详情见个人中心")
				}
				if e.issue != "" || (!e.available() && !e.installable) {
					continue
				}
				if e.available() {
					available[name], available["skill:"+name] = true, true
				}
				cards = append(cards, capabilityCard{ID: "skill:" + name, Kind: "skill", Name: name, Description: e.Description, Aliases: e.Aliases, Dependencies: e.Dependencies, Installable: e.installable})
			}
		}

		if available["run_command"] {
			envs, err := u.box.Store.environments(u.ctx)
			if err != nil {
				issues = append(issues, err.Error())
			}
			for _, item := range envs {
				available[item.ID] = true
				if a.Kind != "skill" {
					cards = append(cards, item)
				}
			}
		}
		// 查技能时只有显式依赖外部工具才需拉取 MCP 目录。
		needExternal := a.Kind != "skill"
		for _, c := range cards {
			for _, dep := range c.Dependencies {
				needExternal = needExternal || strings.HasPrefix(dep, "mcp:")
			}
		}
		if available["call_mcp_tool"] && needExternal {
			external, warnings := u.box.externalTools(u.ctx)
			issues = append(issues, warnings...)
			for _, tool := range external {
				available[tool.ID] = true
				if a.Kind != "skill" {
					cards = append(cards, tool)
				}
			}
		}
	}
	// 允许一轮对多个来源分别给出公开查询。不把原话、提示词或聊天上下文发送到市场。
	localCount := len(cards)
	var sources []market.Result
	seen := map[string]bool{}
	for _, q := range a.Online {
		page, err := market.Search(u.ctx, q)
		if u.ctx.Err() != nil {
			return nil, u.ctx.Err()
		}
		sources = append(sources, page)
		if err != nil {
			issues = append(issues, err.Error())
			continue
		}
		for _, item := range page.Items {
			kind := "tool"
			// GitHub 提供仓库元数据。按技能找时也保留仓库，直到实际加载才知道包含哪些包。
			if item.Source == "github" && a.Kind == "skill" {
				item.Description += "（仓库候选，需核对 SKILL.md）"
			}
			if item.Source == "skills.sh" || (a.Kind == "skill" && item.Source == "github") {
				kind = "skill"
			}
			id := item.Source + ":" + item.ID
			description := item.Description
			// 注册表返回的是待接入的服务。仅为已发现的真实工具保留
			// mcp:服务名:工具名，避免把服务 ID 交给 call_mcp_tool。
			if item.Source == "mcp" {
				id = "registry:" + item.ID + "@" + item.Version
				if u.box.Config.Capabilities.Workspace.Enabled {
					description += "（注册表条目。可用 install_mcp 接入 stdio 或 Streamable HTTP 服务后再查工具）"
				} else {
					description += "（注册表条目，当前未启用服务安装）"
				}
			}
			if seen[id] || a.Kind != "" && kind != a.Kind {
				continue
			}
			seen[id] = true
			cards = append(cards, capabilityCard{ID: id, Kind: kind, Name: item.Name, Description: description, Online: &item, Installable: kind == "skill"})
		}
	}
	// 保留参数里的用途（如嵌入媒体），也索引单独提供的检索别名。
	docs := make([]discovery.Document, len(cards))
	for i, c := range cards {
		details := strings.Join(c.Dependencies, " ")
		if c.Parameters != nil {
			details = asJSON(c.Parameters)
		}
		docs[i] = discovery.Document{ID: c.ID, Name: c.Name, Description: c.Description, Aliases: c.Aliases, Details: details}
		for _, dep := range c.Dependencies {
			if !available[dep] {
				cards[i].Missing = append(cards[i].Missing, dep)
			}
		}
		if !a.Parameters || len(c.Declaration) > 0 {
			cards[i].Parameters = nil
		}
		if !a.Parameters {
			cards[i].Declaration = nil
		}
	}
	semantic := u.box.Store.rankCapabilities
	if a.Semantic != nil && !*a.Semantic {
		semantic = nil
	}
	if a.Query == "" && len(a.Hints) == 0 && !a.OnlineOnly {
		for _, q := range a.Online {
			a.Hints = append(a.Hints, q.Query)
		}
	}
	order, warning := discovery.Rank(u.ctx, docs, discovery.Query{Text: a.Query, Hints: a.Hints}, semantic)
	if err := u.ctx.Err(); err != nil {
		return nil, err
	}
	// 外部服务本身已做匹配。仅词法检索时，译名或简称可能完全没有交集，
	// 仍把这些已召回的结果接在重排命中之后。
	if len(sources) > 0 {
		ranked := map[int]bool{}
		for _, n := range order {
			ranked[n] = true
		}
		for i := localCount; i < len(cards); i++ {
			if !ranked[i] {
				order = append(order, i)
			}
		}
	}
	if a.Limit == nil {
		a.Limit = new(8)
	}
	end, err := discovery.Page(a.Offset, a.Limit, len(order))
	if err != nil {
		return nil, err
	}
	items := make([]capabilityCard, 0, end-a.Offset)
	for _, i := range order[a.Offset:end] {
		items = append(items, cards[i])
	}
	result := map[string]any{"items": items, "next_offset": end, "has_more": end < len(order)}
	if len(sources) > 0 {
		result["sources"] = sources
	}
	if len(issues) > 0 {
		result["issues"] = issues
	}
	if warning != nil {
		result["warning"] = "本地语义检索不可用，已按关键词返回：" + warning.Error()
	}
	return result, nil
}

// 共用本地离线编码器和内容寻址的向量缓存。每次只排这位成员此刻能看到的条目，
// 检索不到的包和已经撤销的工具不能由缓存重新带回来。
func (s *Store) rankCapabilities(ctx context.Context, query string, docs []discovery.Document) ([]int, error) {
	records := make([]recallRecord, len(docs))
	for i, d := range docs {
		records[i] = recallRecord{Title: d.Name, body: strings.Join([]string{d.Description, strings.Join(d.Aliases, " "), d.Details}, "\n")}
	}
	hits, err := s.recallModel.rank(ctx, query, records)
	if err != nil {
		return nil, err
	}
	order := make([]int, len(hits))
	for i, h := range hits {
		order[i] = h.Index
	}
	return order, nil
}

func (u *toolUse) loadSkill(a discovery.LoadArgs) (any, error) {
	idx, err := u.box.Store.skillIndex()
	if err != nil {
		return nil, err
	}
	e, ok := idx.entries[a.Name]
	if !ok || !e.available() {
		return nil, fmt.Errorf("技能 %q 不存在、已停用或无法读取，可重新搜索", a.Name)
	}
	result, err := e.Read(a)
	if err != nil {
		return nil, err
	}
	return result, nil
}

// 不在排序时自动安装。成员选定技能后，登记与成功回执一起落库。
// 旧回执重放不会重新打开用户随后停用或移除的技能。
func (u *toolUse) installSkill(a discovery.InstallArgs) (any, error) {
	if a.Source != "" || a.Restore != "" {
		if u.room.ResearchPaused {
			return nil, fmt.Errorf("此聊天已暂停研究")
		}
		return u.obtainSkill(a)
	}
	idx, err := u.box.discoverSkills()
	if err != nil {
		return nil, err
	}
	e, ok := idx.entries[a.Name]
	if !ok || e.issue != "" || !e.installable {
		return nil, fmt.Errorf("%q 不在当前可安装的技能中", a.Name)
	}
	receipt := map[string]any{"installed": a.Name}
	err = u.box.Store.Guard(u.room.ID, u.room.Revision, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(u.ctx, `INSERT INTO skill_settings(name,directory,enabled) VALUES(?,?,1) ON CONFLICT DO NOTHING`, e.Name, e.Root)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("技能 %q 已登记或已停用，请重新查找", e.Name)
		}
		_, err = tx.ExecContext(u.ctx, `UPDATE tool_runs SET result=?, status='succeeded' WHERE id=?`, asJSON(receipt), u.run.ID)
		return err
	})
	u.receiptSaved = err == nil
	return receipt, err
}
