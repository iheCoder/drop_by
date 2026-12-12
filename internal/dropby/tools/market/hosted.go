package market

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
)

// skills.sh 把官网发布的技能记为 域名/技能名。不能把缺少技能名的
// owner/repo 当作官网地址，也不能把用户名、端口等当作域名的一部分。
var siteDomain = regexp.MustCompile(`(?i)^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z]([a-z0-9-]*[a-z0-9])?$`)

func HostedID(id string) bool {
	host, slug, ok := strings.Cut(id, "/")
	return ok && siteDomain.MatchString(host) && fs.ValidPath(slug) && slug != "." && !strings.ContainsAny(slug, `/\`)
}

// 预览只访问市场。官网条目的详情页比其公开 ID 多一层 site。
func SkillURL(id string) string {
	if HostedID(id) {
		id = "site/" + id
	} else if !fs.ValidPath(id) || strings.Count(id, "/") != 2 {
		return ""
	}
	link := url.URL{Scheme: "https", Host: "skills.sh", Path: "/" + id}
	return link.String()
}

// DownloadHosted 只在安装时读取发布方的清单，按原目录保存选中技能的所有文件。
// 调用方提供独立的安装目录，失败时由安装事务一起清理。
func DownloadHosted(ctx context.Context, id, dest string) (string, error) {
	if !HostedID(id) {
		return "", fmt.Errorf("官网技能需要 域名/技能名")
	}
	host, slug, _ := strings.Cut(id, "/")
	get := func(file string) ([]byte, error) {
		link := url.URL{Scheme: "https", Host: host, Path: "/.well-known/skills/" + file}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, link.String(), nil)
		if err != nil {
			return nil, err
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("下载 %s 失败，HTTP %s", link.String(), resp.Status)
		}
		return io.ReadAll(resp.Body)
	}
	data, err := get("index.json")
	if err != nil {
		return "", err
	}
	var index struct {
		Skills []struct {
			Name  string
			Files []string
		}
	}
	if err := json.Unmarshal(data, &index); err != nil {
		return "", fmt.Errorf("%s 官网技能清单无效：%w", host, err)
	}
	var files []string
	for _, skill := range index.Skills {
		if skill.Name == slug {
			files = skill.Files
			break
		}
	}
	if !slices.Contains(files, "SKILL.md") {
		return "", fmt.Errorf("官网清单未列出 %s 的 SKILL.md", id)
	}
	if err := os.MkdirAll(dest, 0700); err != nil {
		return "", err
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return "", err
	}
	defer root.Close()

	// 官网没有 Git 提交号。对路径和完整内容逐项取摘要，清单顺序不影响版本。
	slices.Sort(files)
	hash := sha256.New()
	for _, file := range files {
		if !fs.ValidPath(file) || file == "." || strings.Contains(file, `\`) {
			return "", fmt.Errorf("%s 清单中的文件路径无效 %q", id, file)
		}
		body, err := get(slug + "/" + file)
		if err != nil {
			return "", err
		}
		if err := root.MkdirAll(path.Dir(file), 0700); err != nil {
			return "", err
		}
		if err := root.WriteFile(file, body, 0600); err != nil {
			return "", err
		}
		fmt.Fprintf(hash, "%q %x\n", file, sha256.Sum256(body))
	}
	return fmt.Sprintf("sha256:%x", hash.Sum(nil)), nil
}
