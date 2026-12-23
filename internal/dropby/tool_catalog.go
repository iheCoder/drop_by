package dropby

import (
	"fmt"
	"slices"

	"drop_by/internal/dropby/tools/artifact"
	"drop_by/internal/dropby/tools/browser"
	"drop_by/internal/dropby/tools/chat"
	"drop_by/internal/dropby/tools/discovery"
	imgtool "drop_by/internal/dropby/tools/image"
	"drop_by/internal/dropby/tools/mcptools"
	"drop_by/internal/dropby/tools/member"
	"drop_by/internal/dropby/tools/memory"
	"drop_by/internal/dropby/tools/records"
	"drop_by/internal/dropby/tools/web"
	"drop_by/internal/dropby/tools/whiteboard"
	"drop_by/internal/dropby/tools/work"
	"drop_by/internal/dropby/tools/workspace"
)

func defaultMemberTools() []string {
	return []string{"web", "save_artifact"}
}

// 新老成员共用同一个默认工具集合。在运行时展开以保留本地配置的可逆性，
// 不改写任何已保存的人物或工具清单。自定义清单仍按显式的 browser 决定。
// 向成员介绍自己、描述协作者和实际声明工具时都使用同一份结果。
func (t *Toolbox) memberTools(m Member, c Conversation) []string {
	enabled := t.browser != nil && !c.ResearchPaused
	imageEnabled := t.Config.ImageReady() && !c.ResearchPaused
	var result []string
	for _, name := range m.Tools {
		switch name {
		case "search", "read_page", "web":
			search, fetch := t.webAccess(m)
			if c.ResearchPaused || (!search && !fetch) || slices.Contains(result, "web") {
				continue
			}
			name = "web"
		case "browser":
			if !enabled {
				continue
			}
		case imgtool.ToolName:
			if !imageEnabled {
				continue
			}
		}
		result = append(result, name)
	}
	isDefault := slices.Equal(m.Tools, defaultMemberTools()) || slices.Equal(m.Tools, []string{"search", "read_page", "save_artifact"})
	if enabled && t.Config.Browser.Enabled && isDefault {
		result = append(result, "browser")
	}
	if imageEnabled && isDefault && !slices.Contains(result, imgtool.ToolName) {
		result = append(result, imgtool.ToolName)
	}
	return result
}

func (t *Toolbox) webAccess(m Member) (bool, bool) {
	both := slices.Contains(m.Tools, "web")
	return (both || slices.Contains(m.Tools, "search")) && t.Config.SearchReady(),
		(both || slices.Contains(m.Tools, "read_page")) && t.Config.fetchReady()
}

// 一次注册同时携带完整声明、执行入口和中断恢复方式。声明按请求创建，
// 不会把一次模型适配、成员权限或当前场景的变化写回全局表。
type memberTool struct {
	definition ToolDefinition
	run        toolHandler
	label      string
	replay     replayMode
}

type replayMode int

const (
	// 未收到完整回执时，普通写操作不能盲目再做。
	noReplay replayMode = iota
	reread
	idempotent
)

// 同一个工具有时按参数选择不同的执行方式。只改变这一次调用的登记与恢复，
// 不修改声明，也不改变下一次调用的默认行为。
func (tool *memberTool) prepare(run *ToolRun, args map[string]any) {
	switch run.Name {
	case "web":
		if args["query"] == nil {
			tool.label = "正在阅读网页"
		}
	case "workspace":
		// 执行命令中断后结果未知。文件操作沿用同一调用的快照，允许幂等恢复。
		switch args["action"] {
		case "import", "export":
			tool.run, tool.replay, tool.label = withArgs((*toolUse).workspaceFile), idempotent, "正在传递文件"
		case nil, "run":
		default:
			tool.run = func(*toolUse) (any, error) { return nil, fmt.Errorf("action 请选择 run、import 或 export") }
		}
	case "install_capability":
		if args["kind"] == "skill" {
			tool.replay = idempotent
			tool.label = "正在安装技能"
		}
	case "whiteboard":
		if args["action"] == "list" || args["action"] == "read" {
			tool.replay = reread
			tool.label = "正在查看白板"
		}
	case "schedule_work":
		if args["action"] == "cancel" {
			tool.label = "正在取消后续安排"
		}
		if args["action"] != "list" {
			break
		}
		tool.replay, tool.label = reread, "正在查看后续安排"
		// 跨会话查安排时，回执仍归本人。发起它的聊天工作可通过 WorkID 追溯。
		if room, explicit := args["conversation_id"].(string); explicit && room != run.ConversationID {
			run.ConversationID = ""
		}
	case "chat_card":
		if chat.ViewingCard(run.Name, string(run.Arguments)) {
			tool.replay = reread
		}
	}
}

// 目录顺序也是模型输入的一部分。是否提供某项能力由当前真实场景决定，
// 具体字段、默认值和发现提示归各自工具，不在这里二次拼改。
func (t *Toolbox) available(m Member, c Conversation, w Work) []memberTool {
	return t.catalog(m, c, w, false)
}

// 个人中心可以展示所有内置声明。调用和模型请求只走 available，
// 不用虚构一位拥有全部权限的成员来生成全局目录。
func (t *Toolbox) catalog(m Member, c Conversation, w Work, all bool) []memberTool {
	chatScene := actionScene(c.Kind == "personal", w.Kind) == sceneChat
	list := []memberTool{
		{member.Instruction(), inCurrentRoom((*toolUse).instruction), "正在使用工具", noReplay},
		{member.WakeRhythm(), withArgs((*toolUse).wake), "正在调整自己的活动节律", noReplay},
		{member.Focus(), (*toolUse).focus, "正在更新近期关注", idempotent},
		{member.Domain(), withArgs((*toolUse).domain), "正在使用工具", reread},
		{records.Organize(), inCurrentRoom((*toolUse).organize), "正在整理思路", reread},
		{chat.Send(), withArgs((*toolUse).send), "", idempotent},
		{records.ExternalRecall(), withArgs((*toolUse).externalRecall), "正在核对已有材料", reread},
		{memory.Recall(), inCurrentRoom((*toolUse).recall), "正在回顾", reread},
		{memory.Remember(), (*toolUse).remember, "正在整理记忆", idempotent},
		{whiteboard.Definition(), withArgs((*toolUse).board), "正在维护白板", idempotent},
		{artifact.App(), withArgs((*toolUse).useApp), "正在使用网页作品", idempotent},
		{artifact.Save(chatScene), withArgs((*toolUse).save), "正在保存成果", noReplay},
		{work.Schedule(c.ResearchPaused && !all), withArgs((*toolUse).schedule), "正在安排后续工作", noReplay},
	}
	if len(t.Config.Models.modes) > 0 {
		list = append(list, memberTool{t.Config.Models.switchDefinition(actionScene(c.Kind == "personal", w.Kind)), withArgs((*toolUse).switchMode), "正在切换模式", idempotent})
	}
	// 发送和读聊天的目标房间在执行时才确定。空标签表示由实际落点报告动态。
	list = append(list,
		memberTool{chat.Card(), withArgs((*toolUse).card), "正在处理互动卡片", idempotent})
	optional := t.memberTools(m, c)
	if all {
		optional = []string{"web", "browser", imgtool.ToolName}
	}
	for _, name := range optional {
		switch name {
		case "browser":
			list = append(list, memberTool{browser.Definition(), (*toolUse).browse, "正在使用浏览器", noReplay})
		case "web":
			search, fetch := t.webAccess(m)
			list = append(list, memberTool{web.Definition(t.Config.Search.Provider, all || search, fetch || all && t.Config.Search.FetchProvider != "none"), inCurrentRoom((*toolUse).web), "正在搜索网页", reread})
		case imgtool.ToolName:
			models, _, def := t.Config.ImageModelOptions()
			list = append(list, memberTool{imgtool.Definition(models, def), inCurrentRoom((*toolUse).generateImage), "正在画图", noReplay})
		}
	}
	list = append(list,
		memberTool{chat.Read(), withArgs((*toolUse).readConversation), "", reread},
		memberTool{discovery.Search(all || !c.ResearchPaused), withArgs((*toolUse).searchCapabilities), "正在查找工具与技能", reread},
		memberTool{discovery.Load(), withArgs((*toolUse).loadSkill), "正在阅读技能", reread})
	if all || (t.Config.Capabilities.Workspace.Enabled && !c.ResearchPaused) {
		list = append(list, memberTool{workspace.Definition(), withArgs((*toolUse).runCommand), "正在运行命令", noReplay})
	}
	if all || !c.ResearchPaused {
		list = append(list, memberTool{discovery.Install(all || t.Config.Capabilities.Workspace.Enabled), (*toolUse).installCapability, "正在安装扩展能力", noReplay})
	}
	if all || ((len(t.Config.Capabilities.MCP) > 0 || t.Config.Capabilities.Workspace.Enabled) && !c.ResearchPaused) {
		list = append(list, memberTool{mcptools.Definition(), withArgs((*toolUse).callMCP), "正在调用外部工具", noReplay})
	}
	return list
}

func (t *Toolbox) Definitions(m Member, c Conversation, w Work) []ToolDefinition {
	return t.modeDefinitions(m, c, w, actionScene(c.Kind == "personal", w.Kind))
}

func (t *Toolbox) modeDefinitions(m Member, c Conversation, w Work, current modelScene) []ToolDefinition {
	list := t.available(m, c, w)
	defs := make([]ToolDefinition, len(list))
	for i, tool := range list {
		defs[i] = tool.definition
		if defs[i].Function.Name == "switch_mode" && current != actionScene(c.Kind == "personal", w.Kind) {
			defs[i] = t.Config.Models.switchDefinition(current)
		}
	}
	return defs
}

func (t *Toolbox) lookup(m Member, c Conversation, w Work, name string) (memberTool, bool) {
	for _, tool := range t.available(m, c, w) {
		if tool.definition.Function.Name == name {
			return tool, true
		}
	}
	return memberTool{}, false
}

// 各种安装仍按自身参数解码。工作区关闭时，技能原有的网络安装和历史恢复仍可用。
func (u *toolUse) installCapability() (any, error) {
	switch u.params["kind"] {
	case "skill":
		return withArgs((*toolUse).obtainSkill)(u)
	case "mcp", "environment":
		if !u.box.Config.Capabilities.Workspace.Enabled {
			return nil, fmt.Errorf("工作区未启用")
		}
		if u.params["kind"] == "mcp" {
			return withArgs((*toolUse).installMCP)(u)
		}
		return withArgs((*toolUse).buildEnvironment)(u)
	default:
		return nil, fmt.Errorf("请选择可用的安装类型 kind")
	}
}
