package dropby

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"drop_by/internal/dropby/tools/discovery"
	"drop_by/internal/shortid"
)

// 预览只接收 SKILL.md，不创建安装记录或临时目录。确认后才传整个文件夹。
func (a *API) uploadSkill(w http.ResponseWriter, r *http.Request) {
	result, err := a.readSkillUpload(r)
	if err != nil {
		respond(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	respond(w, http.StatusOK, result)
}

func (a *API) readSkillUpload(r *http.Request) (any, error) {
	reader, err := r.MultipartReader()
	if err != nil {
		return nil, err
	}
	if r.URL.Query().Get("preview") == "1" {
		file, err := reader.NextPart()
		if err != nil {
			return nil, err
		}
		skill, err := discovery.ReadMetadata(file)
		if err != nil {
			return nil, err
		}
		return map[string]string{"name": skill.Name, "description": skill.Description}, nil
	}

	// 直接流式写入尚未登记的版本目录，不在内存中组装整个包。
	i := installation{ID: shortid.Random("pkg"), Kind: "skill", Source: "local"}
	i.Version = i.ID
	i.spec = filepath.Join(".versions", i.ID)
	dest := a.engine.Store.skillSource(i.spec)
	if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
		return nil, err
	}
	if err := os.Mkdir(dest, 0700); err != nil {
		return nil, err
	}
	defer func() {
		if !i.Active {
			_ = os.RemoveAll(dest)
		}
	}()
	root, err := os.OpenRoot(dest)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}

		// 浏览器和 multipart 都可能处理 filename，只用编码后的字段名传相对路径。
		// 每个文件必须属于同一个顶层文件夹，目录层次及二进制内容原样保存。
		rel, err := url.PathUnescape(part.FormName())
		folder, name, ok := strings.Cut(rel, "/")
		if err != nil || !ok || !fs.ValidPath(rel) || !filepath.IsLocal(rel) || strings.Contains(rel, "\\") {
			return nil, errors.New("技能文件路径无效")
		}
		if i.Origin == "" {
			i.Origin = folder
		}
		if folder != i.Origin {
			return nil, errors.New("请一次导入一个技能文件夹")
		}
		if err := root.MkdirAll(filepath.Dir(name), 0700); err != nil {
			return nil, err
		}
		file, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return nil, fmt.Errorf("无法创建 %s：%w", name, err)
		}
		_, copyErr := io.Copy(file, part)
		closeErr := file.Close()
		if err := errors.Join(copyErr, closeErr); err != nil {
			return nil, fmt.Errorf("无法保存 %s：%w", name, err)
		}
	}
	if _, err := root.Stat("SKILL.md"); errors.Is(err, fs.ErrNotExist) {
		return nil, errors.New("这个文件夹中没有找到 SKILL.md")
	}
	i.CreatedAt = now()
	u := toolUse{ctx: r.Context(), box: a.engine.Tools}
	return u.registerSkill(&i, false, false)
}
