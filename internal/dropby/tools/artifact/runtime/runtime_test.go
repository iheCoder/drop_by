package appruntime

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// 页面脚本依赖 DOM，动作块可独立读取。发现只返回元数据，不应执行 run。
// 调用再从 JSON 读取含特殊符号和长文本的真实参数，核对结果及局部变更。
func TestDiscoverAndRun(t *testing.T) {
	const page = `<!doctype html>
<script>document.title = '网页自己的脚本'</script>
<!-- <script type="application/dropby+javascript">null</script> -->
<SCRIPT data-test TYPE=" Application/Dropby+Javascript ">
    ({
        actions:{
            sign:{
                description:'签名',
                parameters:{type:'object',properties:{note:{type:'string'}}},
                custom:{label:'附言 &amp; 署名'},
                run({state,actor,args}) {
                    if (state.count < 1) throw Error('尚未开始')
                    return {
                        changes:[{path:['entries', actor.id], value:args.note}],
                        result:{author:actor.name, prior:state.count},
                        extra:[null, true, -3.5, args.more]
                    }
                }
            }
        }
    })
</SCRIPT>
<script type="application/dropby+javascript">throw Error('不应执行第二块')</script>`
	catalog, err := Evaluate(t.Context(), page, "", nil, nil, nil)
	if err != nil || string(catalog) != `{"sign":{"description":"签名","parameters":{"type":"object","properties":{"note":{"type":"string"}}},"custom":{"label":"附言 &amp; 署名"}}}` {
		t.Fatalf("发现动作失败: %s %v", catalog, err)
	}
	note := strings.Repeat("🎨\n", 10000) + `尾部</script>");throw Error("测试")`
	args, err := json.Marshal(map[string]any{"note": note, "more": false})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := Evaluate(t.Context(), page, "sign", json.RawMessage(`{"count":2}`), json.RawMessage(`{"id":"ax.2","name":"阿星"}`), args)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Changes []struct {
			Path  []string
			Value string
		}
		Result struct {
			Author string
			Prior  int
		}
		Extra json.RawMessage
	}
	if err = json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Changes) != 1 || strings.Join(out.Changes[0].Path, "/") != "entries/ax.2" || out.Changes[0].Value != note ||
		out.Result.Author != "阿星" || out.Result.Prior != 2 || string(out.Extra) != `[null,true,-3.5,false]` {
		t.Fatal("原始输入、变更或扩展结果丢失")
	}
	if _, err := Evaluate(t.Context(), page, "sign", json.RawMessage(`{"count":0}`), nil, nil); err == nil || err.Error() != "尚未开始" {
		t.Fatalf("错误没有原样返回: %v", err)
	}
}

// 全局对象只活在当前调用内，以防另一个人在不同作品里看到上次的变量。
func TestIndependentRuntime(t *testing.T) {
	const source = `<script type="application/dropby+javascript">
    ({actions:{inspect:{run({args}) {
        if (globalThis.earlier || typeof require !== 'undefined' || typeof process !== 'undefined' || typeof fetch !== 'undefined') throw Error('宿主泄漏')
        globalThis.earlier = true
        return {result:[Array.isArray(args), typeof args.Export, Math.random() >= 0, Date.now() > 0]}
    }}}})
    </script>`
	for i := 0; i < 2; i++ {
		got, err := Evaluate(t.Context(), source, "inspect", nil, nil, json.RawMessage("[1,2]"))
		if err != nil || string(got) != `{"result":[true,"undefined",true,true]}` {
			t.Fatalf("第 %d 次不独立: %s %v", i+1, got, err)
		}
	}
}

func TestInvalidScript(t *testing.T) {
	if got, err := Evaluate(t.Context(), "<script>throw Error('普通网页')</script>", "", nil, nil, nil); err != nil || string(got) != "{}" {
		t.Fatalf("普通网页发现: %s %v", got, err)
	}
	for name, tc := range map[string]struct{ script, action string }{
		"语法错误":     {"({", ""},
		"缺少目录":     {"({})", ""},
		"错误的目录":    {"({actions:[]})", ""},
		"缺少处理器":    {"({actions:{name:{}}})", ""},
		"异步处理器":    {"({actions:{name:{async run(){return {}}}}})", "name"},
		"循环引用":     {"({actions:{name:{run(){const out={};out.loop=out;return out}}}})", "name"},
		"未声明的原型方法": {"({actions:{}})", "constructor"},
		"非字符串异常":   {"throw {get message(){throw '读取失败'}}", "name"},
	} {
		t.Run(name, func(t *testing.T) {
			src := `<script type="application/dropby+javascript">` + tc.script + "</script>"
			if got, err := Evaluate(t.Context(), src, tc.action, nil, nil, nil); err == nil || got != nil {
				t.Fatalf("非法脚本没有报错: %s %v", got, err)
			}
		})
	}
}

// 调用者的取消需要同时覆盖脚本初始化和动作调用。不能只在执行完成后才检查 ctx。
func TestInterrupt(t *testing.T) {
	cancelCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Evaluate(cancelCtx, "", "", nil, nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("忽略取消信号: %v", err)
	}
	for _, body := range []string{"while(true){}", "({actions:{loop:{run(){while(true){}}}}})", "throw {get message(){while(true){}}}"} {
		ctx, stop := context.WithTimeout(t.Context(), 40*time.Millisecond)
		_, err := Evaluate(ctx, `<script type="application/dropby+javascript">`+body+"</script>", "loop", nil, nil, nil)
		stop()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("未中断脚本: %v", err)
		}
	}
}
