package dropby

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
)

var errToolCallConflict = errors.New("调用编号已用于不同的操作，无法复用回执")

// 按原始精度读取数字。新调用按键序保存；旧库中的空白和键序不影响回执配对。
func decodeToolArguments(raw []byte) (any, error) {
	if !json.Valid(raw) {
		return nil, fmt.Errorf("工具参数不是有效的 JSON")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	err := decoder.Decode(&value)
	return value, err
}

// 同一个编号可能被上游错误地用在另一条指令里。执行与断点恢复都要核对当时的
// 函数名和入参，才能把旧结果交给成员，同时允许同一动作的正常重放。
func (s *Store) recordedToolRun(run *ToolRun) error {
	var name string
	var args []byte
	err := s.db.QueryRow(`SELECT id,name,arguments,status,result,created_at,reread_at FROM tool_runs
		WHERE work_id=? AND member_id=? AND call_id=? AND call_id<>''`, run.WorkID, run.MemberID, run.CallID).
		Scan(&run.ID, &name, &args, &run.Status, &run.Result, &run.CreatedAt, &run.RereadAt)
	if err != nil {
		return err
	}
	if name == run.Name {
		if bytes.Equal(args, run.Arguments) {
			return nil
		}
		previous, oldErr := decodeToolArguments(args)
		current, newErr := decodeToolArguments(run.Arguments)
		if oldErr == nil && newErr == nil && reflect.DeepEqual(previous, current) {
			return nil
		}
	}
	return fmt.Errorf("工具调用 %q：%w", run.CallID, errToolCallConflict)
}

func (s *Store) initToolIdentities() error {
	if _, err := s.db.Exec("CREATE UNIQUE INDEX IF NOT EXISTS tool_origin ON tool_runs(work_id,member_id,call_id) WHERE call_id<>''"); err != nil {
		return err
	}

	// 先登记已有记录。未发布的断点以及还可能发送气泡的调用也已占用其消息号。
	return s.ids.Load(s.db, `SELECT id FROM members UNION ALL SELECT id FROM conversations
		UNION ALL SELECT id FROM messages UNION ALL SELECT id FROM work UNION ALL SELECT id FROM action_checkpoints
		UNION ALL SELECT id FROM artifacts UNION ALL SELECT id FROM memories UNION ALL SELECT id FROM user_understandings
		UNION ALL SELECT DISTINCT id FROM board_versions
		UNION ALL SELECT id FROM tool_runs UNION ALL SELECT 'msg_'||substr(id,6) FROM tool_runs WHERE name IN ('send_message','ask_question','chat_card')`)
}

func messageIDForRun(runID string) string { return "msg_" + strings.TrimPrefix(runID, "tool_") }

func callDigest(work, member, call string) string {
	sum := sha256.Sum256([]byte(work + "\x00" + member + "\x00" + call))
	return hex.EncodeToString(sum[:])
}

func (s *Store) lockRequest(ctx context.Context, key any) (func(), error) {
	for {
		done := make(chan struct{})
		active, loaded := s.inFlight.LoadOrStore(key, done)
		if !loaded {
			return func() { s.inFlight.Delete(key); close(done) }, nil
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
	err := s.recordedToolRun(run)
	if err == nil {
		return true, nil
	}
	if err != sql.ErrNoRows {
		return false, err
	}
	hash := callDigest(run.WorkID, run.MemberID, run.CallID)
	for length := 16; ; length += 4 {
		if length > len(hash) {
			return false, fmt.Errorf("工具调用的完整散列发生冲突")
		}
		run.ID = "tool_" + hash[:length]
		ids := []string{run.ID}
		if run.Name == "send_message" || run.Name == "ask_question" || run.Name == "chat_card" {
			ids = append(ids, messageIDForRun(run.ID))
		}
		if s.ids.Claim(ids...) {
			break
		}
	}
	return false, s.RecordTool(*run)
}
