package dropby

import (
	"log/slog"
	"strings"

	"drop_by/internal/dropby/tools/discovery"
)

// 只解析独立的 /名称。URL、文件路径和贴出来的代码不是用户在点名技能。
// 无匹配时仍然把完整消息交付给成员，不替换用户文字，也不挑一个近似技能。
func slashNames(text string) []string {
	var names []string
	var fence string
	for line := range strings.SplitSeq(text, "\n") {
		trim := strings.TrimLeft(line, " \t")
		if fence != "" {
			if strings.HasPrefix(trim, fence) {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(trim, "```") || strings.HasPrefix(trim, "~~~") {
			fence = trim[:len(trim)-len(strings.TrimLeft(trim, trim[:1]))]
			continue
		}
		code := false
		for word := range strings.FieldsSeq(line) {
			if !code && strings.HasPrefix(word, "/") {
				name := word[1:]
				if name != "" && !strings.ContainsAny(name, "/\\`") {
					names = append(names, name)
				}
			}
			for i, r := range word {
				if r == '`' && (i == 0 || word[i-1] != '`' && word[i-1] != '\\') {
					code = !code
				}
			}
		}
	}
	return names
}

func (s *Store) requestedSkills(body string) []requestedSkill {
	if !strings.Contains(body, "/") {
		return nil
	}
	names := slashNames(body)
	if len(names) == 0 {
		return nil
	}
	idx, err := s.skillIndex()
	if err != nil {
		slog.Warn("无法读取点名的技能", "error", err)
		return []requestedSkill{{Issue: "暂时无法读取技能目录"}}
	}
	seen := map[string]bool{}
	var selected []requestedSkill
	for _, name := range names {
		entry, exists := idx.entries[name]
		// 先匹配完整名称（名字本身可能有标点），再识别中文连续书写。
		if !exists {
			if i := strings.IndexAny(name, "，。！？；：、,!?;"); i >= 0 {
				name = name[:i]
			}
			name = strings.TrimSuffix(name, ".")
			entry, exists = idx.entries[name]
		}
		if !exists || seen[name] {
			continue
		}
		seen[name] = true
		item := requestedSkill{Name: name}
		if !entry.available() {
			item.Issue = "技能已停用或不可用"
		} else if result, err := entry.Read(discovery.LoadArgs{}); err != nil {
			slog.Warn("无法交付点名的技能", "name", name, "error", err)
			item.Issue = "技能读取失败"
		} else {
			item.Content, _ = result["content"].(string)
		}
		selected = append(selected, item)
	}
	return selected
}
