package browser

import "encoding/json"

// 一轮模型输出中的连续网页操作尚未经过成员确认。操作失败时以首个失败调用为据，
// 让成员在下一轮看到回执后重新决定。点击已完成但观察失败仍算成功。
type Batch struct{ blockedBy string }

func (b *Batch) Observe(callID, raw string, err error) {
	if b.blockedBy != "" {
		return
	}
	var receipt struct{ Status string }
	if err != nil || json.Unmarshal([]byte(raw), &receipt) != nil || receipt.Status != "succeeded" {
		b.blockedBy = callID
	}
}

func (b Batch) Skipped() map[string]any {
	if b.blockedBy == "" {
		return nil
	}
	return map[string]any{"browser": notExecuted(), "blocked_by_call_id": b.blockedBy, "reason": "同批前序浏览器操作未成功，未执行此操作"}
}
