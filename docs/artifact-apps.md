# HTML 互动作品

## 读者怎么用

在聊天或「聊天成果」打开作品。声明进度摘要的作品会把当前存档的进度显示在卡片上。靠近阅读器顶部，点「存档」可切换、新建、复制和恢复进度。点「网页版本」可查看或恢复程序本身。两种恢复都会保留原有历史。引用网页邀请成员时，消息中的 `artifact_quote.instance` 表示要参与的存档。点击引用回到对应的存档，看到的是它当前的进度。

同一聊天、作品和存档名对应一份数据。换个窗口、关掉页面、重启服务都能接着用。每个已打开的页面保持自己的存档，本机浏览器记住下次打开用的名称。其他聊天收到同一版作品时，从自己的空白进度开始。下载得到原始 HTML，离开 Drop By 后没有本机的协作服务。

Drop By 仍是本机单用户。所有浏览器页签代表同一个真人。成员通过 `artifact_app` 使用自己的身份。各成员是否继续行动由原有聊天或工作流程决定，应用更新不会发消息或自动唤醒他们。多开浏览器不能模拟多个独立真人账号。

## 分享同一份 HTML

成员使用 `save_artifact` 保存一次，把回执里的 `tool_run_id` 放进 `send_message` 的 `evidence`。希望读者直接在消息里操作时，可以这样发。

```json
{
  "messages": ["行李准备好就直接勾上吧。"],
  "evidence": ["tool_…"],
  "inline": true
}
```

省略 `inline` 或设为 `false`，仍然显示原来的预览卡片。这个选择只属于本次发送。一次发送多条消息时，每条仍保留原来的成果引用，最后一条内嵌所附的 HTML。Markdown、旧消息和「聊天成果」列表保持原来的展示方式。

网页接近可见区域才会运行，消息按内容调整高度。鼠标移入后点左侧展开按钮可进入完整阅读器，键盘聚焦或触屏也可打开。已操作的网页在当前聊天中保留输入，切换聊天或重新打开时，持久进度取自同一份存档。无需额外编写聊天视图。普通 HTML 即使不用存档接口也能内嵌，临时变量和未保存输入不会自动跨页面保留。

内嵌网页在独立来源的 iframe 中运行，支持脚本和表单，不能直接访问聊天 DOM 或依赖宿主的浏览器存储。`/assets/dropby.js` 通过聊天页访问这份作品的存档，跟完整阅读器共享进度。完整页面沿用原来的同源行为。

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

应用可以在 HTML 中提供独立的 `<svg data-dropby-cover viewBox="0 0 640 320">` 插画。卡片优先显示它，也可使用站内封面图或静态首屏缩略图。纯脚本生成的页面没有静态内容时，仍能显示标题和摘要。普通预览卡片不运行页面脚本。打开完整网页后，仍沿用原有的同源预览行为，页面脚本能访问本机聊天接口。

## 数据、动作和版本

- `dropby.instance` 是存档名，默认是空字符串。用 `await dropby.identity()` 取得 `{id,name}`。成员可以调用 `artifact_app` 的 `guide` 查阅生成方法，`describe` 取得动作目录，`invoke` 传入 `action` 和 `args`。读写使用当前聊天，也可以用 `conversation_id` 指定本人参与的聊天。
- `await dropby.state.get(path)` 返回值，缺失为 undefined。用 `read(path)` 可同时得到 value、found、revision、version 和 data_version。路径可以用对象键数组或点分字符串。空路径代表根。包含点号的键请使用数组。数组值整体替换，需要独立并发修改的项可按稳定的 ID 组织成对象。
- 直接用 `state.set(path,value)`、`state.remove(path)` 或 `state.patch(changes)` 修改。变更按顺序共同提交。SDK 按路径记住读到或写入的进度，读取父对象也涵盖子项，读取或写入子项只更新这一支。批量修改逐项核对各自的依据，不相交的路径可以合并，覆盖同一路径或父子路径会整批返回 409。用 `state.subscribe(path,callback,onError)` 获取初值及后续更新，返回取消订阅函数。连接恢复会重新读取存档。并发读取、订阅或写入同一字段或其父子路径时，若旧响应晚到，SDK 会先重读原路径，避免页面回退到旧值。
- 同一存档首次遇到过期写入时，服务端从相关历史建立内存索引，记录各路径最近一次直接修改和子树修改的进度。后续写入提交后增量更新，更早的草稿只需补读缺少的历史。重启后按需重建，原有存档和历史格式保持不变。
- `await dropby.invoke(name,args)` 返回动作的 result。首个动作脚本块求值得到包含 actions 的对象。每次由服务端启动独立的同步 JS 进程，仅传入 JSON。没有页面 DOM、网络或宿主文件接口。规则错误使用 throw Error，未成功的变更不写入。动作可只读，只有 changes 会改动存档。进程超时由 `app_action_timeout` 或 `DROPBY_APP_ACTION_TIMEOUT` 调整，默认 5s。进程使用服务所属系统用户，没有单独的系统内存配额。
- 同一存档的动作按顺序在最新数据上计算。需要和看到的进度完全一致时，给 invoke 的第三个参数传 `{base:revision}`。直接写入也可在最后一个参数指定整批的 base。如果订阅刷新时仍保留未提交的输入，请在开始编辑时记下 revision，保存草稿时显式传入这个 base。每次新操作有自己的 requestId。响应丢失时，可以用同一 requestId 和相同参数重试。即使网页已重新打开，已提交的操作也会返回原回执。若请求没有送达，同一页面会保留首次提交的自动依据。跨页面恢复未送达的草稿时，请连同原来的显式 base 一起保存和重试。收到 409 表示本次修改未写入，请核对最新内容后用新操作号提交。成员工具的写入随原调用回执一起提交。
- `state.instances()` 列出存档，`state.history(after)` 返回指定进度序号以后的操作，`state.at(revision,path)` 重建历史值。成员使用对应的 `instances`、`history`、`at`，或 `create` 新建命名存档、指定 `from` 复制。用 `restore` 指定 base 和 target 恢复到目标序号。0 表示初始空数据。
- 更新 HTML 不会修改存档。需要改变数据格式时可声明 `migrate` 动作，处理 `args.fromVersion`、`args.toVersion` 和实际数据。应用存档中会提供主动迁移入口。以数据格式版次 data_version 判断是否迁移过，普通操作不会把上一版的数据标为已经升级。真人和成员共用同一套迁移检查。服务端按实际存档和网页补齐省略的 fromVersion、toVersion，已是当前格式或传入版次不符时返回冲突，不执行脚本。传入 base 时也核对进度序号。恢复和复制保留原有的数据格式版次。已清空但有历史的存档复制后，从一条独立的「复制进度」记录开始。从未写入的空白存档复制后仍没有操作记录。

## 本地验收

示例为普通 HTML 文件，见 [多人清单](../internal/dropby/testdata/apps/checklist.html)、[多人飞行棋](../internal/dropby/testdata/apps/flight.html) 和 [拼贴工坊](../internal/dropby/testdata/apps/studio.html)。下列命令在仓库根目录运行。第二条启动单独的体验页，用测试成员操作一次清单，不启动后台模型。已有服务占用该端口时直接打开现有页面即可。

```sh
go test ./internal/dropby ./internal/dropby/tools/artifact/runtime -count=1
DROPBY_APP_SHOWCASE=1 go test ./internal/dropby -run '^TestAppShowcase$' -v -timeout=0
```

访问 [本机体验页](http://127.0.0.1:18227/)。清单在聊天中直接操作，飞行棋和拼贴工坊点击卡片打开。可用 `DROPBY_APP_SHOWCASE_PORT` 指定其他本机端口。如需跨进程保留体验数据，启动时设置 `DROPBY_APP_SHOWCASE_DIR` 为独立测试目录的绝对路径。默认使用临时目录。

真实模型验收默认跳过。显式设置 `DROPBY_LIVE_INLINE=1` 并运行 `go test ./internal/dropby -run '^TestLiveInlineChecklist$' -count=1 -v -timeout=8m` 会使用已配置的模型，产生实际费用。测试使用合成成员和独立账本，测试预算取配置值与 0.65 美元的较小者。可指定 `DROPBY_INLINE_DATA_DIR` 为新的独立目录，随后用上面的体验服务打开这个目录，检查模型实际生成的网页和操作结果。
