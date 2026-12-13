package dropby

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"drop_by/internal/dropby/tools/discovery"
	"drop_by/internal/dropby/tools/market"
)

// 搜索结果不包含磁盘路径、技能正文或内部得分。排序只决定先展示什么，
// 选不选、要不要补查另一种能力仍由当前行动的成员决定。
type capabilityCard struct {
	Declaration  json.RawMessage `json:"declaration,omitempty"`
	Installable  bool            `json:"installable,omitempty"`
	ID           string          `json:"id"`
	Kind         string          `json:"kind"`
	Name         string          `json:"name"`
	Description  string          `json:"description"`
	Aliases      []string        `json:"aliases,omitempty"`
	Dependencies []string        `json:"dependencies,omitempty"`
	Parameters   any             `json:"parameters,omitempty"`
}

func (u *toolUse) searchCapabilities(a discovery.SearchArgs) (any, error) {
	if a.Kind != "" && a.Kind != "tool" && a.Kind != "skill" {
		return nil, fmt.Errorf("kind 请选择 tool 或 skill")
	}
	if a.OnlineOnly && len(a.Online) == 0 {
		return nil, fmt.Errorf("online_only 需要指定 online 查询")
	}
	if len(a.Online) > 0 && u.room.ResearchPaused {
		return nil, fmt.Errorf("此聊天已暂停研究，仍可查本机目录")
	}

	// 只把成员分别指定的公开查询发往对应目录。按入参位置收集，
	// 一个目录超时或同一来源有多条查询都不会挤掉其他结果。
	sources := make([]market.Result, len(a.Online))
	var wg sync.WaitGroup
	for i, q := range a.Online {
		wg.Go(func() {
			page, err := u.box.Config.Capabilities.Market.Search(u.ctx, q)
			if err != nil {
				page.Error = err.Error()
			}
			sources[i] = page
		})
	}

	result := map[string]any{}
	var err error
	if !a.OnlineOnly {
		result, err = u.localCapabilities(a)
	}
	wg.Wait()
	if u.ctx.Err() != nil {
		return nil, u.ctx.Err()
	}
	if err != nil {
		if len(sources) == 0 {
			return nil, err
		}
		// 本机翻页参数等错误也不应丢掉已经收到的在线响应。
		result = map[string]any{"issues": []string{"本机查询失败：" + err.Error()}}
	}
	if len(sources) > 0 {
		result["sources"] = sources
	}
	return result, nil
}

// 本机的工具、技能和环境共用混合检索。在线来源已有各自的顺序和续页位置。
func (u *toolUse) localCapabilities(a discovery.SearchArgs) (map[string]any, error) {
	// 和执行时取同一批工具。搜索中即便明确写出名称，也不扩展成员的权限。
	var cards []capabilityCard
	var issues []string

	var canRun, canCallMCP bool
	if a.Kind != "skill" {
		for _, def := range u.box.Definitions(u.member, u.room, u.work) {
			f := def.Function
			canRun = canRun || f.Name == "run_command"
			canCallMCP = canCallMCP || f.Name == "call_mcp_tool"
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
			cards = append(cards, capabilityCard{ID: "skill:" + name, Kind: "skill", Name: name, Description: e.Description, Aliases: e.Aliases, Dependencies: e.Dependencies, Installable: e.installable})
		}
	}

	// 这里只列出真实可调用的能力。技能声明的依赖用于检索和展示，
	// 搜索技能无需检查软件环境或启动任何 MCP 服务。
	if canRun {
		envs, err := u.box.Store.environments(u.ctx)
		if err != nil {
			issues = append(issues, err.Error())
		}
		cards = append(cards, envs...)
	}
	if canCallMCP {
		external, warnings := u.box.externalTools(u.ctx)
		issues = append(issues, warnings...)
		cards = append(cards, external...)
	}
	// 保留参数里的用途（如嵌入媒体），也索引单独提供的检索别名。
	docs := make([]discovery.Document, len(cards))
	for i, c := range cards {
		details := strings.Join(c.Dependencies, " ")
		if c.Parameters != nil {
			details = asJSON(c.Parameters)
		}
		docs[i] = discovery.Document{ID: c.ID, Name: c.Name, Description: c.Description, Aliases: c.Aliases, Details: details}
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
	order, warning := discovery.Rank(u.ctx, docs, discovery.Query{Text: a.Query, Hints: a.Hints}, semantic)
	if err := u.ctx.Err(); err != nil {
		return nil, err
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
	if e.directory != "" && u.box.Config.Capabilities.Workspace.Enabled && !u.room.ResearchPaused {
		result["directory"] = "$SKILLS_DIR/" + e.directory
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
	err = u.box.Store.registerSkill(u.room.ID, u.room.Revision, e.Name, e.Root, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(u.ctx, `UPDATE tool_runs SET result=?, status='succeeded' WHERE id=?`, asJSON(receipt), u.run.ID)
		return err
	})
	u.receiptSaved = err == nil
	return receipt, err
}
