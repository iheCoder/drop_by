package dropby

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// 旧成果全部是 Markdown；增加一列即可保留旧版本、来源和原始正文。
// 不重新解释历史文本里的 HTML，只有新工具调用明确选择 HTML 才提供网页预览。
func (s *Store) initArtifacts() error {
	var exists int
	if err := s.db.QueryRow(`SELECT count(*) FROM pragma_table_info('artifacts') WHERE name='format'`).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		_, err := s.db.Exec(`ALTER TABLE artifacts ADD COLUMN format TEXT NOT NULL DEFAULT 'markdown'`)
		return err
	}
	return nil
}

// 把公开消息中已经引用的保存记录映射成成果卡。一次批量查询覆盖本页消息，
// 不依赖最近工具窗口；后续安静保存的新版本也不会悄悄替换历史分享的内容。
func (s *Store) attachMessageArtifacts(messages []Message) error {
	ids := make([]string, 0, len(messages))
	positions := map[string]int{}
	for i, message := range messages {
		if message.AuthorID == "user" || message.AuthorID == "system" || len(message.Evidence) == 0 {
			continue
		}
		ids = append(ids, message.ID)
		positions[message.ID] = i
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := s.db.Query(`SELECT DISTINCT m.id,a.id,coalesce(a.conversation_id,''),a.member_id,a.title,a.version,a.source_id,a.created_at,a.format
	FROM json_each(?) selected JOIN messages m ON m.id=selected.value
	JOIN json_each(m.evidence) evidence
	JOIN tool_runs t ON t.id=evidence.value AND (t.conversation_id=m.conversation_id OR t.member_id=m.author_id) AND t.status='succeeded' AND t.name='save_artifact'
	JOIN artifacts a ON a.id=json_extract(CASE WHEN json_valid(t.result) THEN t.result ELSE '{}' END,'$.artifact_id')
	AND a.version=json_extract(CASE WHEN json_valid(t.result) THEN t.result ELSE '{}' END,'$.version') AND (a.conversation_id=m.conversation_id OR a.member_id=m.author_id)
	ORDER BY m.seq,a.created_at,a.id,a.version`, asJSON(ids))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var messageID string
		var artifact Artifact
		if err := rows.Scan(&messageID, &artifact.ID, &artifact.ConversationID, &artifact.MemberID, &artifact.Title, &artifact.Version, &artifact.SourceID, &artifact.CreatedAt, &artifact.Format); err != nil {
			return err
		}
		messages[positions[messageID]].Artifacts = append(messages[positions[messageID]].Artifacts, artifact)
	}
	return rows.Err()
}

type artifactEdit struct {
	Old        string  `json:"old_text"`
	New        *string `json:"new_text"`
	Occurrence int     `json:"occurrence"`
}

// 所有替换先在内存里完成。任何一处定位失败都不写半份作品。
func applyArtifactEdits(content string, edits []artifactEdit) (string, error) {
	for i, e := range edits {
		if e.Old == "" || e.New == nil {
			return "", fmt.Errorf("第 %d 处需要 old_text 和 new_text", i+1)
		}
		n := strings.Count(content, e.Old)
		if e.Occurrence == 0 && n == 1 {
			e.Occurrence = 1
		}
		if e.Occurrence < 1 || e.Occurrence > n {
			return "", fmt.Errorf("第 %d 处原文匹配 %d 次，请核对原件或指定 occurrence", i+1, n)
		}
		start := 0
		for j := 1; j < e.Occurrence; j++ {
			start += strings.Index(content[start:], e.Old) + len(e.Old)
		}
		start += strings.Index(content[start:], e.Old)
		content = content[:start] + *e.New + content[start+len(e.Old):]
	}
	return content, nil
}

var errArtifactConflict = errors.New("作品已更新，原稿未覆盖，请核对最新内容")

// 归属、原稿版本和新版本写入在同一个事务内完成。真人只编辑所在聊天的共同作品。
func artifactBase(tx *sql.Tx, id, room, member string, version int) (Artifact, error) {
	var old Artifact
	err := tx.QueryRow(`SELECT coalesce(conversation_id,''),member_id,version,title,content,format FROM artifacts WHERE id=? ORDER BY version DESC LIMIT 1`, id).Scan(&old.ConversationID, &old.MemberID, &old.Version, &old.Title, &old.Content, &old.Format)
	if err == sql.ErrNoRows {
		return old, fmt.Errorf("找不到要修改的成果")
	}
	if err != nil {
		return old, err
	}
	if old.ConversationID != room || room == "" && old.MemberID != member {
		return old, fmt.Errorf("只能修改当前聊天的成果")
	}
	if version != old.Version {
		return old, fmt.Errorf("%w（最新版本 %d）", errArtifactConflict, old.Version)
	}
	return old, nil
}

func insertArtifact(tx *sql.Tx, a Artifact) error {
	_, err := tx.Exec(`INSERT INTO artifacts(id,version,conversation_id,member_id,title,content,source_id,created_at,format) VALUES(?,?,nullif(?,''),?,?,?,?,?,?)`, a.ID, a.Version, a.ConversationID, a.MemberID, a.Title, a.Content, a.SourceID, a.CreatedAt, a.Format)
	return err
}

// 恢复也追加版本，既不改旧引用，也不发送聊天消息或触发成员工作。
func (a *API) editArtifact(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Base    int     `json:"base_version"`
		Restore int     `json:"restore_version"`
		Content *string `json:"content"`
		Title   *string `json:"title"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil {
		respond(w, 400, map[string]string{"error": "无法读取作品修改"})
		return
	}
	room, id := r.PathValue("room"), r.PathValue("id")
	tx, err := a.engine.Store.db.BeginTx(r.Context(), nil)
	if err != nil {
		a.fail(w, err)
		return
	}
	defer tx.Rollback()
	old, err := artifactBase(tx, id, room, "user", in.Base)
	if err != nil {
		if errors.Is(err, errArtifactConflict) {
			respond(w, 409, map[string]string{"error": err.Error()})
			return
		}
		a.fail(w, err)
		return
	}
	next := old
	next.ID = id
	if in.Restore != 0 {
		err = tx.QueryRow(`SELECT title,content,format FROM artifacts WHERE id=? AND version=? AND conversation_id=?`, id, in.Restore, room).Scan(&next.Title, &next.Content, &next.Format)
		if err != nil {
			a.fail(w, err)
			return
		}
	} else {
		if old.Format != "markdown" {
			respond(w, 400, map[string]string{"error": "网页请通过标注反馈"})
			return
		}
		if in.Content != nil {
			next.Content = *in.Content
		}
		if in.Title != nil {
			next.Title = *in.Title
		}
	}
	if next != old {
		next.MemberID = "user"
		next.Version++
		next.CreatedAt = now()
		if err = insertArtifact(tx, next); err != nil {
			a.fail(w, err)
			return
		}
		if err = tx.Commit(); err != nil {
			a.fail(w, err)
			return
		}
		a.engine.Hub.Publish(room)
	}
	respond(w, 200, next)
}

func (t *Toolbox) saveArtifact(ctx context.Context, c Conversation, m Member, w Work, a Artifact, edits ...artifactEdit) (any, error) {
	newArtifact := a.ID == ""
	if newArtifact {
		a.ID = t.Store.ids.New("artifact")
	}
	a.ConversationID, a.MemberID, a.SourceID, a.CreatedAt = c.ID, m.ID, w.SourceID, now()
	err := t.Store.Guard(c.ID, c.Revision, func(tx *sql.Tx) error {
		if newArtifact {
			a.Version = 1
			if a.Format == "" {
				a.Format = "markdown"
			}
			if len(edits) > 0 {
				return fmt.Errorf("局部修改需要原作品 id")
			}
		} else {
			// 旧调用省略依据时只接受初稿，不能把迟到的整稿当成基于最新内容的修改。
			if a.Version == 0 {
				a.Version = 1
			}
			old, err := artifactBase(tx, a.ID, c.ID, m.ID, a.Version)
			if err != nil {
				return err
			}
			if a.Format == "" {
				a.Format = old.Format
			}
			if a.Title == "" {
				a.Title = old.Title
			}
			if len(edits) > 0 {
				if a.Content != "" {
					return fmt.Errorf("请提供完整 content 或局部 edits 其中一种")
				}
				a.Content, err = applyArtifactEdits(old.Content, edits)
				if err != nil {
					return err
				}
			}
			a.Version++
		}
		if strings.TrimSpace(a.Title) == "" || strings.TrimSpace(a.Content) == "" {
			return fmt.Errorf("成果需要有效标题和完整内容")
		}
		if a.Format != "markdown" && a.Format != "html" {
			return fmt.Errorf("成果格式只支持 markdown 或 html")
		}
		return insertArtifact(tx, a)
	})
	if err != nil {
		return nil, err
	}
	// 源码已经在工具参数和成果里保存。返回可验证的版本与入口即可，不把长 HTML
	// 再复制一遍塞进模型上下文；需要核对时可调用 recall。
	base := "/api/artifacts/" + a.ID
	result := map[string]any{"artifact_id": a.ID, "title": a.Title, "version": a.Version, "format": a.Format, "url": base, "download_url": base + "/download?version=" + strconv.Itoa(a.Version)}
	if a.Format == "html" {
		result["preview_url"] = base + "/preview?version=" + strconv.Itoa(a.Version)
	}
	return result, err
}

func (a *API) artifactVersion(w http.ResponseWriter, r *http.Request) (Artifact, bool) {
	version := 0
	if raw := r.URL.Query().Get("version"); raw != "" {
		var err error
		version, err = strconv.Atoi(raw)
		if err != nil || version < 1 {
			respond(w, http.StatusBadRequest, map[string]string{"error": "成果版本无效"})
			return Artifact{}, false
		}
	}
	var result Artifact
	err := a.engine.Store.db.QueryRow(`SELECT id,coalesce(conversation_id,''),member_id,title,content,version,source_id,created_at,format FROM artifacts WHERE id=? AND (?=0 OR version=?) ORDER BY version DESC LIMIT 1`, r.PathValue("id"), version, version).
		Scan(&result.ID, &result.ConversationID, &result.MemberID, &result.Title, &result.Content, &result.Version, &result.SourceID, &result.CreatedAt, &result.Format)
	if err == sql.ErrNoRows {
		respond(w, http.StatusNotFound, map[string]string{"error": "成果或版本不存在"})
		return Artifact{}, false
	}
	if err != nil {
		a.fail(w, err)
		return Artifact{}, false
	}
	return result, true
}

func (a *API) artifactPreview(w http.ResponseWriter, r *http.Request) {
	result, ok := a.artifactVersion(w, r)
	if !ok {
		return
	}
	if result.Format != "html" {
		respond(w, http.StatusUnsupportedMediaType, map[string]string{"error": "这个版本是 Markdown 成果"})
		return
	}
	// 只有打开 HTML 预览才运行该版本的原稿。作品与聊天同源，使用普通网页的
	// 资源加载行为；外站播放器可通过来源域识别嵌入方。
	w.Header().Del("Content-Security-Policy")
	w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	io.WriteString(w, result.Content)
}

func (a *API) artifactDownload(w http.ResponseWriter, r *http.Request) {
	result, ok := a.artifactVersion(w, r)
	if !ok {
		return
	}
	extension, contentType := ".md", "text/markdown; charset=utf-8"
	if result.Format == "html" {
		extension, contentType = ".html", "text/html; charset=utf-8"
	}
	// 文件名仅使用系统生成的 ID 和数字版本，不能把模型标题写进 HTTP 头。
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-v%d%s"`, result.ID, result.Version, extension))
	w.Header().Set("Content-Type", contentType)
	io.WriteString(w, result.Content)
}

// 个人作品先属于作者。发到群里的某一版成为共同材料，作者后来安静修改的版本
// 仍属于作者；不能因为公开过第一版就让同伴读到所有未发布草稿。
const visibleArtifactSQL = `(a.conversation_id=? OR a.member_id=? OR EXISTS(
 SELECT 1 FROM messages message JOIN json_each(message.evidence) evidence
 JOIN tool_runs run ON run.id=evidence.value AND run.name='save_artifact' AND run.status='succeeded'
 WHERE message.conversation_id=? AND message.author_id=a.member_id
 AND json_extract(CASE WHEN json_valid(run.result) THEN run.result ELSE '{}' END,'$.artifact_id')=a.id
 AND json_extract(CASE WHEN json_valid(run.result) THEN run.result ELSE '{}' END,'$.version')=a.version))`
