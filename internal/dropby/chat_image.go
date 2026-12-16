package dropby

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"strings"
)

const maxChatImageBytes = 8 << 20
const maxChatMessageBytes = 24 << 20

type ChatImage struct {
	URL    string `json:"url"`
	Name   string `json:"name"`
	MIME   string `json:"mime"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

// 发起者只填写卡片内容；若要先接一条，由服务端用本条消息的作者署名。
type incomingChatCard struct {
	Kind       string   `json:"kind"`
	Options    []string `json:"options"`
	Reveal     string   `json:"reveal"`
	FirstEntry string   `json:"first_entry"`
}

type incomingChatMessage struct {
	Whiteboards   []string          `json:"whiteboards,omitempty"`
	Card          *incomingChatCard `json:"card,omitempty"`
	Body          string            `json:"body"`
	ReplyTo       string            `json:"reply_to"`
	Mentions      []string          `json:"mentions"`
	ArtifactQuote *ArtifactQuote    `json:"artifact_quote,omitempty"`
	Media         []ChatMedia       `json:"-"`
	Images        []ChatImage       `json:"-"`
	imageData     [][]byte
}

func readIncomingChatMessage(w http.ResponseWriter, r *http.Request, msg *incomingChatMessage) bool {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data;") {
		return readBody(w, r, msg)
	}
	// ParseMultipartForm 将大附件暂存磁盘，直到消息事务写完再由请求方清理。
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		respond(w, http.StatusBadRequest, map[string]string{"error": "无法读取附件"})
		return false
	}
	if err := json.Unmarshal([]byte(r.FormValue("message")), msg); err != nil {
		respond(w, http.StatusBadRequest, map[string]string{"error": "消息内容无效"})
		return false
	}
	// 原有图片上传字段继续可用。新客户端按选择顺序发送混合附件。
	var imageBytes int64
	for pos, file := range append(r.MultipartForm.File["attachments"], r.MultipartForm.File["images"]...) {
		typ, _, _ := mime.ParseMediaType(file.Header.Get("Content-Type"))
		if typ == "" || typ == "application/octet-stream" {
			typ, _, _ = mime.ParseMediaType(mime.TypeByExtension(filepath.Ext(file.Filename)))
		}
		// 只有 PNG、JPEG 走视觉输入。其他文件沿用分块附件通道，保留上传次序和原件。
		if chatMediaKind(typ) != "file" || (typ != "image/png" && typ != "image/jpeg" && pos < len(r.MultipartForm.File["attachments"])) {
			if typ == "" {
				typ = "application/octet-stream"
			}
			msg.Media = append(msg.Media, ChatMedia{Name: filepath.Base(file.Filename), MIME: typ, Position: pos, Size: file.Size, file: file})
			continue
		}
		imageBytes += file.Size
		if imageBytes > maxChatMessageBytes {
			respond(w, http.StatusBadRequest, map[string]string{"error": "单条消息最多可发送 24 MB 图片"})
			return false
		}
		if file.Size > maxChatImageBytes {
			respond(w, http.StatusBadRequest, map[string]string{"error": "单张图片最大 8 MB"})
			return false
		}
		f, err := file.Open()
		if err != nil {
			respond(w, http.StatusBadRequest, map[string]string{"error": "无法打开图片附件"})
			return false
		}
		raw, err := io.ReadAll(io.LimitReader(f, maxChatImageBytes+1))
		f.Close()
		cfg, format, decodeErr := image.DecodeConfig(bytes.NewReader(raw))
		mime := map[string]string{"png": "image/png", "jpeg": "image/jpeg"}[format]
		// 当前看图链路只处理静态图片；保留支持的原文件，不允许 SVG 或 HTML 伪装成附件。
		if err != nil || decodeErr != nil || len(raw) > maxChatImageBytes || mime == "" || cfg.Width <= 0 || cfg.Height <= 0 {
			respond(w, http.StatusBadRequest, map[string]string{"error": "请上传音频、视频或最多 8 MB 的 PNG、JPEG 图片"})
			return false
		}
		msg.Images = append(msg.Images, ChatImage{Name: filepath.Base(file.Filename), MIME: mime, Width: cfg.Width, Height: cfg.Height})
		msg.imageData = append(msg.imageData, raw)
	}
	return true
}

func insertChatImages(tx *sql.Tx, m Message) error {
	if len(m.Images) != len(m.imageData) {
		return fmt.Errorf("图片附件数据不完整")
	}
	for i, im := range m.Images {
		if _, err := tx.Exec(`INSERT INTO message_images(message_id,position,name,mime,width,height,data) VALUES(?,?,?,?,?,?,?)`, m.ID, i, im.Name, im.MIME, im.Width, im.Height, m.imageData[i]); err != nil {
			return err
		}
	}
	return nil
}

func (a *API) messageImage(w http.ResponseWriter, r *http.Request) {
	var mime string
	var data []byte
	room := r.PathValue("id")
	err := a.engine.Store.db.QueryRow(`SELECT i.mime,i.data FROM message_images i JOIN messages m ON m.id=i.message_id WHERE m.id=? AND i.position=? AND (?='' OR m.conversation_id=?)`, r.PathValue("message"), r.PathValue("position"), room, room).Scan(&mime, &data)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	_, _ = w.Write(data)
}

func (s *Store) chatImageData(message Message) ([][]byte, error) {
	rows, err := s.db.Query(`SELECT i.data FROM message_images i JOIN messages m ON m.id=i.message_id WHERE m.id=? AND m.conversation_id=? ORDER BY i.position`, message.ID, message.ConversationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var data [][]byte
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		data = append(data, raw)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(data) != len(message.Images) {
		return nil, fmt.Errorf("图片附件与消息记录不一致")
	}
	return data, nil
}

func (s *Store) messageHasImages(room, id string) bool {
	var exists bool
	_ = s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM message_images i JOIN messages m ON m.id=i.message_id WHERE m.conversation_id=? AND m.id=?)`, room, id).Scan(&exists)
	return exists
}
