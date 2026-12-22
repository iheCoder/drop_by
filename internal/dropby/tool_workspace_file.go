package dropby

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"drop_by/internal/dropby/tools/workspace"
)

// 工作路径供成员继续处理，url 只指向 Drop By 持有的原件。工具回执与聊天中均不传文件字节。
type workspaceTransfer struct {
	Path string `json:"path"`
	URL  string `json:"url"`
	Name string `json:"name"`
	Size int64  `json:"size"`
}

func (u *toolUse) workspaceFile(a workspace.FileArgs) (any, error) {
	root, path, err := u.workFile(a.Path)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	switch a.Action {
	case "import":
		return u.importWorkspaceFile(root, path, a.URL, a.Path)
	case "export":
		return u.exportWorkspaceFile(root, path, a.Path)
	default:
		return nil, errors.New("action 请选择 import 或 export")
	}
}

// 先写临时文件，确保断线、取消或原件缺块不会覆盖工作区里已有的文件。
// 同一调用重试时从原件重新复制，正常完成后复用已有回执。
func (u *toolUse) importWorkspaceFile(root *os.Root, path, source, display string) (any, error) {
	reader, item, err := u.attachmentReader(source)
	if err != nil {
		return nil, err
	}
	if err = root.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	tmp := ".import-" + rand.Text()
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	defer root.Remove(tmp)
	_, copyErr := io.Copy(f, reader)
	err = f.Close()
	if copyErr != nil {
		return nil, copyErr
	}
	if err != nil {
		return nil, err
	}
	if err = u.ctx.Err(); err != nil {
		return nil, err
	}
	if err = root.Rename(tmp, path); err != nil {
		return nil, err
	}
	item.Path = display
	return item, nil
}

// 从聊天交付的站内地址反查附件和来源会话。参与关系以数据库为准，
// 不通过 HTTP 访问宿主服务，也不把成员提供的路径当作宿主文件名。
func (u *toolUse) attachmentReader(source string) (io.Reader, workspaceTransfer, error) {
	var item workspaceTransfer
	missing := errors.New("没有找到可读取的附件，请核对自己参与的聊天里的附件地址")
	s := u.box.Store
	member := u.member.ID
	if runID, pos, ok := parseGeneratedImageURL(source); ok {
		im, err := s.loadGeneratedImage(u.ctx, runID, pos, member)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, item, missing
		}
		if err != nil {
			return nil, item, err
		}
		item.URL = source
		item.Name = runID + "_" + strconv.Itoa(pos) + extForImageMIME(im.MIME)
		item.Size = im.SizeBytes
		return bytes.NewReader(im.Data), item, nil
	}
	address, err := url.ParseRequestURI(source)
	if err != nil || address.IsAbs() {
		return nil, item, missing
	}
	p := strings.Split(strings.TrimPrefix(address.Path, "/api/"), "/")
	if len(p) == 2 && p[0] == "workspace-files" {
		out, reader, err := s.workspaceExport(u.ctx, p[1], member)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, item, missing
		}
		return reader, out, err
	}
	var kind, id, pos, room string
	switch {
	case len(p) == 3 && p[0] == "chat-images":
		kind, id, pos = "image", p[1], p[2]
	case len(p) == 6 && p[0] == "conversations" && p[2] == "messages" && p[4] == "images":
		room, kind, id, pos = p[1], "image", p[3], p[5]
	case len(p) == 4 && p[0] == "chat-media" && p[1] != "image":
		kind, id, pos = p[1], p[2], p[3]
	default:
		return nil, item, missing
	}
	position, err := strconv.Atoi(pos)
	if err != nil {
		return nil, item, missing
	}
	item.URL = source
	// 图片与音视频、普通文件的序号含义不同，分别按原来 URL 的位置读取。
	if kind == "image" {
		var data []byte
		err = s.db.QueryRowContext(u.ctx, `SELECT i.name,i.data FROM message_images i
			JOIN messages m ON m.id=i.message_id JOIN participants p ON p.conversation_id=m.conversation_id
			WHERE p.member_id=? AND i.message_id=? AND i.position=? AND (?='' OR m.conversation_id=?)`, member, id, position, room, room).Scan(&item.Name, &data)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, item, missing
		}
		item.Size = int64(len(data))
		return bytes.NewReader(data), item, err
	}
	var mimeType string
	err = s.db.QueryRowContext(u.ctx, `SELECT i.name,i.mime,i.size FROM message_media i
		JOIN messages m ON m.id=i.message_id JOIN participants p ON p.conversation_id=m.conversation_id
		WHERE p.member_id=? AND i.message_id=? AND i.position=?`, member, id, position).Scan(&item.Name, &mimeType, &item.Size)
	if errors.Is(err, sql.ErrNoRows) || err == nil && chatMediaKind(mimeType) != kind {
		return nil, item, missing
	}
	if err != nil {
		return nil, item, err
	}
	reader := &mediaReader{ctx: u.ctx, db: s.db, id: id, position: position}
	return io.NewSectionReader(reader, 0, item.Size), item, nil
}

// 快照与成功回执一起提交。即使随后工作区被清空，同一调用的下载地址仍对应原字节。
func (u *toolUse) exportWorkspaceFile(root *os.Root, path, display string) (any, error) {
	info, err := root.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("请指定工作区里的普通文件")
	}
	f, err := root.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil {
		return nil, err
	}
	item := workspaceTransfer{Path: display, Name: filepath.Base(path), Size: info.Size(), URL: "/api/workspace-files/" + u.run.ID}
	err = u.box.Store.Guard(u.room.ID, u.room.Revision, func(tx *sql.Tx) error {
		err := writeFileBlocks(f, item.Size, func(offset int64, data []byte) error {
			_, err := tx.ExecContext(u.ctx, `INSERT INTO workspace_file_blocks(run_id,offset,data) VALUES(?,?,?)`, u.run.ID, offset, data)
			return err
		})
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(u.ctx, `UPDATE tool_runs SET status='succeeded',result=? WHERE id=?`, asJSON(item), u.run.ID)
		return err
	})
	u.receiptSaved = err == nil
	return item, err
}

// 本机用户可下载。成员可取本人导出、所参与聊天的产物，以及作者在其他已参与聊天明确分享的文件。
func (s *Store) workspaceExport(ctx context.Context, id, member string) (workspaceTransfer, io.ReadSeeker, error) {
	var item workspaceTransfer
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT t.result FROM tool_runs t
		WHERE t.id=? AND t.name IN ('workspace_file','workspace') AND t.status='succeeded' AND json_extract(t.arguments,'$.action')='export'
		AND (?2='' OR t.member_id=?2 OR EXISTS(
			SELECT 1 FROM participants p WHERE p.member_id=?2 AND (p.conversation_id=t.conversation_id OR EXISTS(
				SELECT 1 FROM messages m WHERE m.conversation_id=p.conversation_id AND m.author_id=t.member_id
					AND instr(m.body,json_extract(t.result,'$.url'))>0))))`, id, member).Scan(&raw)
	if err != nil {
		return item, nil, err
	}
	if err = json.Unmarshal([]byte(raw), &item); err != nil {
		return item, nil, err
	}
	reader := &mediaReader{ctx: ctx, db: s.db, id: id, export: true}
	return item, io.NewSectionReader(reader, 0, item.Size), nil
}

func (a *API) downloadWorkspaceFile(w http.ResponseWriter, r *http.Request) {
	item, reader, err := a.engine.Store.workspaceExport(r.Context(), r.PathValue("id"), "")
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		a.fail(w, err)
		return
	}
	attachmentHeaders(w, item.Name)
	http.ServeContent(w, r, item.Name, time.Time{}, reader)
}
