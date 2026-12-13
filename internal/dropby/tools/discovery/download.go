package discovery

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"

	"drop_by/internal/dropby/tools/market"
)

// skills.sh 只负责定位项目。官网按文件清单下载，GitHub 一次下载同一提交
// 的整棵树，从中选出实际包，避免正文和脚本碰巧来自更新前后的两个不同版本。
func (a InstallArgs) Download(ctx context.Context, dest string) (string, error) {
	parts := strings.Split(a.ID, "/")
	var slug string
	switch a.Source {
	case "skills.sh":
		if market.HostedID(a.ID) {
			if a.Path != "" || a.Ref != "" {
				return "", fmt.Errorf("官网技能按发布方清单安装，不支持仓库参数 path 或 ref")
			}
			return market.DownloadHosted(ctx, a.ID, dest)
		}
		if len(parts) != 3 || parts[2] == "" {
			return "", fmt.Errorf("skills.sh 需要 owner/repo/slug 或 域名/技能名")
		}
		slug = parts[2]
	case "github":
		if len(parts) != 2 {
			return "", fmt.Errorf("github 需要 owner/repo")
		}
	default:
		return "", fmt.Errorf("找不到安装来源 %q", a.Source)
	}
	ref := a.Ref
	if ref == "" {
		ref = "HEAD"
	}
	endpoint := "https://codeload.github.com/" + url.PathEscape(parts[0]) + "/" + url.PathEscape(parts[1]) + "/zip/" + url.PathEscape(ref)
	req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("下载 %s 失败，HTTP %s", a.ID, resp.Status)
	}
	// 下载和展开都在数据目录内。打开后即可去掉临时文件名，意外退出也不留整仓压缩包。
	f, err := os.CreateTemp(filepath.Dir(dest), ".download-*.zip")
	if err != nil {
		return "", err
	}
	defer f.Close()
	if err := os.Remove(f.Name()); err != nil {
		return "", err
	}
	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(f, hash), resp.Body)
	if err != nil {
		return "", err
	}
	z, err := zip.NewReader(f, size)
	if err != nil {
		return "", err
	}
	version := z.Comment
	if version == "" {
		version = fmt.Sprintf("sha256:%x", hash.Sum(nil))
	}
	// GitHub 在 ZIP 内额外加了一层仓库名与版本。报错给出的可选 path
	// 必须能原样用于下一次安装，只有解包时才带上这一层。
	var dirs []string
	var archiveDir string
	matches := 0
	for _, file := range z.File {
		if path.Base(file.Name) != "SKILL.md" {
			continue
		}
		_, rel, ok := strings.Cut(file.Name, "/")
		if !ok || !fs.ValidPath(rel) {
			continue
		}
		dir := path.Dir(rel)
		// 市场 ID 先决定候选。path 只能缩小范围，不能把另一个包
		// 以原 ID 登记。直接指定 GitHub 仓库时所有目录仍可选择。
		if slug != "" && path.Base(dir) != slug {
			// 有的目录按分类命名，市场使用的是 YAML 里的正式名称。
			r, err := file.Open()
			if err != nil {
				return "", err
			}
			info, parseErr := ReadMetadata(r)
			r.Close()
			if parseErr != nil || info.Name != slug {
				continue
			}
		}
		dirs = append(dirs, dir)
		if a.Path != "" && dir != path.Clean(a.Path) {
			continue
		}
		archiveDir = path.Dir(file.Name)
		matches++
	}
	if len(dirs) == 0 {
		return "", fmt.Errorf("所选仓库版本中没有匹配 %q 的 SKILL.md", a.ID)
	}
	if matches == 0 && a.Path != "" {
		return "", fmt.Errorf("目录 %q 不匹配 %q，请从这些目录中选择 path %q", a.Path, a.ID, dirs)
	}
	if matches != 1 {
		return "", fmt.Errorf("找到 %d 个匹配的 SKILL.md，请选择仓库内的技能目录 path，可选目录 %q", matches, dirs)
	}
	tree, err := fs.Sub(z, archiveDir)
	if err != nil {
		return "", err
	}
	return version, os.CopyFS(dest, tree)
}
