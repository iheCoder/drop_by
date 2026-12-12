package artifact

import (
	"encoding/json"

	"drop_by/internal/dropby/model"
	"drop_by/internal/dropby/tools"
)

const AppName = "artifact_app"

type AppArgs struct {
	ID, Op, Action, Instance string
	Room                     string `json:"conversation_id"`
	Path                     []string
	Version                  int
	Base                     *int64
	After                    int64
	From                     *string
	Target                   *int64
	Args                     json.RawMessage
}

// 程序按需提供自己的操作目录。工具参数不枚举玩法，也不要求成员先把整份 HTML 读进上下文。
func App() model.ToolDefinition {
	return tools.Deferred(tools.Define(AppName, "以你自己的身份使用 HTML 作品。guide 读取制作方法，无需 id。describe 发现作品操作和参数，read 读取实时进度，history 查操作记录，invoke 按作品规则执行动作，无需打开浏览器。instances 列出存档，create 新建或复制，at 读取历史进度，restore 恢复进度并保留历史（需 base）。", map[string]any{
		"op":              map[string]any{"type": "string", "enum": []string{"guide", "describe", "read", "history", "invoke", "instances", "at", "create", "restore"}},
		"id":              tools.Text("作品 ID"),
		"conversation_id": tools.Room(),
		"from":            tools.Text("create 可选，复制此存档的进度，空字符串指默认存档，省略则从头开始"),
		"target":          map[string]any{"type": "integer", "description": "at 或 restore 的目标进度序号，0 为初始状态"},
		"instance":        tools.Text("存档名称，省略为本聊天的默认存档"),
		"version":         map[string]any{"type": "integer", "description": "执行动作所依据的程序版次，省略时使用该聊天能看到的最新版"},
		"base":            map[string]any{"type": "integer", "description": "可选，要求操作前的进度 revision，已变化则返回冲突"},
		"path":            map[string]any{"type": "array", "items": map[string]string{"type": "string"}, "description": "read 按对象键逐层读取，省略读取全部"},
		"after":           map[string]any{"type": "integer", "description": "history 只查此进度序号之后的操作"},
		"action":          tools.Text("invoke 要执行的操作名，见 describe"),
		"args":            map[string]any{"type": "object", "description": "按作品说明传入的原始动作参数"},
	}, "op"), "web_apps", "制作、查阅、操作 HTML 互动作品，和其他人共同使用存档")
}

// 生成指导仅在主动查阅时进入模型上下文，普通讨论无需携带整套接口。
const Guide = `用 save_artifact 保存完整 HTML。在页面逻辑之前引入 <script src="/assets/dropby.js"></script>。初始状态是 {}，默认数据在渲染时补足，首次实际修改才存档。每次打开或状态变化由 dropby.state.subscribe('', (state,meta)=>render(state), onError) 通知，返回取消订阅函数。await dropby.identity() 返回 {id,name}，dropby.instance 是当前存档名。
用 await dropby.invoke(name,args) 发起操作，得到 result。错误会抛出，界面要能显示。把人与角色共用的规则放进一个独立脚本块，示意如下，操作名、参数、数据结构由作品决定。
<script type="application/dropby+javascript">
({actions:{save:{description:"保存自己的内容",parameters:{type:"object",properties:{text:{type:"string"}}},run({state,actor,args}){return {changes:[{path:["notes",actor.id],value:args.text}],result:{by:actor.name}}}}}})
</script>
脚本的值是含 actions 的对象。每次运行是全新的同步 JavaScript 环境，不依赖 DOM、网络、页面变量和闭包外的函数。用 throw Error 说明规则错误。读操作可返回 {result:...}。动作可返回 caption 字符串，用一句话说明这次改动，方便在进度记录中辨认。变更按数组顺序原子提交，删除用 {path:[...],remove:true}。只有 changes 会落库。成员可通过 artifact_app 发现并调用动作，没人打开页面也可运行。
普通交互也可用 await dropby.state.get(path)、set(path,value)、remove(path)、patch(changes)；path 是对象键数组或点分字符串，数组值整体替换。需要防止过期提交时用 await dropby.state.read(path) 得到 {value,revision,found}，写入或 invoke 的最后一个可选参数传 {base:revision}。每个聊天和存档独立，改版保留进度。通过 await dropby.state.instances() 可查各存档上次写入的程序版次 version、数据格式版次 data_version 和进度 revision；await dropby.state.at(revision,path) 可回看。需要变更旧数据结构时可声明名为 migrate 的普通动作，以 args.fromVersion、args.toVersion 和实际 state 判断如何迁移。服务端按存档格式和网页版本补齐省略的版次，已迁移或版次不符时返回冲突。阅读器允许用户主动执行迁移，打开页面不会自动写入。
可在 HTML 提供 <meta name="description" content="作品介绍">、带 data-dropby-cover 的独立 SVG 封面（建议 2:1），以及 <meta name="dropby:summary" content="summary">，让聊天卡实时展示存档根对象中名为 summary 的文本。普通预览卡片不运行脚本。send_message 设 inline 为 true 时，同一份 HTML 直接在聊天里运行。`
