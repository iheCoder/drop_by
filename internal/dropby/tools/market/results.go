package market

import (
	"encoding/json"
	"fmt"
	"net/url"
)

// 只提取浏览目录需要的字段，安装或核对资料时仍可读取 Result.Raw。
// 列表缺失和服务明确返回 [] 含义不同，前者不能当作搜索无匹配。
func (r *Result) parse(q Query) error {
	switch q.Source {
	case "skills.sh":
		var page struct {
			Skills []struct {
				ID, Name, Description, Source, SkillID string
				Installs                               int64
			}
		}
		if err := json.Unmarshal(r.Raw, &page); err != nil {
			return err
		}
		if page.Skills == nil {
			return fmt.Errorf("缺少 skills")
		}
		first := min(q.Offset, len(page.Skills))
		end := min(first+q.Limit, len(page.Skills))
		for _, s := range page.Skills[first:end] {
			id := s.ID
			if s.Source != "" && s.SkillID != "" {
				id = s.Source + "/" + s.SkillID
			}
			r.Items = append(r.Items, Item{Source: q.Source, ID: id, Name: s.Name, Description: s.Description, URL: "https://skills.sh/" + id, Installs: s.Installs})
		}
		r.HasMore = end < len(page.Skills)
		if q.Offset > 0 {
			r.Warning = "skills.sh 依靠扩大结果窗口翻页，服务重新排序时可能出现重复或遗漏"
		}
	case "mcp":
		var page struct {
			Servers []struct {
				Server struct {
					Name, Description, Version string
					Packages, Remotes          []json.RawMessage
				}
				Meta map[string]struct{ Status string } `json:"_meta"`
			}
			Metadata struct{ NextCursor string }
		}
		if err := json.Unmarshal(r.Raw, &page); err != nil {
			return err
		}
		if page.Servers == nil {
			return fmt.Errorf("缺少 servers")
		}
		for _, entry := range page.Servers {
			s := entry.Server
			link := "https://registry.modelcontextprotocol.io/v0.1/servers/" + url.PathEscape(s.Name) + "/versions/" + url.PathEscape(s.Version)
			r.Items = append(r.Items, Item{Source: q.Source, ID: s.Name, Name: s.Name, Description: s.Description, URL: link, Version: s.Version,
				Status: entry.Meta["io.modelcontextprotocol.registry/official"].Status, Packages: s.Packages, Remotes: s.Remotes})
		}
		r.NextCursor = page.Metadata.NextCursor
		r.HasMore = r.NextCursor != ""
	case "github":
		var page struct {
			Total      int  `json:"total_count"`
			Incomplete bool `json:"incomplete_results"`
			Items      []struct {
				Name, Description string
				FullName          string `json:"full_name"`
				URL               string `json:"html_url"`
				Stars             int64  `json:"stargazers_count"`
			}
		}
		if err := json.Unmarshal(r.Raw, &page); err != nil {
			return err
		}
		if page.Items == nil {
			return fmt.Errorf("缺少 items")
		}
		// GitHub 只支持整页。中途切换页长时跳过已经读过的部分，
		// 下一次仍从实际交付的位置继续，不会跨过两页之间的结果。
		skip := min(q.Offset%q.Limit, len(page.Items))
		for _, repo := range page.Items[skip:] {
			r.Items = append(r.Items, Item{Source: q.Source, ID: repo.FullName, Name: repo.Name, Description: repo.Description, URL: repo.URL, Stars: repo.Stars})
		}
		r.HasMore = len(r.Items) > 0 && q.Offset+len(r.Items) < min(page.Total, 1000)
		if page.Incomplete {
			r.Warning = "GitHub 提示本次搜索结果不完整"
		}
	case "npm":
		var page struct {
			Total   int
			Objects []struct {
				Package struct {
					Name, Description, Version string
					Links                      struct{ NPM string }
				}
			}
		}
		if err := json.Unmarshal(r.Raw, &page); err != nil {
			return err
		}
		if page.Objects == nil {
			return fmt.Errorf("缺少 objects")
		}
		for _, entry := range page.Objects {
			p := entry.Package
			r.Items = append(r.Items, Item{Source: q.Source, ID: p.Name, Name: p.Name, Description: p.Description, URL: p.Links.NPM, Version: p.Version})
		}
		r.HasMore = len(r.Items) > 0 && q.Offset+len(r.Items) < page.Total
	case "pypi":
		var pkg struct {
			Info struct {
				Name, Summary, Version string
				URL                    string `json:"project_url"`
			}
		}
		if err := json.Unmarshal(r.Raw, &pkg); err != nil {
			return err
		}
		p := pkg.Info
		r.Items = append(r.Items, Item{Source: q.Source, ID: p.Name, Name: p.Name, Description: p.Summary, URL: p.URL, Version: p.Version})
	}
	for _, item := range r.Items {
		if item.ID == "" {
			return fmt.Errorf("缺少条目标识")
		}
	}
	if q.Source != "mcp" && q.Source != "pypi" {
		r.NextOffset = q.Offset + len(r.Items)
	}
	return nil
}
