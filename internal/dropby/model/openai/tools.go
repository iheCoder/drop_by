package openai

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"drop_by/internal/dropby/model"
)

func functionTool(f model.ToolFunction) map[string]any {
	return map[string]any{"type": "function", "name": f.Name, "description": f.Description, "parameters": f.Parameters, "strict": false}
}

// store=false 时，每次请求由本地还原完整时间线。首轮的常用工具放在顶层；
// 后续真正新增或更新的直接能力记在当时的位置。定义没有变化时不产生记录。
func (m *Client) PrepareToolHistory(history []model.ChatMessage, defs []model.ToolDefinition) ([]model.ChatMessage, error) {
	if !m.ToolDiscovery {
		return history, nil
	}
	source := m.Source()
	active := map[string]json.RawMessage{}
	versions := map[string]string{}
	loaded := map[string]bool{}
	local := map[string]bool{}
	change := model.ToolChange{Initial: true, Deferred: map[string]string{}}
	cloned := false
	for i, msg := range history {
		if msg.NativeSource != source {
			// 跨供应商续接时，按当前接入点的 namespace 补回已点选的能力，不回放外部协议项目。
			for _, name := range msg.LoadedTools {
				local[name] = true
			}
			continue
		}
		update := msg.ToolChange
		if update != nil {
			if update.Initial {
				clear(active)
				clear(versions)
				change.Initial = false
			}
			for _, f := range update.Added {
				active[f.Name] = f.Definition
			}
			for _, name := range update.Removed {
				delete(active, name)
			}
			for name, version := range update.Deferred {
				if version == "" {
					delete(versions, name)
					delete(loaded, name)
					delete(local, name)
				} else {
					versions[name] = version
				}
			}
		}
		for _, name := range msg.LoadedTools {
			loaded[name] = true
		}
		// 新摘要只携带发现过的名字。第一次生成前固定实际补回的声明；
		// 后续同名工具升级时，不能以新参数改写这个历史位置。
		if msg.Role == "developer" && len(msg.LoadedTools) > 0 && len(msg.ResponseItems) == 0 {
			items, err := loadedDeclarations(defs, msg.LoadedTools)
			if err != nil {
				return nil, err
			}
			if !cloned {
				history = slices.Clone(history)
				cloned = true
			}
			history[i].ResponseItems = items
		}
	}
	if len(defs) == 0 && change.Initial {
		return history, nil
	}
	if change.Initial {
		// 压缩后的待交付批次偶尔还带着旧增量；新的顶层声明以当前完整目录为准。
		clear(active)
		clear(versions)
	}
	var revised []string
	for _, def := range defs {
		name := def.Function.Name
		raw, err := json.Marshal(functionTool(def.Function))
		if err != nil {
			return nil, err
		}
		if group := def.Discovery; group != nil {
			digest := sha256.Sum256(raw)
			version := group.Name + "/" + hex.EncodeToString(digest[:])
			if local[name] && !loaded[name] {
				revised = append(revised, name)
			}
			if old := versions[name]; old != version {
				change.Deferred[name] = version
				if old != "" && loaded[name] {
					revised = append(revised, name)
				}
			}
			delete(versions, name)
			continue
		}
		old := active[name]
		delete(active, name)
		if change.Initial || !bytes.Equal(old, raw) {
			change.Added = append(change.Added, model.DeclaredTool{Name: name, Definition: raw})
		}
	}
	for name := range active {
		change.Removed = append(change.Removed, name)
	}
	for name := range versions {
		change.Deferred[name] = ""
	}
	slices.Sort(change.Removed)
	if !change.Initial && len(revised) == 0 && len(change.Added) == 0 && len(change.Removed) == 0 && len(change.Deferred) == 0 {
		return history, nil
	}
	// 只给已经展开过的函数追加新版；其余函数在下一次原生搜索时自然取到新版。
	items, err := loadedDeclarations(defs, revised)
	if err != nil {
		return nil, err
	}
	return append(slices.Clip(history), model.ChatMessage{Role: "developer", NativeSource: source, ToolChange: &change, LoadedTools: revised, ResponseItems: items}), nil
}

func loadedDeclarations(defs []model.ToolDefinition, names []string) ([]json.RawMessage, error) {
	if len(names) == 0 {
		return nil, nil
	}
	groups := toolNamespaces(defs, names, false)
	if len(groups) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(map[string]any{"type": "additional_tools", "role": "developer", "tools": groups})
	if err != nil {
		return nil, err
	}
	return []json.RawMessage{raw}, nil
}

// 同一份分组既可作为托管搜索目录，也可在压缩后直接展开指定函数。只从当前
// 允许的定义取参数；按业务声明原序输出，避免 map 遍历顺序影响缓存。
func toolNamespaces(defs []model.ToolDefinition, selected []string, deferred bool) []any {
	type namespace struct {
		Type        string           `json:"type"`
		Name        string           `json:"name"`
		Description string           `json:"description"`
		Tools       []map[string]any `json:"tools"`
	}
	var result []any
	groups := map[string]*namespace{}
	for _, d := range defs {
		g := d.Discovery
		if g == nil || (!deferred && !slices.Contains(selected, d.Function.Name)) {
			continue
		}
		ns := groups[g.Name]
		if ns == nil {
			ns = &namespace{Type: "namespace", Name: g.Name}
			groups[g.Name] = ns
			result = append(result, ns)
		}
		if ns.Description != "" {
			ns.Description += "、"
		}
		ns.Description += g.Description
		f := functionTool(d.Function)
		if deferred {
			f["defer_loading"] = true
		}
		ns.Tools = append(ns.Tools, f)
	}
	return result
}

type toolLayout struct {
	top       []any
	additions map[int][]any
	allowed   map[string]string // 函数名 -> 当前 namespace；直接能力使用空串。
	withdrawn map[string]int    // 已撤回后再授予时，旧的发现结果也不能提前启用它。
}

func (m *Client) layoutTools(history []model.ChatMessage, defs []model.ToolDefinition) toolLayout {
	plan := toolLayout{}
	if !m.ToolDiscovery {
		for _, def := range defs {
			plan.top = append(plan.top, functionTool(def.Function))
		}
		return plan
	}
	plan.allowed = make(map[string]string, len(defs))
	for _, d := range defs {
		group := ""
		if d.Discovery != nil {
			group = d.Discovery.Name
		}
		plan.allowed[d.Function.Name] = group
	}
	// 撤回后再授予的工具从新授予处才生效。旧原生调用和回执仍是历史事实。
	source := m.Source()
	initial := -1
	plan.withdrawn = map[string]int{}
	for i, msg := range history {
		if msg.NativeSource == source && msg.ToolChange != nil {
			if msg.ToolChange.Initial {
				initial = i
				clear(plan.withdrawn)
			}
			for _, name := range msg.ToolChange.Removed {
				plan.withdrawn[name] = i
			}
			for name, version := range msg.ToolChange.Deferred {
				if version == "" {
					plan.withdrawn[name] = i
				}
			}
		}
	}
	plan.additions = map[int][]any{}
	for i, msg := range history {
		if msg.NativeSource != source || msg.Role != "developer" {
			continue
		}
		if initial < 0 || i < initial || msg.ToolChange == nil {
			continue
		}
		for _, f := range msg.ToolChange.Added {
			// 改用原生搜索后，本地 web 可能只剩读页。旧窗口中同名的
			// 查询声明不能和 web_search 同时生效，实际调用和回执仍原样回放。
			if m.WebSearch != nil && f.Name == "web" {
				continue
			}
			if group, ok := plan.allowed[f.Name]; !ok || group != "" || i < plan.withdrawn[f.Name] {
				continue
			}
			if i == initial {
				plan.top = append(plan.top, f.Definition)
			} else {
				plan.additions[i] = append(plan.additions[i], f.Definition)
			}
		}
	}
	for _, d := range defs {
		if d.Discovery == nil && (initial < 0 || m.WebSearch != nil && d.Function.Name == "web") {
			plan.top = append(plan.top, functionTool(d.Function))
		}
	}
	if groups := toolNamespaces(defs, nil, true); len(groups) > 0 {
		plan.top = append(plan.top, groups...)
		plan.top = append(plan.top, map[string]string{"type": "tool_search"})
	}
	return plan
}

// 目录只承诺当前成员仍有的能力。供应商允许在回放的搜索结果中移除已撤回的
// 定义；仅改本次请求的副本，id、实际调用、回执及供应商扩展都在原记录中。
func (p toolLayout) replayItem(raw json.RawMessage, discovery bool, position int) (json.RawMessage, error) {
	if !bytes.Contains(raw, []byte(`"tool_search_`)) && !bytes.Contains(raw, []byte(`"additional_tools"`)) &&
		(discovery || !bytes.Contains(raw, []byte(`"namespace"`))) {
		return raw, nil
	}
	var item struct {
		Type      string
		Tools     json.RawMessage
		Namespace json.RawMessage
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		return nil, err
	}
	switch item.Type {
	case "tool_search_call":
		if !discovery {
			return nil, nil
		}
	case "tool_search_output", "additional_tools":
		if !discovery {
			return nil, nil
		}
		if p.allowed != nil {
			// 只有定义列表的 tools 才是数组。其他原生项目允许使用同名扩展字段。
			var definitions []json.RawMessage
			if item.Tools != nil {
				if err := json.Unmarshal(item.Tools, &definitions); err != nil {
					return nil, err
				}
			}
			tools, changed, err := selectFunctions(definitions, "", func(group, name string) bool {
				want, ok := p.allowed[name]
				return ok && want == group && position >= p.withdrawn[name]
			})
			if err != nil {
				return nil, err
			}
			if changed {
				if item.Type == "additional_tools" && len(tools) == 0 {
					return nil, nil
				}
				return replaceToolList(raw, tools)
			}
		}
	case "function_call":
		if !discovery && item.Namespace != nil {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				return nil, err
			}
			delete(fields, "namespace")
			return json.Marshal(fields)
		}
	}
	return raw, nil
}

// 未筛掉任何函数时，调用方原样回放原始 JSON。筛选某个 namespace 也只替换
// 它的 tools 字段，保留托管工具输出中的其他原生字段。
func selectFunctions(tools []json.RawMessage, group string, keep func(group, name string) bool) ([]json.RawMessage, bool, error) {
	kept := make([]json.RawMessage, 0, len(tools))
	changed := false
	for _, raw := range tools {
		// 目录里也可以出现服务商自己的条目，只有已识别的类型才解释其字段。
		var t struct{ Type string }
		if err := json.Unmarshal(raw, &t); err != nil {
			return nil, false, err
		}
		switch t.Type {
		case "function":
			var f struct{ Name string }
			if err := json.Unmarshal(raw, &f); err != nil {
				return nil, false, err
			}
			if !keep(group, f.Name) {
				changed = true
				continue
			}
		case "namespace":
			var ns struct {
				Name  string
				Tools []json.RawMessage
			}
			if err := json.Unmarshal(raw, &ns); err != nil {
				return nil, false, err
			}
			children, edited, err := selectFunctions(ns.Tools, ns.Name, keep)
			if err != nil {
				return nil, false, err
			}
			if edited {
				changed = true
				if len(children) == 0 {
					continue
				}
				raw, err = replaceToolList(raw, children)
				if err != nil {
					return nil, false, err
				}
			}
		}
		kept = append(kept, raw)
	}
	return kept, changed, nil
}

func replaceToolList(raw json.RawMessage, tools []json.RawMessage) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	list, err := json.Marshal(tools)
	if err != nil {
		return nil, err
	}
	fields["tools"] = list
	return json.Marshal(fields)
}
