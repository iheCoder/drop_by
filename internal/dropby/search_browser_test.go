package dropby

import (
	"database/sql"
	"fmt"
	"testing"
	"time"
)

func TestGlobalSearchBrowser(t *testing.T) {
	// 旧消息位于最新一页之外。另建一个群，用它来模拟跨会话打开失败。
	s, room, m := fixture(t)
	if _, err := s.CreateConversation("另一个群", "group", []string{m.ID}, time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := s.Guard(room.ID, room.Revision, func(tx *sql.Tx) error {
		for i := 1; i <= 61; i++ {
			msg := userMessage(room, fmt.Sprintf("半导体 %d", i))
			msg.ID = fmt.Sprintf("item%d", i)
			msg.CreatedAt = time.Unix(int64(i), 0).UTC().Format(time.RFC3339)
			if err := insertMessage(tx, msg); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	runReaderBrowser(t, NewEngine(s, nil, testConfig()), "testdata/search-check.js")
}
