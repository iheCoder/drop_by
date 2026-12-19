package browser

import (
	"drop_by/internal/dropby/model"
	"drop_by/internal/dropby/tools"
)

// 页面引用来自 Playwright 当前快照。成员自行决定查看、操作、切页和重新观察的时机。
func Definition() model.ToolDefinition {
	contextFields := map[string]any{"ancestors": map[string]string{"type": "integer"}, "siblings": map[string]string{"type": "boolean"}}
	after := map[string]any{
		"ref":        tools.Text("观察区域编号，省略看全页"),
		"view":       map[string]string{"type": "string"},
		"compare_to": map[string]string{"type": "string"},
		"report":     map[string]string{"type": "string"},
		"context":    map[string]any{"type": "object", "properties": contextFields},
	}
	return tools.Deferred(tools.Define("browser", "操作本地浏览器。wait 可以等你指定的条件，也可以替你留意网页，值得你回来看看时再叫你。goto 打开网址，observe 阅读或比较页面，find 按文字查找，events 回看网络、页面变化和运行消息，inspect 查看元素或事件，screenshot 查看画面或指定元素原图，点击、输入、按键、滚动等按当前快照里的 ref 定位。页面变化后用新引用。tabs 查看成员标签组和可操作页面（可接续用户移入组的网页），new 新建，close 关闭。标签页会跨工作保留。用完且无需接续的页面可以关闭，需要后续接续的可以保留。", map[string]any{
		"action":           map[string]any{"type": "string", "enum": []string{"tabs", "new", "close", "goto", "back", "forward", "reload", "observe", "find", "inspect", "events", "screenshot", "click", "fill", "press", "hover", "scroll", "wait"}},
		"tab":              tools.Text("默认延续本项工作的操作页。弹窗不切页，跨工作或重连可从 tabs 选择标签页 ID 再 observe。无当前页时 goto 使用新页面。导航超时可查看 observed_page 中的实际网址和可用快照，页面可能仍在变化。changed_tabs 标明新页和来源变化，source 为 this_work 本工作创建、other_work 其他工作创建、popup 弹窗、unknown 来源未确认（含用户移入或重连的页）"),
		"description":      tools.Text("可选，简述这一步想对什么对象做什么，供最近行动回看"),
		"url":              tools.Text("goto 目标地址，new 时可选"),
		"ref":              tools.Text("元素编号。wait 可只等这个元素或只看这片区域，observe 可指定局部，scroll 可指定滚动区域，press 省略则在页面按键"),
		"text":             tools.Text("fill 填写的内容，find 查找的文字，wait 等待网页上出现的文字。图标按钮可以直接用 ref"),
		"state":            map[string]any{"type": "string", "enum": []string{"visible", "hidden", "attached", "detached", "clickable", "editable", "enabled", "disabled", "checked", "unchecked", "load", "domcontentloaded", "networkidle"}, "description": "wait 等文字或元素出现（默认 visible）、隐藏或消失（hidden）、加入或移出网页结构（attached、detached）。也能等到可点击、可输入、启用、禁用、勾选或取消勾选。没有指定目标时等页面加载，默认 load，也可选 domcontentloaded 或 networkidle。"},
		"change":           map[string]any{"type": "string", "enum": []string{"added", "updated", "stable"}, "description": "wait 等新内容出现（added）、内容发生变化（updated）或保持不变（stable）。默认看正文，从现在或 compare_to 的记录开始比较。"},
		"stable_ms":        map[string]any{"type": "integer", "minimum": 0, "description": "stable 要连续多久没有变化，默认 1000 毫秒。"},
		"time":             map[string]any{"type": "integer", "minimum": 0, "description": "wait 只等指定的毫秒数。"},
		"timeout":          map[string]any{"type": "integer", "minimum": 0, "description": "wait 最多等多少毫秒，默认 30000，0 不限。"},
		"interval_ms":      map[string]any{"type": "integer", "minimum": 1, "description": "wait 每隔多少毫秒检查内容。interest 默认 500，change 默认 100。"},
		"interest":         tools.Text("你现在在做什么，想留意什么？"),
		"since":            tools.Text("events 从该 browser 操作的工具记录 ID 起查，省略查本次连接留存记录。"),
		"detail":           map[string]any{"type": "boolean", "description": "events 附本页变化原文和异常堆栈"},
		"kind":             map[string]any{"description": "events 筛选事件，interest 选择还想留意的事件。指定 ref 时默认只看区域内的网页变化，另选的网络、控制台等事件来自整个标签页。", "type": "array", "items": map[string]any{"type": "string", "enum": []string{"network", "console", "pageerror", "change", "popup"}}},
		"query":            tools.Text("events 在已记录的事件内容中查找文字"),
		"offset":           map[string]any{"type": "integer", "minimum": 0},
		"limit":            map[string]any{"type": "integer", "minimum": 1, "description": "events 每页条数，默认 30。wait 每批变化的预览字符数，默认 4000，原文另存"},
		"event":            tools.Text("inspect 按 events 返回的 event 编号查详情。重连后可用 external_recall 回读已保存的观察。"),
		"fields":           map[string]any{"type": "array", "items": map[string]string{"type": "string"}, "description": "网络响应 JSON 字段名或 /data/code 这样的路径"},
		"body":             map[string]any{"type": "boolean", "description": "查看完整网络响应正文"},
		"include":          map[string]any{"type": "array", "items": map[string]any{"type": "string", "enum": []string{"attributes", "state", "geometry", "scroll"}}, "description": "inspect 默认全选。geometry 含所在文档的中心点命中对象，scroll 含祖先与页面。省略 ref 查看页面根节点。"},
		"context":          map[string]any{"type": "object", "description": "inspect、局部 observe 或 find 额外查看上级层数和相邻元素", "properties": contextFields},
		"view":             tools.Text("看页面结构（structure）、正文（text）或链接（links），可逗号组合。观察默认看结构，等变化默认看正文。"),
		"compare_to":       tools.Text("同标签同区域的 browser 记录 ID，可供 observe 或 wait 的 change、interest 对比，archived_fields 中的原件用 external_recall 的 path=/result/archive/字段名 回读"),
		"report":           tools.Text("比较默认 changes，both 同时返回本次原文"),
		"observe_after":    map[string]any{"type": "object", "description": "操作后按 observe 的方式选择观察区域、视角或比较基准", "properties": after},
		"key":              tools.Text("press 的按键或组合键"),
		"dx":               map[string]any{"type": "number", "description": "滚动的水平像素，默认 0"},
		"dy":               map[string]any{"type": "number", "description": "垂直滚动像素，向下为正。默认滚一屏，有 ref 按它所在的纵向滚动区，其他情况按窗口。仅水平滚动传 0"},
		"snapshot":         map[string]any{"type": "boolean", "description": "等内容变化或用 interest 时默认只回报触发变化，其他操作默认附结构。完全相同时可返回原记录号。true 要求完整快照，false 关闭自动附带。截图默认不附。"},
		"options":          tools.Text("Playwright 原生选项的 JSON 字符串。screenshot 可传 fullPage、clip、scale、type 等，mask 用 ref 数组，文件由系统保存。"),
		"snapshot_options": tools.Text("可选 ariaSnapshot 原生选项 JSON 对象字符串，默认 mode=ai 带元素编号"),
	}, "action"), "local_browser", "需要操作网页、查看截图或访问已登录的网站时，可用本地浏览器。")
}
