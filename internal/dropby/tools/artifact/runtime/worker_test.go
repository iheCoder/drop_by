package appruntime

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

// 用真实的测试二进制启动独立进程。动作卡死时回收该进程，随后其他调用仍能执行。
// 核对跨进程传递的目录、JSON 参数、错误原文与包含 HTML 字符的结果。
func TestRunInWorker(t *testing.T) {
	const page = `<script type="application/dropby+javascript">
    ({actions:{
        post:{description:"记录",run({state,actor,args}){
            if (state.busy) throw new Error('请稍后再试')
            return {changes:[{path:['by',actor.id],value:args.text}],result:state.total + 1}
        }},
        loop:{run(){while(true){}}}
    }})
    </script>`
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	_, err := Run(ctx, page, "loop", nil, nil, nil)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("子进程未按期终止: %v", err)
	}
	if raw, err := Run(t.Context(), page, "", nil, nil, nil); err != nil || string(raw) != `{"post":{"description":"记录"},"loop":{}}` {
		t.Fatalf("动作发现失败: %s %v", raw, err)
	}
	if raw, err := Run(t.Context(), page, "post", json.RawMessage(`{"busy":true}`), nil, nil); err == nil || err.Error() != "请稍后再试" || raw != nil {
		t.Fatalf("规则异常丢失: %s %v", raw, err)
	}
	raw, err := Run(t.Context(), page, "post", json.RawMessage(`{"total":1}`), json.RawMessage(`{"id":"成员"}`), json.RawMessage(`{"text":"<i>🌱</i>"}`))
	if err != nil || string(raw) != `{"changes":[{"path":["by","成员"],"value":"<i>🌱</i>"}],"result":2}` {
		t.Fatalf("运行结果丢失: %s %v", raw, err)
	}
}
