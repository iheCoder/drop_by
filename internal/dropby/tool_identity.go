package dropby

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strings"

	"drop_by/internal/shortid"
)

func (s *Store) initToolIdentities() error {
	if _, err := s.db.Exec("CREATE UNIQUE INDEX IF NOT EXISTS tool_origin ON tool_runs(work_id,member_id,call_id) WHERE call_id<>''"); err != nil {
		return err
	}

	// 先登记已有记录。未发布的断点以及还可能发送气泡的调用也已占用其消息号。
	return s.ids.Load(s.db, `SELECT id FROM members UNION ALL SELECT id FROM conversations
		UNION ALL SELECT id FROM messages UNION ALL SELECT id FROM work UNION ALL SELECT id FROM action_checkpoints
		UNION ALL SELECT id FROM artifacts UNION ALL SELECT id FROM memories UNION ALL SELECT id FROM responsibilities
		UNION ALL SELECT id FROM tool_runs UNION ALL SELECT 'msg_'||substr(id,6) FROM tool_runs WHERE name IN ('send_message','ask_question')`)
}

func messageIDForRun(runID string) string { return "msg_" + strings.TrimPrefix(runID, "tool_") }

func callDigest(work, member, call string) string {
	sum := sha256.Sum256([]byte(work + "\x00" + member + "\x00" + call))
	return hex.EncodeToString(sum[:])
}

func (s *Store) lockTool(ctx context.Context, work, member, call string) (func(), error) {
	key := [3]string{work, member, call}
	for {
		done := make(chan struct{})
		active, loaded := s.activeTools.LoadOrStore(key, done)
		if !loaded {
			return func() { s.activeTools.Delete(key); close(done) }, nil
		}
		select {
		case <-active.(chan struct{}):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// 已登记的调用直接取回实际记录号，包括迁移时保留的旧哈希前缀。
// 只在首次执行时发号，真实碰撞才延长新号，已发出的引用无需改变。
func (s *Store) beginToolRun(run *ToolRun) (bool, error) {
	if run.CallID != "" {
		err := s.db.QueryRow(`SELECT id,status,result,created_at,reread_at FROM tool_runs WHERE work_id=? AND member_id=? AND call_id=? AND call_id<>''`, run.WorkID, run.MemberID, run.CallID).Scan(&run.ID, &run.Status, &run.Result, &run.CreatedAt, &run.RereadAt)
		if err == nil {
			return true, nil
		}
		if err != sql.ErrNoRows {
			return false, err
		}
	}
	hash := callDigest(run.WorkID, run.MemberID, run.CallID)
	for length := 16; ; length += 4 {
		if run.CallID == "" {
			run.ID = shortid.Random("tool")
		} else {
			if length > len(hash) {
				return false, fmt.Errorf("工具调用的完整散列发生冲突")
			}
			run.ID = "tool_" + hash[:length]
		}
		ids := []string{run.ID}
		if run.Name == "send_message" || run.Name == "ask_question" {
			ids = append(ids, messageIDForRun(run.ID))
		}
		if s.ids.Claim(ids...) {
			break
		}
	}
	return false, s.RecordTool(*run)
}
