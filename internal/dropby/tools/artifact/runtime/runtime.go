// Package appruntime 在没有网页打开时也能执行 HTML 作品声明的动作。
// 每次仅接收 JSON 快照，写入、冲突判断和身份选择仍由调用者完成。
package appruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/dop251/goja"
	"github.com/dop251/goja/parser"
	"golang.org/x/net/html"
)

// 普通页面脚本依赖 DOM，不能在服务端执行。按 HTML 的原始文本规则读取
// 首个动作块，保留 JS 中的比较符号、实体和注释，忽略其他脚本及页面内容。
func actionScript(source string) (string, error) {
	z := html.NewTokenizer(strings.NewReader(source))
	for {
		switch z.Next() {
		case html.ErrorToken:
			if z.Err() == io.EOF {
				// 普通 HTML 作品也可以被查询，空目录表示它没有声明动作。
				return "({actions:{}})", nil
			}
			return "", z.Err()
		case html.StartTagToken:
			tag, attrs := z.TagName()
			if string(tag) != "script" {
				continue
			}
			for attrs {
				key, value, more := z.TagAttr()
				attrs = more
				if string(key) == "type" && strings.EqualFold(strings.TrimSpace(string(value)), "application/dropby+javascript") {
					if z.Next() != html.TextToken {
						return "", errors.New("网页动作脚本为空")
					}
					return string(z.Text()), nil
				}
			}
		}
	}
}

// 仅复用这段固定调用代码。间接 eval 使作品在自己的全局作用域执行，数据
// 作为字符串参数传入，不能拼成 JS 代码。发现时序列化整个目录，原生 JSON
// 序列化会自然略去 run 函数，保留作者自定义的说明、参数及扩展信息。
var dispatch = goja.MustCompile("dropby", `
(function(source, name, state, actor, args) {
    const parse = JSON.parse, stringify = JSON.stringify, text = String;
    const has = Object.hasOwn, keys = Object.keys, array = Array.isArray;
    try {
        const actions = (0, eval)(source)?.actions;
        if (!actions || typeof actions !== 'object' || array(actions)) throw '网页需要声明 actions 对象';
        if (!name) {
            for (const key of keys(actions)) {
                if (!key || typeof actions[key]?.run !== 'function') throw '动作缺少名称或 run 函数 ' + key;
            }
            return stringify(actions);
        }
        if (!has(actions, name) || typeof actions[name]?.run !== 'function') throw '网页未提供动作 ' + name;
        const output = actions[name].run({state:parse(state), actor:parse(actor), args:parse(args)});
        if (!output || typeof output !== 'object' || array(output) || typeof output.then === 'function') {
            throw '网页动作需要同步返回包含 changes 或 result 的对象';
        }
        return stringify(output);
    } catch (e) {
        // 消息也在受取消信号控制的 JS 内取出，避免将带 getter 的异常对象带回 Go。
        let message = '网页动作发生异常';
        try { message = text(e?.message ?? e) } finally { throw message }
    }
})`, true)

// Evaluate 的 action 为空时仅发现动作。每次使用独立 VM，不提供宿主对象、
// 文件或网络接口，也不允许解析器从文件系统读取 sourceMappingURL。
func Evaluate(ctx context.Context, source string, action string, state, actor, args json.RawMessage) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	script, err := actionScript(source)
	if err != nil {
		return nil, err
	}
	vm := goja.New()
	vm.SetParserOptions(parser.WithDisableSourceMaps)
	stop := context.AfterFunc(ctx, func() { vm.Interrupt(ctx.Err()) })
	defer stop()

	wrapper, err := vm.RunProgram(dispatch)
	if err != nil {
		return nil, err
	}
	run, _ := goja.AssertFunction(wrapper)
	input := func(raw json.RawMessage) goja.Value {
		if raw == nil {
			return vm.ToValue("{}")
		}
		return vm.ToValue(string(raw))
	}
	value, err := run(goja.Undefined(), vm.ToValue(script), vm.ToValue(action), input(state), input(actor), input(args))
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		if ex, ok := err.(*goja.Exception); ok {
			return nil, errors.New(ex.Value().String())
		}
		return nil, err
	}
	result := json.RawMessage(value.String())
	if !json.Valid(result) || result[0] != '{' {
		return nil, fmt.Errorf("网页动作 %q 需要返回可序列化的 JSON 对象", action)
	}
	return result, nil
}
