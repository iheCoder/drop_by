package dropby

import (
	"context"
	"database/sql"
	"errors"
	"testing"
)

// 同一工作有两位成员在操作，另一项同群工作也在进行。
// 回滚时都应继续。真正提交时只中断被停止的两次调用。
func TestToolStopAfterCommit(t *testing.T) {
	s, c, m := fixture(t)
	job := addWork(t, s, c, m, "research")
	other := addWork(t, s, c, m, "revisit")
	a, endA := s.watchTool(t.Context(), job.ID)
	defer endA()
	b, endB := s.watchTool(t.Context(), job.ID)
	defer endB()
	peer, endPeer := s.watchTool(t.Context(), other.ID)
	defer endPeer()
	change := func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE work SET status='stopped' WHERE id=?", job.ID)
		return err
	}
	rollback := errors.New("撤回这次更改")
	if err := s.guardWorkChanges(c.ID, c.Revision, func(tx *sql.Tx) error {
		if err := change(tx); err != nil {
			return err
		}
		return rollback
	}); !errors.Is(err, rollback) || a.Err() != nil || b.Err() != nil || peer.Err() != nil {
		t.Fatal("回滚影响了执行中的操作", err)
	}
	if err := s.guardWorkChanges(c.ID, c.Revision, change); err != nil {
		t.Fatal(err)
	}
	if a.Err() != context.Canceled || b.Err() != context.Canceled || peer.Err() != nil {
		t.Fatal("没有按工作身份中断", a.Err(), b.Err(), peer.Err())
	}
}
