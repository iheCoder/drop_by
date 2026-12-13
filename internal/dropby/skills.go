package dropby

import (
	"crypto/rand"
	"database/sql"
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
	// 数据目录中的实际子目录名可能与 SKILL.md 声明的技能名不同。
	directory string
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

// skills 是唯一对外入口。安装版本用相对链接，整份数据目录搬家后仍指向原版本。
// 用户主动登记的本机目录保留原位编辑语义，只在 skills 下增加同名入口。
func (s *Store) skillsDir() string {
	return filepath.Join(filepath.Dir(s.path), "skills")
}

func (s *Store) skillSource(spec string) string {
	if filepath.IsAbs(spec) {
		return spec
	}
	return filepath.Join(s.skillsDir(), spec)
}

// 在登记事务的最后一步切换链接。只替换自己登记的目标，绝不覆盖后来
// 手动放入的同名文件夹。若提交失败，调用方用返回的函数还原原入口。
func (s *Store) switchSkill(name, previous, next string) (func(), error) {
	base := s.skillsDir()
	if err := os.MkdirAll(base, 0700); err != nil {
		return nil, err
	}
	link := filepath.Join(base, name)
	old, err := os.Readlink(link)
	if (err != nil && !os.IsNotExist(err)) || (old != "" && old != previous) {
		return nil, fmt.Errorf("技能目录 %s 已被占用", link)
	}
	if old == next {
		return nil, nil
	}
	set := func(from, to string) error {
		if to == "" {
			return os.Remove(link)
		}
		if from == "" {
			return os.Symlink(to, link)
		}
		tmp := filepath.Join(base, ".link-"+rand.Text())
		if err := os.Symlink(to, tmp); err != nil {
			return err
		}
		defer os.Remove(tmp)
		return os.Rename(tmp, link)
	}
	if err := set(old, next); err != nil {
		return nil, err
	}
	return func() { _ = set(next, old) }, nil
}

func (s *Store) skillIndex() (skillIndex, error) {
	idx := skillIndex{entries: map[string]skillEntry{}}
	base, err := filepath.Abs(s.skillsDir())
	if err != nil {
		return idx, err
	}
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
			// 旧安装记录与本机登记使用绝对路径，仍可原地读取。
			link := filepath.Join(base, name)
			entry := skillEntry{Skill: discovery.Skill{Name: name, Root: dir}, managed: true, enabled: on}
			if target, err := os.Readlink(link); target == dir {
				entry.Root = link
			} else if !filepath.IsAbs(dir) || !os.IsNotExist(err) {
				// 系统登记的链接被替换，保留原记录，不能把后来放入的内容当成这一版本。
				entry.Root = link
				entry.issue = "技能入口缺失或已被替换，请检查目录或移除原登记"
			}
			idx.entries[name] = entry
		}
	}
	if err := rows.Err(); err != nil {
		return idx, err
	}
	// 先释放唯一的数据库连接，再读用户指定的目录。一个包损坏不影响其他技能。
	rows.Close()
	idx.scan(base, false, enabled)
	// 已登记的旧路径和缺失的目录也要保留，方便查看错误、移除登记。
	for name, entry := range idx.entries {
		if !entry.managed || entry.Description != "" || entry.issue != "" {
			continue
		}
		entry.inspect()
		idx.entries[name] = entry
	}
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

func (e *skillEntry) inspect() {
	skill, err := discovery.Inspect(e.Root)
	switch {
	case err != nil:
		e.issue = err.Error()
	case e.Name != "" && e.Name != skill.Name:
		e.issue = "技能已经改名为 " + skill.Name + "，请移除旧登记后重新导入"
	default:
		e.Skill = skill
	}
}

func (idx *skillIndex) scan(base string, library bool, enabled map[string]bool) {
	dirs, err := os.ReadDir(base)
	if err != nil && (library || !errors.Is(err, os.ErrNotExist)) {
		idx.issues = append(idx.issues, err.Error())
	}
	for _, dir := range dirs {
		// 手动放入、导入和下载的技能都从同一层读取，历史版本不参与扫描。
		if !library && dir.Name() == ".versions" {
			continue
		}
		path := filepath.Join(base, dir.Name())
		if current, ok := idx.entries[dir.Name()]; !library && ok && current.managed && current.Root == path {
			current.directory = dir.Name()
			if current.issue == "" {
				current.inspect()
			}
			idx.entries[dir.Name()] = current
			continue
		}
		if !dir.IsDir() {
			continue
		}
		skill, err := discovery.Inspect(path)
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
		idx.entries[skill.Name] = skillEntry{Skill: skill, directory: dir.Name(), enabled: !library && (!set || on), installable: library}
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
	return s.registerSkill("", 0, skill.Name, dir, nil)
}

// 本机导入和从配置库选择共用一条登记路径，成员安装时还需同事务写入回执。
func (s *Store) registerSkill(room string, revision int64, name, dir string, receipt func(*sql.Tx) error) error {
	var undo func()
	err := s.Guard(room, revision, func(tx *sql.Tx) error {
		res, err := tx.Exec(`INSERT INTO skill_settings(name,directory,enabled) VALUES(?,?,1)
			ON CONFLICT(name) DO UPDATE SET directory=excluded.directory,enabled=1 WHERE directory=''`, name, dir)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Errorf("技能 %s 已经登记", name)
		}
		if receipt != nil {
			if err := receipt(tx); err != nil {
				return err
			}
		}
		undo, err = s.switchSkill(name, "", dir)
		return err
	})
	if err != nil && undo != nil {
		undo()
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
		var undo func()
		err = s.Guard("", 0, func(tx *sql.Tx) error {
			var previous string
			if err := tx.QueryRow("DELETE FROM skill_settings WHERE name=? AND directory<>'' RETURNING directory", name).Scan(&previous); err != nil {
				return err
			}
			if target, _ := os.Readlink(filepath.Join(s.skillsDir(), name)); target != previous {
				return nil
			}
			var switchErr error
			undo, switchErr = s.switchSkill(name, previous, "")
			return switchErr
		})
		if err != nil && undo != nil {
			undo()
		}
	} else {
		_, err = s.db.Exec(`INSERT INTO skill_settings(name,enabled) VALUES(?,?)
			ON CONFLICT(name) DO UPDATE SET enabled=excluded.enabled`, name, *enabled)
	}
	return err
}
