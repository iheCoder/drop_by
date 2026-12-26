package dropby

import (
	"database/sql"
	"fmt"
	"net/http"
	"path/filepath"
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
	if _, err = db.Exec(`
PRAGMA busy_timeout=5000;
PRAGMA journal_mode=WAL;
CREATE TABLE IF NOT EXISTS chat_reads(conversation_id TEXT PRIMARY KEY, seq INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS artifact_reads(artifact_id TEXT PRIMARY KEY, version INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS read_notices(work_id TEXT PRIMARY KEY);
CREATE TABLE IF NOT EXISTS reading_start(id INTEGER PRIMARY KEY, since INTEGER NOT NULL);
`); err != nil {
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

// 首次导入和断线补交走同一路径。先按原 ID 和序号核对业务库，旧标识、
// 别的群的序号或不存在的版次都不导入。未匹配项保留在原来的浏览器里。
func (s *Store) mergeUserState(in userState) (bool, error) {
	db, err := s.userStateDB()
	if err != nil {
		return false, err
	}
	// 聊天库只有一条连接。先读完并释放它，再写进度，避免进度库锁住时卡住收发。
	rows, err := s.db.Query(`SELECT 'chat', j.key, j.value FROM json_each(?) j
			JOIN messages m ON m.seq=j.value AND m.conversation_id=j.key
		UNION ALL SELECT 'artifact', j.key, j.value FROM json_each(?) j
			JOIN artifacts a ON a.id=j.key AND a.version=j.value
		UNION ALL SELECT 'notice', j.value, 0 FROM json_each(?) j JOIN work w ON w.id=j.value`,
		asJSON(in.Chats), asJSON(in.Artifacts), asJSON(in.Notices))
	if err != nil {
		return false, err
	}
	defer rows.Close()
	type marker struct {
		kind, id string
		value    int64
	}
	var matched []marker
	for rows.Next() {
		var m marker
		if err := rows.Scan(&m.kind, &m.id, &m.value); err != nil {
			return false, err
		}
		matched = append(matched, m)
	}
	if err := rows.Err(); err != nil {
		return false, err
	}

	tx, err := db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	changed := false
	write := func(query string, args ...any) error {
		result, err := tx.Exec(query, args...)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		changed = changed || n > 0
		return err
	}

	for _, m := range matched {
		switch m.kind {
		case "chat":
			err = write(`INSERT INTO chat_reads VALUES(?,?) ON CONFLICT(conversation_id)
				DO UPDATE SET seq=excluded.seq WHERE seq<excluded.seq`, m.id, m.value)
		case "artifact":
			err = write(`INSERT INTO artifact_reads VALUES(?,?) ON CONFLICT(artifact_id)
				DO UPDATE SET version=excluded.version WHERE version<excluded.version`, m.id, m.value)
		case "notice":
			// 只记看过的工作编号。原失败详情和任务的执行状态保持不变。
			err = write("INSERT OR IGNORE INTO read_notices VALUES(?)", m.id)
		}
		if err != nil {
			return false, fmt.Errorf("保存 %s %s 的已读进度: %w", m.kind, m.id, err)
		}
	}
	// 保留最早启用提醒的时间。新装客户端的今天不能抹掉旧端昨天收到的未读作品。
	if in.Since > 0 {
		if err := write(`INSERT INTO reading_start VALUES(1,?) ON CONFLICT(id)
			DO UPDATE SET since=excluded.since WHERE since>excluded.since`, in.Since); err != nil {
			return false, err
		}
	}
	return changed, tx.Commit()
}

// 一条查询读同一份快照。只返回判断提醒所需的编号与位置，不带作品或聊天正文。
func (s *Store) readUserState() (userState, error) {
	out := userState{Chats: make(map[string]int64), Artifacts: make(map[string]int64), Notices: []string{}}
	db, err := s.userStateDB()
	if err != nil {
		return out, err
	}
	rows, err := db.Query(`SELECT 'chat',conversation_id,seq FROM chat_reads
		UNION ALL SELECT 'artifact',artifact_id,version FROM artifact_reads
		UNION ALL SELECT 'notice',work_id,0 FROM read_notices
		UNION ALL SELECT 'since','',since FROM reading_start`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, id string
		var value int64
		if err := rows.Scan(&kind, &id, &value); err != nil {
			return out, err
		}
		switch kind {
		case "chat":
			out.Chats[id] = value
		case "artifact":
			out.Artifacts[id] = value
		case "notice":
			out.Notices = append(out.Notices, id)
		case "since":
			out.Since = value
		}
	}
	return out, rows.Err()
}

func (a *API) userState(w http.ResponseWriter, r *http.Request) {
	store := a.engine.Store
	if r.Method == http.MethodPost {
		var in userState
		if !readBody(w, r, &in) {
			return
		}
		changed, err := store.mergeUserState(in)
		if err != nil {
			a.fail(w, err)
			return
		}
		if changed {
			a.engine.Hub.publish(a.engine.Hub.userState, "")
		}
	}

	// 即使写入的是旧值，也返回最新进度。中途漏掉任意一次推送，重连仍能追上。
	out, err := store.readUserState()
	if err != nil {
		a.fail(w, err)
		return
	}
	respond(w, http.StatusOK, out)
}
