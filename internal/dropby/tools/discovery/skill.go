// Package discovery 处理能力目录中的技能文件和检索。成员身份和工具可用范围由宿主决定。
package discovery

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
)

// 只索引提供者声明的检索信息。其他元数据连同原始换行保留在 SKILL.md 中，
// 真正选中时才读正文。依赖说明不负责给成员授予工具权限。
type Skill struct {
	Name         string       `yaml:"name"`
	Description  string       `yaml:"description"`
	Aliases      searchLabels `yaml:"aliases"`
	Dependencies searchLabels `yaml:"dependencies"`
	Root         string       `yaml:"-"`
}

// 可选检索字段仅提取字符串或字符串列表。其他扩展格式随原文交付，
// 不让第三方自定义的元数据阻止技能进入目录。
type searchLabels []string

func (labels *searchLabels) UnmarshalYAML(n *yaml.Node) error {
	switch n.Kind {
	case yaml.ScalarNode:
		if n.Tag == "!!str" {
			*labels = []string{n.Value}
		}
	case yaml.SequenceNode:
		for _, item := range n.Content {
			if item.Tag == "!!str" {
				*labels = append(*labels, item.Value)
			}
		}
	}
	return nil
}

func Inspect(dir string) (Skill, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return Skill{}, err
	}
	defer root.Close()
	info, err := root.Stat("SKILL.md")
	if err != nil {
		return Skill{}, err
	}
	if !info.Mode().IsRegular() {
		return Skill{}, errors.New("SKILL.md 需要是普通文件")
	}
	file, err := root.Open("SKILL.md")
	if err != nil {
		return Skill{}, err
	}
	defer file.Close()
	s, err := ReadMetadata(file)
	s.Root = dir
	return s, err
}

// ReadMetadata 供导入预览和实际安装共用，避免两套 YAML 解析规则。
func ReadMetadata(file io.Reader) (Skill, error) {
	in := bufio.NewReader(file)
	first, err := in.ReadString('\n')
	if err != nil || strings.TrimSpace(strings.TrimPrefix(first, "\uFEFF")) != "---" {
		return Skill{}, errors.New("SKILL.md 开头需要由 --- 包围的 YAML 信息")
	}
	var header strings.Builder
	for {
		line, err := in.ReadString('\n')
		if strings.TrimRight(line, " \t\r\n") == "---" {
			break
		}
		if err != nil {
			return Skill{}, errors.New("SKILL.md 的 YAML 缺少结束行 ---")
		}
		header.WriteString(line)
	}
	var s Skill
	if err := yaml.Unmarshal([]byte(header.String()), &s); err != nil {
		return Skill{}, fmt.Errorf("SKILL.md 的 YAML 无效：%w", err)
	}
	// 同一名称也用于 /name 和 HTTP 路径，避免把文件路径误识别为技能。
	if s.Name == "" || s.Name == "." || s.Name == ".." || strings.ContainsAny(s.Name, "/\\") || strings.IndexFunc(s.Name, unicode.IsSpace) >= 0 {
		return Skill{}, errors.New("技能需要可用 / 指定的 name，不能包含空白或路径分隔符")
	}
	if strings.TrimSpace(s.Description) == "" {
		return Skill{}, errors.New("技能缺少 description")
	}
	return s, nil
}

func Directory(path string) (string, error) {
	if path == "" {
		return "", errors.New("请选择一个技能目录或 SKILL.md")
	}
	if strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		path = filepath.Join(home, path[2:])
	}
	if filepath.Base(path) == "SKILL.md" {
		path = filepath.Dir(path)
	}
	return filepath.Abs(path)
}
