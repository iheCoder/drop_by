package discovery

import (
	"bufio"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"drop_by/internal/dropby/model"
	"drop_by/internal/dropby/tools"
	"drop_by/internal/dropby/tools/market"
)

type SearchArgs struct {
	Online     []market.Query `json:"online"`
	OnlineOnly bool           `json:"online_only"`
	Query      string         `json:"query"`
	Hints      []string       `json:"hints"`
	Kind       string         `json:"kind"`
	Semantic   *bool          `json:"semantic"`
	Parameters bool           `json:"parameters"`
	Offset     int            `json:"offset"`
	Limit      *int           `json:"limit"`
}

func Search(online bool) model.ToolDefinition {
	def := tools.Define("search_capabilities", "按用途或名称查找本机技能和工具，也可留空浏览。已安装的技能可提供专用流程、规范、模板和脚本，独立于聊天记忆，用 load_skill 阅读。", map[string]any{
		"query":      tools.Text("原话、用途、名称或 ID"),
		"hints":      map[string]any{"type": "array", "items": map[string]string{"type": "string"}, "description": "可选。想象合适的能力会怎样描述自己，例如接受什么、产出什么。每条独立检索。"},
		"kind":       map[string]any{"type": "string", "enum": []string{"tool", "skill"}, "description": "本机类别，省略查全部"},
		"parameters": map[string]any{"type": "boolean", "description": "随结果提供工具完整参数声明"},
		"semantic":   map[string]any{"type": "boolean", "description": "默认同时查关键词和本地语义，false 仅用关键词"},
		"offset":     map[string]any{"type": "integer", "minimum": 0, "description": "本机 next_offset"},
		"limit":      map[string]any{"type": "integer", "minimum": 1, "description": "本机返回条数，省略为 8"},
	})
	if online {
		def.Function.Description += " items 为本机结果。online 按查询分别返回 sources，每组独立翻页。GitHub 仓库需核对 SKILL.md，MCP 注册表提供待接入的服务。"
		props := def.Function.Parameters.(map[string]any)["properties"].(map[string]any)
		props["online_only"] = map[string]any{"type": "boolean", "description": "仅查指定的在线来源"}
		props["online"] = map[string]any{"type": "array", "description": "仅这些公开查询发往对应目录。数量、游标和超时分别设置。", "items": map[string]any{
			"type": "object", "additionalProperties": false, "required": []string{"source", "query"}, "properties": map[string]any{
				"source":          map[string]any{"type": "string", "enum": []string{"skills.sh", "mcp", "github", "npm", "pypi"}},
				"query":           tools.Text("发送给目录的检索词，PyPI 需要完整包名"),
				"timeout_seconds": map[string]any{"type": "integer", "minimum": 0, "description": "本次查询的超时秒数，0 只跟随工作取消"},
				"params":          map[string]any{"type": "object", "additionalProperties": map[string]string{"type": "string"}, "description": "额外原生 URL 参数"},
				"limit":           tools.Limit(), "cursor": tools.Text("MCP next_cursor"),
				"offset": map[string]any{"type": "integer", "minimum": 0, "description": "该来源的 next_offset"},
			}}}
	}
	return def
}

type InstallArgs struct {
	Name    string `json:"name"`
	Source  string `json:"source"`
	ID      string `json:"id"`
	Path    string `json:"path"`
	Ref     string `json:"ref"`
	Update  bool   `json:"update"`
	Restore string `json:"restore"`
}

func Install() model.ToolDefinition {
	return tools.Deferred(tools.Define("install_skill", "安装技能供成员复用。安装后可 load_skill 阅读，可在 run_command 中用 $SKILLS_DIR/技能名 直接读取脚本。", map[string]any{
		"name":    tools.Text("安装已配置的本机库条目时提供技能名"),
		"source":  map[string]any{"type": "string", "enum": []string{"skills.sh", "github", "workspace"}, "description": "在线目录或工作区自建技能"},
		"id":      tools.Text("skills.sh 的 owner/repo/slug 或 域名/技能名，或 github 的 owner/repo"),
		"path":    tools.Text("仓库内技能目录，或自建技能目录，支持 $PERSONAL_DIR/ 和 $SHARED_DIR/ 前缀"),
		"ref":     tools.Text("仅 Git 仓库可指定版本，默认 HEAD"),
		"update":  map[string]any{"type": "boolean", "description": "更新同一来源的已安装版本"},
		"restore": tools.Text("恢复某个已保存的安装记录 ID"),
	}), "skill_packages", "从技能市场、GitHub、工作目录或本机库安装、更新及恢复技能。")
}

type LoadArgs struct {
	Name   string `json:"name"`
	File   string `json:"file"`
	Offset int    `json:"offset"`
	Limit  *int   `json:"limit"`
}

func Load() model.ToolDefinition {
	return tools.Define("load_skill", "按名称读取已启用技能的 SKILL.md 原文或包内参考文件。读目录可查看文件名。返回的 directory 是 run_command 可用的只读目录。", map[string]any{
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
	file, err := root.Open(a.File)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	// 页的位置按字符计算。只保留这一页，但需检查到文件末尾：
	// 若最后一个字节才暴露出它是二进制，第一页也应使用同一套 base64 坐标。
	var page strings.Builder
	reader := bufio.NewReader(file)
	total := 0
	for {
		ch, size, err := reader.ReadRune()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if ch == utf8.RuneError && size == 1 {
			return binaryPage(file, a, result)
		}
		if total >= a.Offset && (a.Limit == nil || total-a.Offset < *a.Limit) {
			page.WriteRune(ch)
		}
		total++
	}
	end, err := Page(a.Offset, a.Limit, total)
	if err != nil {
		return nil, err
	}
	result["content"], result["next_offset"], result["has_more"] = page.String(), end, end < total
	return result, nil
}

// 每三个源字节对应四个 base64 字符。只读取覆盖请求范围的完整编码组，
// 再去掉首尾多出来的字符，允许从组内任意位置续读，包括结尾的填充符。
func binaryPage(file *os.File, a LoadArgs, result map[string]any) (map[string]any, error) {
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	total := base64.StdEncoding.EncodedLen(int(info.Size()))
	end, err := Page(a.Offset, a.Limit, total)
	if err != nil {
		return nil, err
	}
	startByte := a.Offset / 4 * 3
	endByte := (end + 3) / 4 * 3
	var page strings.Builder
	encoder := base64.NewEncoder(base64.StdEncoding, &page)
	if _, err := io.Copy(encoder, io.NewSectionReader(file, int64(startByte), int64(endByte-startByte))); err != nil {
		return nil, err
	}
	if err := encoder.Close(); err != nil {
		return nil, err
	}
	start := a.Offset % 4
	stop := start + (end - a.Offset)
	if page.Len() < stop {
		return nil, io.ErrUnexpectedEOF
	}
	result["content"], result["encoding"] = page.String()[start:stop], "base64"
	result["next_offset"], result["has_more"] = end, end < total
	return result, nil
}
