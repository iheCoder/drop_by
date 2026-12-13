package dropby

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"drop_by/internal/dropby/model"
)

// 只保存正在执行的成员行动，不新增角色生命周期。它解决实际故障：工具已保存、
// 下一次模型请求失败时，恢复不能重新生成并执行那批工具。
// 公开消息提交与删除现场在同一事务内完成，崩溃后不会再次发布同一行动。
type actionCheckpoint struct {
	ID              string
	WorkID          string
	MemberID        string
	Revision        int64
	ProfileRevision int
	Seen            int64
	Messages        []ChatMessage
	MemoryPicks     []int64 // 首次响应落盘前仍待交付的选择；不传给模型。
	RouteOrder      []string
	Mode            modelScene // 仅属于这次行动，不能随聊天窗口传给下一次行动。
	Pressure        windowPressure
}

func (s *Store) loadAction(work, member string) (actionCheckpoint, error) {
	var cp actionCheckpoint
	var raw, routes, pressure, picks string
	err := s.db.QueryRow("SELECT id,work_id,member_id,revision,profile_revision,seen,messages,route_order,window_pressure,memory_picks,action_mode FROM action_checkpoints WHERE work_id=? AND member_id=?", work, member).Scan(&cp.ID, &cp.WorkID, &cp.MemberID, &cp.Revision, &cp.ProfileRevision, &cp.Seen, &raw, &routes, &pressure, &picks, &cp.Mode)
	if err != nil {
		return cp, err
	}
	if err = json.Unmarshal([]byte(pressure), &cp.Pressure); err != nil {
		return cp, err
	}
	if err = json.Unmarshal([]byte(routes), &cp.RouteOrder); err != nil {
		return cp, err
	}
	if err = json.Unmarshal([]byte(picks), &cp.MemoryPicks); err != nil {
		return cp, err
	}
	err = json.Unmarshal([]byte(raw), &cp.Messages)
	if err == nil {
		// 旧版本可能已保存无法配对的半批调用。恢复前先检查整批，不能再发一次旧消息。
		if n := len(cp.Messages); n > 0 && cp.Messages[n-1].Role == "assistant" {
			if err := model.ValidateToolCallIDs(cp.Messages[n-1].ToolCalls); err != nil {
				return cp, fmt.Errorf("恢复行动 %s：%w", work, err)
			}
		}
		// 老断点没有交付标记。末尾在最近响应之后的输入可能还没送达，
		// 恢复时保护这一段。已完成的工作窗口不走这个分支。
		initial := len(cp.Messages) > 0 && strings.HasPrefix(cp.Messages[len(cp.Messages)-1].Content, actionCausePrefix)
		for i := len(cp.Messages) - 1; i >= 0; i-- {
			item := &cp.Messages[i]
			if item.PendingDelivery || len(item.ResponseItems) > 0 || (item.Role != "user" && item.Role != "tool") {
				break
			}
			item.PendingDelivery = true
			// 首次请求的现场和来由在旧工作窗口之后。即使此前几轮都
			// 保持安静，也可以从已读的旧内容里腾空间。
			if initial && sceneFields(*item) != nil {
				break
			}
		}
	}
	return cp, err
}
func (s *Store) saveAction(cp actionCheckpoint) error {
	if cp.WorkID == "" {
		return nil
	} // 无持久工作的一次性调用没有可恢复的调度身份。
	return cp.write(s.db.Exec)
}

func (cp actionCheckpoint) write(exec func(string, ...any) (sql.Result, error)) error {
	_, err := exec("INSERT INTO action_checkpoints(id,work_id,member_id,revision,profile_revision,seen,messages,route_order,window_pressure,memory_picks,action_mode) VALUES(?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(work_id,member_id) DO UPDATE SET revision=excluded.revision,profile_revision=excluded.profile_revision,seen=excluded.seen,messages=excluded.messages,route_order=excluded.route_order,window_pressure=excluded.window_pressure,memory_picks=excluded.memory_picks,action_mode=excluded.action_mode", cp.ID, cp.WorkID, cp.MemberID, cp.Revision, cp.ProfileRevision, cp.Seen, asJSON(cp.Messages), asJSON(cp.RouteOrder), asJSON(cp.Pressure), asJSON(cp.MemoryPicks), cp.Mode)
	return err
}

// 同一成员的未完行动可能交错。提醒和连续次数属于会话，不能等行动
// 成功才发布，否则报错后的另一项新工作会从旧次数重新开始。
func (s *Store) saveWindowAction(cp actionCheckpoint, room string, previous *windowPressure, delivered ...int64) error {
	pressureChanged := cp.Pressure.Consecutive != previous.Consecutive || cp.Pressure.LastReminder != previous.LastReminder
	if cp.WorkID == "" || (!pressureChanged && len(delivered) == 0) {
		return s.saveAction(cp)
	}
	err := s.Guard("", 0, func(tx *sql.Tx) error {
		if err := cp.write(tx.Exec); err != nil {
			return err
		}
		// 首次成功响应与交付确认在同一事务。失败、让位、重启都不会吞掉记忆；
		// 重新选择同一笔记有新的 pick，不会被较早的确认误删。
		if len(delivered) > 0 {
			if _, err := tx.Exec(`DELETE FROM exploration_memory_picks WHERE pick IN (SELECT value FROM json_each(?))`, asJSON(delivered)); err != nil {
				return err
			}
		}
		if !pressureChanged {
			return nil
		}
		// 尚无已完成窗口时只创建空记录。这里不能抢先发布未完行动的正文。
		_, err := tx.Exec(`INSERT INTO working_contexts(conversation_id,member_id,seen,messages,window_pressure)
			VALUES(?,?,0,'[]',json_object('consecutive',?,'last_reminder_percent',?))
			ON CONFLICT(conversation_id,member_id) DO UPDATE SET window_pressure=json_patch(working_contexts.window_pressure,excluded.window_pressure)`,
			room, cp.MemberID, cp.Pressure.Consecutive, cp.Pressure.LastReminder)
		return err
	})
	if err == nil {
		previous.Consecutive, previous.LastReminder = cp.Pressure.Consecutive, cp.Pressure.LastReminder
	}
	return err
}

// 多位成员可以分别保留未完现场；恢复时逐个接上，已发布者没有现场可重放。
func (s *Store) pendingActions(work string) ([]string, error) {
	rows, err := s.db.Query("SELECT member_id FROM action_checkpoints WHERE work_id=? ORDER BY rowid", work)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var members []string
	for rows.Next() {
		var member string
		if err := rows.Scan(&member); err != nil {
			return nil, err
		}
		members = append(members, member)
	}
	return members, rows.Err()
}

// 给旧窗口与未完行动补齐运行元数据。原消息格式及内容无需改写。
func (s *Store) initWindowColumns() error {
	for _, col := range []struct{ table, name, fallback string }{
		{"action_checkpoints", "action_mode", "''"},
		{"action_checkpoints", "route_order", "'[]'"},
		{"action_checkpoints", "window_pressure", "'{}'"},
		{"action_checkpoints", "memory_picks", "'[]'"},
		{"working_contexts", "window_pressure", "'{}'"},
		{"tool_runs", "reread_at", "''"},
	} {
		var exists bool
		if err := s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info(?) WHERE name=?)", col.table, col.name).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			if _, err := s.db.Exec("ALTER TABLE " + col.table + " ADD COLUMN " + col.name + " TEXT NOT NULL DEFAULT " + col.fallback); err != nil {
				return err
			}
		}
	}
	return nil
}
