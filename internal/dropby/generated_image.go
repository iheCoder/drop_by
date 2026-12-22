package dropby

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	imgtool "drop_by/internal/dropby/tools/image"
)

type storedGeneratedImage struct {
	RunID          string
	Position       int
	MIME           string
	Width          int
	Height         int
	SizeBytes      int64
	Data           []byte
	EditState      string
	Provider       string
	Model          string
	MemberID       string
	ConversationID string
}

type generatedImageRef struct {
	RunID    string
	Position int
	URL      string
}

func generatedImageURL(runID string, pos int) string {
	return "/api/generated-images/" + url.PathEscape(runID) + "/" + strconv.Itoa(pos)
}

var generatedImagePathRE = regexp.MustCompile(`/api/generated-images/(tool_[a-zA-Z0-9_-]+)/(\d+)`)
var chatImagePathRE = regexp.MustCompile(`/api/(?:chat-images/([^/\s)"'>]+)|conversations/[^/\s)"'>]+/messages/([^/\s)"'>]+)/images)/(\d+)`)

func parseGeneratedImageURL(raw string) (string, int, bool) {
	u, err := url.ParseRequestURI(strings.TrimSpace(raw))
	if err != nil || u.IsAbs() {
		return "", 0, false
	}
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	if len(parts) != 4 || parts[0] != "api" || parts[1] != "generated-images" || !strings.HasPrefix(parts[2], "tool_") {
		return "", 0, false
	}
	pos, err := strconv.Atoi(parts[3])
	if err != nil || pos < 0 {
		return "", 0, false
	}
	return parts[2], pos, true
}

func extractGeneratedImageRefs(text string) []generatedImageRef {
	matches := generatedImagePathRE.FindAllStringSubmatch(text, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(matches))
	refs := make([]generatedImageRef, 0, len(matches))
	for _, m := range matches {
		pos, err := strconv.Atoi(m[2])
		if err != nil || pos < 0 {
			continue
		}
		path := m[0]
		if seen[path] {
			continue
		}
		seen[path] = true
		refs = append(refs, generatedImageRef{RunID: m[1], Position: pos, URL: path})
	}
	return refs
}

func insertGeneratedImages(tx *sql.Tx, runID, provider, modelName, createdAt string, images []imgtool.GeneratedImage) error {
	for _, im := range images {
		if _, err := tx.Exec(`INSERT INTO generated_images(run_id,position,mime,width,height,size_bytes,data,encrypted_edit_state,provider,model,created_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
			runID, im.Position, im.MIME, im.Width, im.Height, len(im.Data), im.Data, im.EncryptedEditState, provider, modelName, createdAt); err != nil {
			return err
		}
	}
	return nil
}

// loadGeneratedImage 读取生成图原件。memberID 为空表示本机真人通过 HTTP 查看；
// 非空时仅允许原作者读取，或由原作者/真人在对方参与的聊天消息或已分享作品中公开该图地址后放行。
func (s *Store) loadGeneratedImage(ctx context.Context, runID string, pos int, memberID string) (storedGeneratedImage, error) {
	var out storedGeneratedImage
	imgURL := generatedImageURL(runID, pos)
	err := s.db.QueryRowContext(ctx, `SELECT g.run_id,g.position,g.mime,g.width,g.height,g.size_bytes,g.data,
		g.encrypted_edit_state,g.provider,g.model,t.member_id,t.conversation_id
		FROM generated_images g
		JOIN tool_runs t ON t.id=g.run_id
		WHERE g.run_id=?1 AND g.position=?2 AND t.name='generate_image' AND t.status='succeeded'
		AND (?3='' OR t.member_id=?3 OR EXISTS(
			SELECT 1 FROM participants p WHERE p.member_id=?3 AND (
				EXISTS(SELECT 1 FROM messages m WHERE m.conversation_id=p.conversation_id AND m.author_id IN (t.member_id,'user') AND instr(m.body,?4)>0)
				OR EXISTS(
					SELECT 1 FROM messages m
					JOIN json_each(m.evidence) ev
					JOIN tool_runs sr ON sr.id=ev.value AND sr.name='save_artifact' AND sr.status='succeeded'
					JOIN artifacts a ON a.id=json_extract(CASE WHEN json_valid(sr.result) THEN sr.result ELSE '{}' END,'$.artifact_id')
						AND a.version=json_extract(CASE WHEN json_valid(sr.result) THEN sr.result ELSE '{}' END,'$.version')
					WHERE m.conversation_id=p.conversation_id AND m.author_id IN (t.member_id,'user') AND instr(a.content,?4)>0
				)
			)
		))`, runID, pos, memberID, imgURL).Scan(
		&out.RunID, &out.Position, &out.MIME, &out.Width, &out.Height, &out.SizeBytes,
		&out.Data, &out.EditState, &out.Provider, &out.Model, &out.MemberID, &out.ConversationID,
	)
	return out, err
}

// loadGeneratedImageForMessage 核对聊天消息正文中引用的生成图是否对当前房间合法可见，
// 防止他人仅凭猜测 URL 拼接到消息里读取原作者尚未公开的草图。
func (s *Store) loadGeneratedImageForMessage(ctx context.Context, roomID, msgAuthor, runID string, pos int) (storedGeneratedImage, error) {
	var out storedGeneratedImage
	imgURL := generatedImageURL(runID, pos)
	err := s.db.QueryRowContext(ctx, `SELECT g.run_id,g.position,g.mime,g.width,g.height,g.size_bytes,g.data,
		g.encrypted_edit_state,g.provider,g.model,t.member_id,t.conversation_id
		FROM generated_images g
		JOIN tool_runs t ON t.id=g.run_id
		WHERE g.run_id=?1 AND g.position=?2 AND t.name='generate_image' AND t.status='succeeded'
		AND (?3='user' OR t.member_id=?3 OR (?2>=0 AND ?4!='' AND (
			EXISTS(SELECT 1 FROM messages m WHERE m.conversation_id=?4 AND m.author_id IN (t.member_id,'user') AND instr(m.body,?5)>0)
			OR EXISTS(
				SELECT 1 FROM messages m
				JOIN json_each(m.evidence) ev
				JOIN tool_runs sr ON sr.id=ev.value AND sr.name='save_artifact' AND sr.status='succeeded'
				JOIN artifacts a ON a.id=json_extract(CASE WHEN json_valid(sr.result) THEN sr.result ELSE '{}' END,'$.artifact_id')
					AND a.version=json_extract(CASE WHEN json_valid(sr.result) THEN sr.result ELSE '{}' END,'$.version')
				WHERE m.conversation_id=?4 AND m.author_id IN (t.member_id,'user') AND instr(a.content,?5)>0
			)
		)))`, runID, pos, msgAuthor, roomID, imgURL).Scan(
		&out.RunID, &out.Position, &out.MIME, &out.Width, &out.Height, &out.SizeBytes,
		&out.Data, &out.EditState, &out.Provider, &out.Model, &out.MemberID, &out.ConversationID,
	)
	return out, err
}

// loadGeneratedImagesForRun 按位置顺序读取某次生图调用中对 memberID 可见的全部原件。
func (s *Store) loadGeneratedImagesForRun(ctx context.Context, runID, memberID string) ([]storedGeneratedImage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT position FROM generated_images WHERE run_id=? ORDER BY position`, runID)
	if err != nil {
		return nil, err
	}
	var positions []int
	for rows.Next() {
		var p int
		if err := rows.Scan(&p); err != nil {
			rows.Close()
			return nil, err
		}
		positions = append(positions, p)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	out := make([]storedGeneratedImage, 0, len(positions))
	for _, p := range positions {
		im, err := s.loadGeneratedImage(ctx, runID, p, memberID)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, im)
	}
	return out, nil
}

// generatedImageRunVisibleTo 判断某次 generate_image 调用记录是否已向 memberID 公开。
// 未发进消息或已分享作品的安静草稿只属于作者本人，不能被同伴经由 external_recall 偷读。
func (s *Store) generatedImageRunVisibleTo(runID, authorID, memberID string) bool {
	if memberID == "" || authorID == memberID {
		return true
	}
	prefix := "/api/generated-images/" + url.PathEscape(runID) + "/"
	var visible bool
	err := s.db.QueryRow(`SELECT EXISTS(
		SELECT 1 FROM participants p WHERE p.member_id=?1 AND (
			EXISTS(SELECT 1 FROM messages m WHERE m.conversation_id=p.conversation_id AND m.author_id IN (?3,'user') AND instr(m.body,?2)>0)
			OR EXISTS(
				SELECT 1 FROM messages m
				JOIN json_each(m.evidence) ev
				JOIN tool_runs sr ON sr.id=ev.value AND sr.name='save_artifact' AND sr.status='succeeded'
				JOIN artifacts a ON a.id=json_extract(CASE WHEN json_valid(sr.result) THEN sr.result ELSE '{}' END,'$.artifact_id')
					AND a.version=json_extract(CASE WHEN json_valid(sr.result) THEN sr.result ELSE '{}' END,'$.version')
				WHERE m.conversation_id=p.conversation_id AND m.author_id IN (?3,'user') AND instr(a.content,?2)>0
			)
		)
	)`, memberID, prefix, authorID).Scan(&visible)
	return err == nil && visible
}

func (a *API) generatedImage(w http.ResponseWriter, r *http.Request) {
	runID := r.PathValue("run")
	pos, err := strconv.Atoi(r.PathValue("position"))
	if !strings.HasPrefix(runID, "tool_") || err != nil || pos < 0 {
		http.NotFound(w, r)
		return
	}
	img, err := a.engine.Store.loadGeneratedImage(r.Context(), runID, pos, "")
	if err == sql.ErrNoRows {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		a.fail(w, err)
		return
	}
	switch img.MIME {
	case "image/png", "image/jpeg", "image/webp":
		w.Header().Set("Content-Type", img.MIME)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "private, max-age=3600")
	default:
		attachmentHeaders(w, fmt.Sprintf("%s_%d", img.RunID, img.Position))
	}
	_, _ = w.Write(img.Data)
}
