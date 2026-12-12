package discovery

import (
	"encoding/base64"
	"fmt"
	"os"
	"slices"
	"unicode/utf8"

	"drop_by/internal/dropby/model"
	"drop_by/internal/dropby/tools"
)

type SearchArgs struct {
	Query      string   `json:"query"`
	Hints      []string `json:"hints"`
	Kind       string   `json:"kind"`
	Semantic   *bool    `json:"semantic"`
	Parameters bool     `json:"parameters"`
	Offset     int      `json:"offset"`
	Limit      *int     `json:"limit"`
}

func Search() model.ToolDefinition {
	return tools.Define("search_capabilities", "查找当前能用的工具和技能。可描述想做的事或分开描述所需能力，也可留空浏览。候选可不选、再查或用 load_skill 读取。", map[string]any{
		"query":      tools.Text("原话、用途、名称或 ID"),
		"hints":      map[string]any{"type": "array", "items": map[string]string{"type": "string"}, "description": "可选。想象合适的能力会怎样描述自己，例如接受什么、产出什么。每条独立检索。"},
		"kind":       map[string]any{"type": "string", "enum": []string{"tool", "skill"}, "description": "省略查全部"},
		"parameters": map[string]any{"type": "boolean", "description": "随结果提供工具完整参数声明"},
		"semantic":   map[string]any{"type": "boolean", "description": "默认同时查关键词和本地语义，false 仅用关键词"},
		"offset":     map[string]any{"type": "integer", "minimum": 0},
		"limit":      map[string]any{"type": "integer", "minimum": 1, "description": "返回条数，省略为 8"},
	})
}

type InstallArgs struct {
	Name string `json:"name"`
}

func Install() model.ToolDefinition {
	return tools.Define("install_skill", "按名称安装用户提供的技能库里标记为 installable 的技能，供所有成员使用。安装后可用 load_skill 阅读。", map[string]any{
		"name": tools.Text("技能库中的名称"),
	}, "name")
}

type LoadArgs struct {
	Name   string `json:"name"`
	File   string `json:"file"`
	Offset int    `json:"offset"`
	Limit  *int   `json:"limit"`
}

func Load() model.ToolDefinition {
	return tools.Define("load_skill", "按名称读取已启用技能的 SKILL.md 原文或包内参考文件。读目录可查看文件名。", map[string]any{
		"name":   tools.Text("技能名称"),
		"file":   tools.Text("相对路径，默认 SKILL.md，传 . 看目录"),
		"offset": map[string]any{"type": "integer", "minimum": 0, "description": "字符位置，从 0 起"},
		"limit":  map[string]any{"type": "integer", "minimum": 1, "description": "字符数，省略读取剩余全文"},
	}, "name")
}

func Page(offset int, limit *int, total int) (int, error) {
	if offset < 0 || offset > total {
		return 0, fmt.Errorf("offset 必须在 0 到 %d 之间", total)
	}
	if limit == nil {
		return total, nil
	}
	if *limit <= 0 {
		return 0, fmt.Errorf("limit 必须大于 0")
	}
	return offset + min(*limit, total-offset), nil
}

// 相对路径始终从登记的包内解析，包含符号链接的路径也不能越出。
// 原样交付文本，二进制按 base64 字符分页，不执行包中的程序。
func (s Skill) Read(a LoadArgs) (map[string]any, error) {
	if a.File == "" {
		a.File = "SKILL.md"
	}
	root, err := os.OpenRoot(s.Root)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	info, err := root.Stat(a.File)
	if err != nil {
		return nil, err
	}
	result := map[string]any{"name": s.Name, "file": a.File}
	if info.IsDir() {
		files, err := root.Open(a.File)
		if err != nil {
			return nil, err
		}
		defer files.Close()
		entries, err := files.ReadDir(-1)
		if err != nil {
			return nil, err
		}
		var names []string
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() {
				name += "/"
			}
			names = append(names, name)
		}
		slices.Sort(names)
		end, err := Page(a.Offset, a.Limit, len(names))
		if err != nil {
			return nil, err
		}
		result["entries"], result["next_offset"], result["has_more"] = names[a.Offset:end], end, end < len(names)
		return result, nil
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("请选择技能包内的文件或目录")
	}
	data, err := root.ReadFile(a.File)
	if err != nil {
		return nil, err
	}
	text := string(data)
	if !utf8.Valid(data) {
		result["encoding"] = "base64"
		text = base64.StdEncoding.EncodeToString(data)
	}
	chars := []rune(text)
	end, err := Page(a.Offset, a.Limit, len(chars))
	if err != nil {
		return nil, err
	}
	result["content"], result["next_offset"], result["has_more"] = string(chars[a.Offset:end]), end, end < len(chars)
	return result, nil
}
