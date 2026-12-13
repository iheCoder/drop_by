package dropby

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// 音视频和其他文件只随消息交付文件信息和站内地址。图片仍走原来的视觉输入路径，
// 不能把音视频的字节当作图片送给模型。position 是在混合附件中的位置。
type ChatMedia struct {
	Name     string `json:"name"`
	MIME     string `json:"mime"`
	Position int    `json:"position"`
	Size     int64  `json:"size"`
	URL      string `json:"url"`
	file     *multipart.FileHeader
}

func chatImageURL(id string, pos int) string {
	return "/api/chat-images/" + url.PathEscape(id) + "/" + strconv.Itoa(pos)
}

// 地址从原消息派生，历史图片无需迁移。相对路径在本机端口和 HTTPS 域名下都能复用。
func (m *Message) setAttachmentURLs() {
	for i := range m.Images {
		m.Images[i].URL = chatImageURL(m.ID, i)
	}
	for i, item := range m.Media {
		kind := chatMediaKind(item.MIME)
		m.Media[i].URL = fmt.Sprintf("/api/chat-media/%s/%s/%d", kind, url.PathEscape(m.ID), item.Position)
	}
}

func chatMediaKind(typ string) string {
	kind, _, _ := strings.Cut(typ, "/")
	if kind == "audio" || kind == "video" {
		return kind
	}
	return "file"
}

// 普通附件一律以原文件名下载，不在 Drop By 域下直接执行上传的网页等内容。
func attachmentHeaders(w http.ResponseWriter, name string) {
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
}

// 大文件按块和消息在同一事务中提交。聊天列表只读元信息，播放或拖动进度时按需读取，
// 不在 Go 内存或模型上下文里保留整段视频。块大小不限制附件长度。
const mediaBlockSize = 512 << 10

func insertChatMedia(tx *sql.Tx, id string, item ChatMedia) error {
	f, err := item.file.Open()
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err = tx.Exec(`INSERT INTO message_media(message_id,position,name,mime,size) VALUES(?,?,?,?,?)`, id, item.Position, item.Name, item.MIME, item.file.Size); err != nil {
		return err
	}
	return writeFileBlocks(f, item.file.Size, func(offset int64, block []byte) error {
		_, err := tx.Exec(`INSERT INTO message_media_blocks(message_id,position,offset,data) VALUES(?,?,?,?)`, id, item.Position, offset, block)
		return err
	})
}

func writeFileBlocks(f io.Reader, size int64, save func(int64, []byte) error) error {
	buf := make([]byte, mediaBlockSize)
	for offset := int64(0); offset < size; offset += mediaBlockSize {
		block := buf[:min(int64(len(buf)), size-offset)]
		if _, err := io.ReadFull(f, block); err != nil {
			return err
		}
		if err := save(offset, block); err != nil {
			return err
		}
	}
	return nil
}

// 每个 HTTP 请求只缓存当前块，避免浏览器小段读取时反复查询，也不在网络发送期间占用数据库连接。
type mediaReader struct {
	ctx      context.Context
	db       *sql.DB
	id       string
	position int
	export   bool
	offset   int64
	data     []byte
}

func (r *mediaReader) ReadAt(p []byte, off int64) (int, error) {
	n := 0
	for len(p) > 0 {
		// 按实际保存的偏移查找，读旧附件不依赖写入时的分块大小。
		if off < r.offset || off >= r.offset+int64(len(r.data)) {
			var err error
			if r.export {
				err = r.db.QueryRowContext(r.ctx, `SELECT offset,data FROM workspace_file_blocks
					WHERE run_id=? AND offset<=? ORDER BY offset DESC LIMIT 1`, r.id, off).Scan(&r.offset, &r.data)
			} else {
				err = r.db.QueryRowContext(r.ctx, `SELECT offset,data FROM message_media_blocks
					WHERE message_id=? AND position=? AND offset<=? ORDER BY offset DESC LIMIT 1`, r.id, r.position, off).Scan(&r.offset, &r.data)
			}
			if err != nil {
				return n, err
			}
		}
		if off-r.offset >= int64(len(r.data)) {
			return n, io.ErrUnexpectedEOF
		}
		k := copy(p, r.data[off-r.offset:])
		n += k
		off += int64(k)
		p = p[k:]
	}
	return n, nil
}

func (a *API) messageMedia(w http.ResponseWriter, r *http.Request) {
	reader := &mediaReader{ctx: r.Context(), db: a.engine.Store.db, id: r.PathValue("message")}
	var mime, name string
	var size int64
	err := reader.db.QueryRowContext(r.Context(), `SELECT position,mime,name,size FROM message_media WHERE message_id=? AND position=?`, reader.id, r.PathValue("position")).Scan(&reader.position, &mime, &name, &size)
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		a.fail(w, err)
		return
	}
	if chatMediaKind(mime) != r.PathValue("kind") {
		http.NotFound(w, r)
		return
	}
	if r.PathValue("kind") == "file" {
		attachmentHeaders(w, name)
	} else {
		w.Header().Set("Content-Type", mime)
	}
	w.Header().Set("Cache-Control", "private, max-age=3600")
	http.ServeContent(w, r, name, time.Time{}, io.NewSectionReader(reader, 0, size))
}
