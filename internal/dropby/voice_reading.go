package dropby

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"
)

// 通话页展示的作品与消息上的作品卡来自同一份公开分享，保存过的草稿不在这里。
// 只取这通电话的委托在原私聊分享的新作品。即使已经切到别的聊天，入口仍能更新。
func (s *Store) voiceArtifacts(ctx context.Context, v voiceRecord, after int64) ([]Message, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT m.id,m.seq,m.author_id,m.evidence
 FROM messages m JOIN voice_requests q ON m.voice_request_id=q.work_id
 WHERE q.call_id=? AND m.conversation_id=? AND m.author_id=? AND m.seq>? ORDER BY m.seq`, v.id, v.room, v.member, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Message
	for rows.Next() {
		var m Message
		var evidence string
		if err = rows.Scan(&m.ID, &m.Seq, &m.AuthorID, &evidence); err != nil {
			return nil, err
		}
		decode(evidence, &m.Evidence)
		list = append(list, m)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	return list, s.attachMessageArtifacts(list)
}

// 只有此通电话持有阅读事件的接收端。作品不自动共享正文，选句沿用阅读器的
// 显式操作，只送当时标出的文字。关闭阅读器只清除后续委托的关联。
type voiceReader struct {
	room    string
	done    chan struct{}
	updates chan voiceSelection
}
type voiceSelection struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
	Text    string `json:"text"`
	result  chan error
}

func (a *API) voiceReading(w http.ResponseWriter, r *http.Request) {
	call, err := strconv.ParseInt(r.PathValue("call"), 10, 64)
	entry, ok := a.engine.voiceReaders.Load(call)
	if err != nil || !ok || entry.(*voiceReader).room != r.PathValue("id") {
		respond(w, 404, map[string]string{"error": "通话已结束"})
		return
	}
	reader := entry.(*voiceReader)
	var q voiceSelection
	if !readBody(w, r, &q) {
		return
	}
	q.result = make(chan error, 1)
	select {
	case reader.updates <- q:
		select {
		case err = <-q.result:
			if err != nil {
				a.fail(w, err)
				return
			}
			respond(w, 200, map[string]bool{"ok": true})
			return
		case <-reader.done:
		case <-r.Context().Done():
			return
		}
	case <-reader.done:
	case <-r.Context().Done():
		return
	}
	respond(w, 409, map[string]string{"error": "通话已结束"})
}

func (s *Store) voicePassage(v voiceRecord, q voiceSelection, shared map[string]bool) (string, error) {
	if q.ID == "" {
		return "", nil
	}
	if !shared[q.ID] {
		return "", errors.New("这份作品没有在本次通话中分享")
	}
	var title string
	if err := s.db.QueryRow("SELECT title FROM artifacts a WHERE a.id=? AND a.version=? AND "+visibleArtifactSQL, q.ID, q.Version, v.room, "", v.room).Scan(&title); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", errors.New("找不到这个作品版本")
		}
		return "", err
	}
	if q.Text != "" {
		return fmt.Sprintf("对方选中了《%s》第 %d 版中的这段内容：\n「%s」", title, q.Version, q.Text), nil
	}
	return fmt.Sprintf("对方正在查看《%s》，作品编号 %s，第 %d 版。", title, q.ID, q.Version), nil
}
