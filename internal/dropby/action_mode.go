package dropby

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"drop_by/internal/dropby/tools"
)

// 模式只改变本次行动后续用的模型和提示。切换不创建工作，不改变发言身份、权限或自主预算归属。
type actionMode struct {
	Description string `yaml:"description"`
	Prompt      string `yaml:"prompt"`
}

type modeSelection struct {
	Mode modelScene `json:"mode"`
}

// 内置场景沿用固定顺序，新配置的场景按名称追加，避免同一份声明每轮变化。
func (cfg modelConfig) switchDefinition(current modelScene) ToolDefinition {
	names := slices.Sorted(maps.Keys(cfg.modes))
	var choices []string
	var desc strings.Builder
	fmt.Fprintf(&desc, "切换当前行动的模式，从下一次思考起生效，直到再次切换或本次行动结束。当前模式为 %s。", current)
	for _, name := range append(slices.Clone(modelScenes[:]), names...) {
		mode, ok := cfg.modes[name]
		if !ok || slices.Contains(choices, string(name)) {
			continue
		}
		choices = append(choices, string(name))
		fmt.Fprintf(&desc, "\n%s：%s", name, mode.Description)
	}
	return tools.Define("switch_mode", desc.String(), map[string]any{
		"mode": map[string]any{"type": "string", "enum": choices},
	}, "mode")
}

func (u *toolUse) switchMode(selection modeSelection) (any, error) {
	if _, ok := u.box.Config.Models.modes[selection.Mode]; !ok {
		return nil, fmt.Errorf("未配置可切换的模式 %q", selection.Mode)
	}
	return selection, nil
}

// 同一批的工具均由原模型生成。只消费已成功配对的切换回执，包括重启后补发的回执。
// 不扫描更早的对话历史，避免上一轮的选择在新的行动中生效。
func (cfg modelConfig) selectedMode(current modelScene, calls []ToolCall, receipts []ChatMessage) modelScene {
	for i, call := range calls {
		if call.Function.Name != "switch_mode" || i >= len(receipts) || receipts[i].ToolCallID != call.ID {
			continue
		}
		var reply struct {
			Status string        `json:"status"`
			Result modeSelection `json:"result"`
		}
		if parseJSON(receipts[i].Content, &reply) == nil && reply.Status == "succeeded" {
			if _, ok := cfg.modes[reply.Result.Mode]; ok {
				current = reply.Result.Mode
			}
		}
	}
	return current
}
