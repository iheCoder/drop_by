package observe

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// 请求开始和结束分开写入。长输入/错误原文能从测光详情和活动详情读回，
// 补录的短字段也能与压缩字段共存。
func TestCompressedSnapshotRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "observe.sqlite")
	l, err := OpenLog(path)
	if err != nil {
		t.Fatal(err)
	}
	go l.Serve()
	input, output := strings.Repeat("输入资料\n", 2000), strings.Repeat("当时的错误详情。", 1200)
	run := l.BeginRun(Run{WorkID: "w"})
	tr := WithTrace(context.Background(), l, run)
	Current(tr).Write(Step{ID: "s", Kind: "request", Name: "input_tokens", Status: "started", Input: input})
	Current(tr).Write(Step{ID: "s", Status: "failed", Output: output})
	l.Close()
	db, err := OpenRead(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	in, out, err := Snapshot(db, "s")
	if err != nil || in != input || out != output {
		t.Fatalf("长快照读回不一致: %v", err)
	}
	var packed bool
	if err = db.QueryRow("SELECT typeof(input)='blob' AND typeof(output)='blob' FROM snapshots WHERE step_id='s'").Scan(&packed); err != nil || !packed {
		t.Fatal("未压缩", err)
	}
	events, err := (&Log{db: db}).ActivityEvents([]string{"w"}, true)
	if err != nil || len(events) != 1 || events[0].Output != output {
		t.Fatal("活动失败详情未解压", err)
	}
}
