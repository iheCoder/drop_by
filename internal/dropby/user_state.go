package dropby

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"time"
)

// 进度属于使用者。成员的 recall 可以直接查询聊天库，独立打开此文件，
// 不把它挂到业务连接，也不把进度写入会话、行动记录或成员上下文。
// 只在同步时打开。故障只返回给本次进度请求，下一次同步可重试，不清空坏库。
func (s *Store) userStateDB() (*sql.DB, error) {
	s.userStateMu.Lock()
	defer s.userStateMu.Unlock()
	if s.userState != nil {
		return s.userState, nil
	}
	db, err := openPrivateDB(filepath.Join(filepath.Dir(s.path), "user-state.sqlite"))
	if err != nil {
		return nil, fmt.Errorf("打开用户进度库: %w", err)
	}
	// 新库从第一次使用时开始提醒。已有库沿用原起点，换客户端不会改变它。
	if _, err = db.Exec(`
PRAGMA busy_timeout=5000;
PRAGMA journal_mode=WAL;
CREATE TABLE IF NOT EXISTS chat_reads(conversation_id TEXT PRIMARY KEY, seq INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS artifact_reads(artifact_id TEXT PRIMARY KEY, version INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS read_notices(work_id TEXT PRIMARY KEY);
CREATE TABLE IF NOT EXISTS reading_start(id INTEGER PRIMARY KEY, since INTEGER NOT NULL);
INSERT OR IGNORE INTO reading_start VALUES(1, ?);
`, time.Now().UnixMilli()); err != nil {
		db.Close()
		return nil, fmt.Errorf("打开用户进度库: %w", err)
	}
	s.userState = db
	return db, nil
}

type userState struct {
	Chats     map[string]int64 `json:"chats"`
	Artifacts map[string]int64 `json:"artifacts"`
	Notices   []string         `json:"notices"`
	Since     int64            `json:"since"`
}

// 在聊天库核对归属，查询结束后才写进度库。进度库写入慢时不会占着聊天连接。
func (s *Store) markRead(db *sql.DB, in userState) (bool, error) {
	tx, err := db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	changed := false
	save := func(check, write string, args ...any) error {
		var exists bool
		if err := s.db.QueryRow(check, args...).Scan(&exists); err != nil || !exists {
			return err
		}
		result, err := tx.Exec(write, args...)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		changed = changed || n > 0
		return err
	}

	// 迟到的旧页面不能倒退已读位置。查看失败提示只记录工作编号，不改动原任务。
	for room, seq := range in.Chats {
		if err := save("SELECT EXISTS(SELECT 1 FROM messages WHERE conversation_id=? AND seq=?)",
			`INSERT INTO chat_reads VALUES(?,?) ON CONFLICT(conversation_id)
			 DO UPDATE SET seq=excluded.seq WHERE seq<excluded.seq`, room, seq); err != nil {
			return false, err
		}
	}
	for id, version := range in.Artifacts {
		if err := save("SELECT EXISTS(SELECT 1 FROM artifacts WHERE id=? AND version=?)",
			`INSERT INTO artifact_reads VALUES(?,?) ON CONFLICT(artifact_id)
			 DO UPDATE SET version=excluded.version WHERE version<excluded.version`, id, version); err != nil {
			return false, err
		}
	}
	for _, id := range in.Notices {
		if err := save("SELECT EXISTS(SELECT 1 FROM work WHERE id=?)",
			"INSERT OR IGNORE INTO read_notices VALUES(?)", id); err != nil {
			return false, err
		}
	}
	return changed, tx.Commit()
}

func (a *API) userState(w http.ResponseWriter, r *http.Request) {
	var in userState
	if r.Method == http.MethodPost && !readBody(w, r, &in) {
		return
	}
	store := a.engine.Store
	db, err := store.userStateDB()
	if err != nil {
		a.fail(w, err)
		return
	}
	changed := false
	if r.Method == http.MethodPost {
		changed, err = store.markRead(db, in)
		if err != nil {
			a.fail(w, err)
			return
		}
	}

	// 单次查询读出同一时刻的全部标记。没有聊天正文、作品内容或阅读段落。
	var snapshot string
	err = db.QueryRow(`SELECT json_object(
		'chats', json((SELECT json_group_object(conversation_id,seq) FROM chat_reads)),
		'artifacts', json((SELECT json_group_object(artifact_id,version) FROM artifact_reads)),
		'notices', json((SELECT json_group_array(work_id) FROM read_notices)),
		'since', (SELECT since FROM reading_start WHERE id=1))`).Scan(&snapshot)
	if err != nil {
		a.fail(w, err)
		return
	}
	if changed {
		// 直接复用这次回执。所有窗口通过原有事件流更新红点，不必各自再请求一次。
		a.engine.Hub.publish(a.engine.Hub.userState, snapshot)
	}
	respond(w, http.StatusOK, json.RawMessage(snapshot))
}
