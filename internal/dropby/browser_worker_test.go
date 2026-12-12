package dropby

import (
	"encoding/json"
	"strings"
	"testing"
)

// Worker 回传了 JSON 并不等于网页操作成功。快照失败则仍可能有已完成的操作。
func TestBrowserWorkerConfirmation(t *testing.T) {
	for _, tc := range []struct {
		raw, execution string
		success        bool
	}{
		{"null", "unconfirmed", false},
		{"{}", "unconfirmed", false},
		{`{"result":null}`, "unconfirmed", false},
		{`{"result":{}}`, "unconfirmed", false},
		{`{"result":{"screenshot":{"data":"XYZ"}}}`, "unconfirmed", false},
		{`{"result":{"execution":"unconfirmed","activity":{"title":"test"}}}`, "unconfirmed", false},
		{`{"result":{"execution":"not_executed"}}`, "not_executed", false},
		{`{"result":{"execution":"completed","observation_error":"failed"}}`, "completed", true},
	} {
		var reply workerReply
		if err := json.Unmarshal([]byte(tc.raw), &reply); err != nil {
			t.Fatal(err)
		}
		_, err := reply.confirm()
		if (err == nil) != tc.success || !strings.Contains(string(reply.Result), tc.execution) {
			t.Errorf("回执 %s 错判为 %s, %v", tc.raw, reply.Result, err)
		}
		if strings.Contains(tc.raw, "screenshot") && strings.Contains(string(reply.Result), "worker_result") {
			t.Error("截图偏离了回读路径")
		}
		if strings.Contains(tc.raw, "activity") && !strings.Contains(string(reply.Result), "test") {
			t.Error("丢失执行证据")
		}
	}
}
