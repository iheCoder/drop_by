package dropby

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"drop_by/internal/dropby/tools/discovery"
)

// settings 只保存本机登记和开关。自动目录没有开关时随文件生效，
// 外部目录保留登记时的名字，防止文件改名后 /旧名 悄悄指向另一项能力。
type skillEntry struct {
	discovery.Skill
	enabled, managed, installable bool
	issue                         string
}

func (e skillEntry) available() bool { return e.enabled && e.issue == "" }

type skillIndex struct {
	entries map[string]skillEntry
	issues  []string
}

func (index skillIndex) names() []string {
	names := make([]string, 0, len(index.entries))
	for name := range index.entries {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func (s *Store) skillIndex() (skillIndex, error) {
	idx := skillIndex{entries: map[string]skillEntry{}}
	rows, err := s.db.Query("SELECT name,directory,enabled FROM skill_settings")
	if err != nil {
		return idx, err
	}
	enabled := map[string]bool{}
	defer rows.Close()
	for rows.Next() {
		var name, dir string
		var on bool
		if err := rows.Scan(&name, &dir, &on); err != nil {
			return idx, err
		}
		enabled[name] = on
		if dir != "" {
			idx.entries[name] = skillEntry{Skill: discovery.Skill{Name: name, Root: dir}, managed: true, enabled: on}
		}
	}
	if err := rows.Err(); err != nil {
		return idx, err
	}
	// 先释放唯一的数据库连接，再读用户指定的目录。一个包损坏不影响其他技能。
	rows.Close()
	for name, entry := range idx.entries {
		skill, err := discovery.Inspect(entry.Root)
		switch {
		case err != nil:
			entry.issue = err.Error()
		case skill.Name != name:
			entry.issue = "技能已经改名为 " + skill.Name + "，请移除旧登记后重新导入"
		default:
			entry.Skill = skill
		}
		idx.entries[name] = entry
	}
	base, err := filepath.Abs(filepath.Join(filepath.Dir(s.path), "skills"))
	if err != nil {
		return idx, err
	}
	idx.scan(base, false, enabled)
	return idx, nil
}

// 技能库是用户指定的可安装来源。已登记（含已停用）的名字不允许由库覆盖。
// 查找和安装前都重新扫描，成员不能传入任意主机路径。
func (t *Toolbox) discoverSkills() (skillIndex, error) {
	idx, err := t.Store.skillIndex()
	if err != nil || t.Config.Capabilities.SkillLibrary == "" {
		return idx, err
	}
	base, err := discovery.Directory(t.Config.Capabilities.SkillLibrary)
	if err != nil {
		return idx, err
	}
	idx.scan(base, true, nil)
	return idx, nil
}

func (idx *skillIndex) scan(base string, library bool, enabled map[string]bool) {
	dirs, err := os.ReadDir(base)
	if err != nil && (library || !errors.Is(err, os.ErrNotExist)) {
		idx.issues = append(idx.issues, err.Error())
	}
	for _, dir := range dirs {
		if !dir.IsDir() {
			continue
		}
		skill, err := discovery.Inspect(filepath.Join(base, dir.Name()))
		if err != nil {
			idx.issues = append(idx.issues, dir.Name()+"："+err.Error())
			continue
		}
		if existing, ok := idx.entries[skill.Name]; ok {
			if library && !existing.installable {
				continue
			}
			existing.issue = fmt.Sprintf("技能 %s 重名，另一个目录为 %s", skill.Name, skill.Root)
			idx.entries[skill.Name] = existing
			continue
		}
		on, set := enabled[skill.Name]
		idx.entries[skill.Name] = skillEntry{Skill: skill, enabled: !library && (!set || on), installable: library}
	}
}

func (s *Store) importSkill(path string) error {
	dir, err := discovery.Directory(strings.TrimSpace(path))
	if err != nil {
		return err
	}
	skill, err := discovery.Inspect(dir)
	if err != nil {
		return err
	}
	idx, err := s.skillIndex()
	if err != nil {
		return err
	}
	if existing, ok := idx.entries[skill.Name]; ok {
		return fmt.Errorf("技能 %s 已存在于 %s", skill.Name, existing.Root)
	}
	res, err := s.db.Exec(`INSERT INTO skill_settings(name,directory,enabled) VALUES(?,?,1)
		ON CONFLICT(name) DO UPDATE SET directory=excluded.directory,enabled=1 WHERE directory=''`, skill.Name, dir)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return fmt.Errorf("技能 %s 已经登记", skill.Name)
	}
	return err
}

func (s *Store) changeSkill(name string, enabled *bool) error {
	idx, err := s.skillIndex()
	if err != nil {
		return err
	}
	entry, ok := idx.entries[name]
	if !ok {
		return errors.New("技能不存在")
	}
	if enabled == nil {
		if !entry.managed {
			return errors.New("自动发现的技能可以停用，原文件由本机目录管理")
		}
		_, err = s.db.Exec("DELETE FROM skill_settings WHERE name=? AND directory<>''", name)
	} else {
		_, err = s.db.Exec(`INSERT INTO skill_settings(name,enabled) VALUES(?,?)
			ON CONFLICT(name) DO UPDATE SET enabled=excluded.enabled`, name, *enabled)
	}
	return err
}
