# HTML 互动作品

## 读者怎么用

在聊天或「聊天成果」打开作品。声明进度摘要的作品会把当前存档的进度显示在卡片上。靠近阅读器顶部，点「存档」可切换、新建、复制和恢复进度。点「网页版本」可查看或恢复程序本身。两种恢复都会保留原有历史。引用网页邀请成员时，消息中的 `artifact_quote.instance` 表示要参与的存档。点击引用回到对应的存档，看到的是它当前的进度。

同一聊天、作品和存档名对应一份数据。换个窗口、关掉页面、重启服务都能接着用。每个已打开的页面保持自己的存档，本机浏览器记住下次打开用的名称。其他聊天收到同一版作品时，从自己的空白进度开始。下载得到原始 HTML，离开 Drop By 后没有本机的协作服务。

Drop By 仍是本机单用户。所有浏览器页签代表同一个真人。成员通过 `artifact_app` 使用自己的身份。各成员是否继续行动由原有聊天或工作流程决定，应用更新不会发消息或自动唤醒他们。多开浏览器不能模拟多个独立真人账号。

## 作品怎么接入

静态 HTML 沿用原来的预览和标注。已有页面要持久化，需把有意义的操作接入接口。比如把完成状态写入存档，悬停、动画帧和光标位置只在页面内保留。首屏从空对象读取，默认值由页面渲染。明确创建命名存档时会登记名称。普通浏览、读取或发现动作都不会新建进度。

```html
<meta name="description" content="每个人都可以留下一句话。">
<meta name="dropby:summary" content="summary">
<script src="/assets/dropby.js"></script>
<form><input placeholder="给大家留句话" required><button>保存</button></form>
<p role="alert"></p>
<ul></ul>
<script type="application/dropby+javascript">
({
  actions: {
    leave: {
      description: "留下或更新我自己的留言",
      parameters: {type:"object",properties:{text:{type:"string"}},required:["text"]},
      run({state,actor,args}) {
        if (!args.text?.trim()) throw Error("请填写留言")
        const note = {name:actor.name,text:args.text}
        const notes = {...state.notes,[actor.id]:note}
        return {
          changes: [
            {path:["notes",actor.id],value:note},
            {path:["summary"],value:Object.keys(notes).length+" 人留言"}
          ],
          caption:"更新了自己的留言",
          result:note
        }
      }
    }
  }
})
</script>
<script>
const list = document.querySelector('ul'), error = document.querySelector('[role=alert]')
dropby.state.subscribe('', state => {
  list.replaceChildren(...Object.values(state.notes || {}).map(note => {
    const row = document.createElement('li')
    row.textContent = note.name + ' · ' + note.text
    return row
  }))
}, e => error.textContent = e.message)
document.querySelector('form').onsubmit = async event => {
  event.preventDefault()
  try {
    await dropby.invoke('leave', {text:document.querySelector('input').value})
    error.textContent = ''
  } catch (e) { error.textContent = e.message }
}
</script>
```

应用可以在 HTML 中提供独立的 `<svg data-dropby-cover viewBox="0 0 640 320">` 插画。卡片优先显示它，也可使用站内封面图或静态首屏缩略图。纯脚本生成的页面没有静态内容时，仍能显示标题和摘要。预览不运行页面脚本。打开完整网页后，仍沿用原有的同源预览行为，页面脚本能访问本机聊天接口。

## 数据、动作和版本

- `dropby.instance` 是存档名，默认是空字符串。用 `await dropby.identity()` 取得 `{id,name}`。成员可以调用 `artifact_app` 的 `guide` 查阅生成方法，`describe` 取得动作目录，`invoke` 传入 `action` 和 `args`。读写使用当前聊天，也可以用 `conversation_id` 指定本人参与的聊天。
- `await dropby.state.get(path)` 返回值，缺失为 undefined。用 `read(path)` 可同时得到 value、found、revision、version 和 data_version。路径可以用对象键数组或点分字符串。空路径代表根。包含点号的键请使用数组。数组值整体替换，需要独立并发修改的项可按稳定的 ID 组织成对象。
- 直接用 `state.set(path,value)`、`state.remove(path)` 或 `state.patch(changes)` 修改。变更按顺序共同提交。相对于上一次读取，不相交的路径可以合并，覆盖同一路径或父子路径会返回 409。用 `state.subscribe(path,callback,onError)` 获取初值及后续更新，返回取消订阅函数。连接恢复会重新读取存档。
- `await dropby.invoke(name,args)` 返回动作的 result。首个动作脚本块求值得到包含 actions 的对象。每次由服务端启动独立的同步 JS 进程，仅传入 JSON。没有页面 DOM、网络或宿主文件接口。规则错误使用 throw Error，未成功的变更不写入。动作可只读，只有 changes 会改动存档。进程超时由 `app_action_timeout` 或 `DROPBY_APP_ACTION_TIMEOUT` 调整，默认 5s。进程使用服务所属系统用户，没有单独的系统内存配额。
- 同一存档的动作按顺序在最新数据上计算。需要和看到的进度完全一致时，给 invoke 的第三个参数传 `{base:revision}`。直接写入也可在最后一个参数指定 base。每次新操作有自己的 requestId。响应丢失时，可以用同一 requestId 和相同参数重试。成员工具的写入随原调用回执一起提交。
- `state.instances()` 列出存档，`state.history(after)` 返回指定进度序号以后的操作，`state.at(revision,path)` 重建历史值。成员使用对应的 `instances`、`history`、`at`，或 `create` 新建命名存档、指定 `from` 复制。用 `restore` 指定 base 和 target 恢复到目标序号。0 表示初始空数据。
- 更新 HTML 不会修改存档。需要改变数据格式时可声明 `migrate` 动作，处理 `args.fromVersion`、`args.toVersion` 和实际数据。应用存档中会提供主动迁移入口。以数据格式版次 data_version 判断是否迁移过，普通操作不会把上一版的数据标为已经升级。迁移时再次核对网页版本和进度序号。恢复和复制保留原有的数据格式版次。

## 本地验收

示例为普通 HTML 文件，见 [多人清单](../internal/dropby/testdata/apps/checklist.html)、[多人飞行棋](../internal/dropby/testdata/apps/flight.html) 和 [拼贴工坊](../internal/dropby/testdata/apps/studio.html)。下列命令在仓库根目录运行。第二条启动单独的体验页，用测试成员操作一次清单，不启动后台模型。已有服务占用该端口时直接打开现有页面即可。

```sh
go test ./internal/dropby ./internal/dropby/tools/artifact/runtime -count=1
DROPBY_APP_SHOWCASE=1 go test ./internal/dropby -run '^TestAppShowcase$' -v -timeout=0
```

访问 [本机体验页](http://127.0.0.1:18227/)。如需跨进程保留体验数据，启动时设置 `DROPBY_APP_SHOWCASE_DIR` 为独立测试目录的绝对路径。默认使用临时目录。
