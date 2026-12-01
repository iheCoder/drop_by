package dropby

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

// 选择只存指向本人记忆的引用。修改正文会读到新版，删除记忆会级联撤回选择。
func selectExplorationMemory(tx *sql.Tx, member, id string) error {
	result, err := tx.Exec(`INSERT OR REPLACE INTO exploration_memory_picks(memory_id)
		SELECT id FROM memories WHERE id=? AND member_id=?`, id, member)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return fmt.Errorf("找不到本人可选的记忆：%s", id)
	}
	return nil
}

// 选择随本次开场出现，completedHistory 会移除这个开场。恢复一个尚未送达的开场
// 时只刷新它原有的选择；聊天中后来新选的另一条留给下一场新的自由探索。
func (s *Store) addExplorationMemories(member string, history []ChatMessage, only []int64) ([]int64, error) {
	at := len(history) - 1
	for at >= 0 && !(history[at].Role == "user" && strings.HasPrefix(history[at].Content, actionCausePrefix)) {
		at--
	}
	if at < 0 {
		return nil, fmt.Errorf("自由探索缺少本次开场")
	}
	var cause map[string]json.RawMessage
	if err := json.Unmarshal([]byte(strings.TrimPrefix(history[at].Content, actionCausePrefix)), &cause); err != nil {
		return nil, err
	}
	delete(cause, "memories_for_this_exploration")
	query := `SELECT p.pick,m.id,coalesce(d.revision,0),m.body FROM exploration_memory_picks p
		JOIN memories m ON m.id=p.memory_id LEFT JOIN memory_details d ON d.memory_id=m.id WHERE m.member_id=?`
	args := []any{member}
	if only != nil {
		query += ` AND p.pick IN (SELECT value FROM json_each(?))`
		args = append(args, asJSON(only))
	}
	rows, err := s.db.Query(query+" ORDER BY p.pick", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var picked []int64
	type openingMemory struct {
		ID       string `json:"id"`
		Revision int    `json:"revision"`
		Body     string `json:"body,omitempty"`
	}
	var notes []openingMemory
	for rows.Next() {
		var pick int64
		var note openingMemory
		if err := rows.Scan(&pick, &note.ID, &note.Revision, &note.Body); err != nil {
			return nil, err
		}
		// 上次个人活动可能已主动读过同一份完整正文。这时只标出选了哪条。
		id, body := asJSON(note.ID), asJSON(note.Body)
		for i, msg := range history {
			if i != at && strings.Contains(msg.Content, id) && strings.Contains(msg.Content, body) {
				note.Body = ""
				break
			}
		}
		notes = append(notes, note)
		picked = append(picked, pick)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(notes) > 0 {
		cause["memories_for_this_exploration"] = json.RawMessage(asJSON(notes))
	}
	history[at].Content = actionCausePrefix + asJSON(cause)
	return picked, nil
}
