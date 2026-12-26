package dropby

import (
	"database/sql"
	"fmt"
	"net/http"
	"path/filepath"
)

// 进度属于使用者。成员的 recall 可以直接查询聊天库，独立打开此文件，
// 不把它挂到业务连接，也不把进度写入会话、行动记录或成员上下文。
func openUserState(dir string) (*sql.DB, error) {
	db, err := openPrivateDB(filepath.Join(dir, "user-state.sqlite"))
	if err != nil {
		return nil, err
	}
	if _, err = db.Exec(`
CREATE TABLE IF NOT EXISTS chat_reads(conversation_id TEXT PRIMARY KEY, seq INTEGER NOT NULL);
`); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

type userState struct {
	Chats map[string]int64 `json:"chats"`
}

// 首次导入和断线补交走同一路径。消息序号跨会话分配，旧 ID、别的群的序号
// 和尚未产生的消息都不能覆盖真实进度。跳过未匹配项，不影响其余有效记录。
func (s *Store) mergeUserState(in userState) (bool, error) {
	tx, err := s.userState.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	changed := false
	for room, seq := range in.Chats {
		var exists bool
		if err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM messages WHERE seq=? AND conversation_id=?)`, seq, room).Scan(&exists); err != nil {
			return false, fmt.Errorf("核对会话 %s 的消息 %d: %w", room, seq, err)
		}
		if !exists {
			continue
		}
		result, err := tx.Exec(`INSERT INTO chat_reads VALUES(?,?)
			ON CONFLICT(conversation_id) DO UPDATE SET seq=excluded.seq WHERE seq<excluded.seq`, room, seq)
		if err != nil {
			return false, err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return false, err
		}
		changed = changed || n > 0
	}
	return changed, tx.Commit()
}

func (s *Store) readUserState() (userState, error) {
	out := userState{Chats: make(map[string]int64)}
	rows, err := s.userState.Query("SELECT conversation_id,seq FROM chat_reads")
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var seq int64
		if err := rows.Scan(&id, &seq); err != nil {
			return out, err
		}
		out.Chats[id] = seq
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
