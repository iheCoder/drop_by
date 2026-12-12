# Drop By 本地浏览器实验

## 正式入口与复验

正式接入说明见 [项目 README](../../../../../README.md#可选的本地浏览器)。正式服务从 `internal/dropby/tools/browser/main.mjs` 启动，测试页、临时 Chrome 及一次性实验入口都在 `internal/dropby/tools/browser/test/`。以下命令从仓库根目录运行，使用独立浏览器配置和本地测试页，无模型费用。需要本机已安装扩展及 Chrome for Testing，安装命令见下方“本机重跑”。

```sh
npm --prefix internal/dropby/tools/browser run test:worker
DROPBY_BROWSER_ACTIVITY_TEST=1 go test -race -count=1 -run '^TestBrowser' ./internal/dropby
```

覆盖实际服务调度、工具发现、同一群工作中两位成员并发、工作切换、终止等待中的点击、重连、草稿和用户主动移入的标签页。测试程序只在临时配置中模拟用户更改 Chrome 标签组，正式工具不拥有改变其他分组的能力。

`TestBrowserStreamObservation` 在本地测试页控制第二轮内容的到达顺序。页面加载、首段出现、上一轮复制按钮可见、当前轮旧控件消失都可能早于本轮结束。测试同时传 `ref` 和 `text` 在第二轮区域内等待反馈，再用局部 `observe` 核对随机尾句或重试按钮。这项测试验证了通用操作能取回这些证据，不能推断任意网站已经生成完毕。

需要真实模型时，沿用下文第二轮的环境变量，加上 `DROPBY_BROWSER_ACTIVITY_TEST=1 DROPBY_BROWSER_MODE=engine`。指定独立的新目录。此模式运行正式 `NewEngine` 和工作处理流程，使用临时 Chrome 和本地测试网站。显式提供 `DROPBY_BROWSER_TASK` 时执行自定义任务。真实模型会计费，测试报告可能包含页面内容。

### 2026-12-12 正式执行路径验收

使用裴船的人格副本、两份独立库和临时 Chrome，模型为 OpenAI gpt-6.1-terra。通过正式引擎获得浏览器，同时保留搜索、读页和原有成员工具。只向实验私聊发送结果。两次都核对了原始页面回执和实际回复。

| 场景 | 浏览器操作 | 模型请求 | 输入 | 缓存命中 | 输出 | 本地结算（美元） |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 本地测试站搜索、打开讨论、滚动、截图、展开并找回随机回信编号 | 9 | 11 | 111774 | 87037 | 393 | 0.037077 |
| 从 Ask HN 进入[公开讨论](https://news.ycombinator.com/item?id=50854831)，给出[评论](https://news.ycombinator.com/item?id=50863743)作者、链接和内容概述 | 2 | 5 | 139790 | 36780 | 538 | 0.133132 |

16 笔用量均为 settled，按实验库 cost_micros 合计 0.170209 美元，未核对供应商发票。没有访问日常账号或在真实网站上执行互动。另用本地模拟模型、两个并发成员和真实浏览器验证同一群工作内的登录态、草稿、操作对象及回执。未在正式服务上部署。

### 配对账号上的两次工作

`engine-daily` 会向真实模型发送网页内容，并可能实际改变登录账号中的数据。只在明确需要这种验收时单独运行。使用项目根目录、指定的配置文件和新实验目录。服务的配置文件保持不变，实验只在内存中开启浏览器，沿用配置的 Profile、配对方式和退出宽限期。正式数据库只读指定成员的名字与人格。

```sh
export DROPBY_CONFIG="$PWD/config.yaml"
export DROPBY_BROWSER_SOURCE="$PWD/data/dropby.sqlite"
export DROPBY_BROWSER_MEMBER="<现有成员 ID>"
export DROPBY_BROWSER_TRIAL_DIR="$PWD/test-results/browser-daily-$(date +%s)"
export DROPBY_BROWSER_MODE=engine-daily
export DROPBY_BROWSER_TASK="<第一项工作，说明要去的网站与目标>"
export DROPBY_BROWSER_FOLLOWUP="<回到上一项工作所在网页核对内容的要求>"
go test -count=1 -timeout=30m -run '^TestLiveBrowserMember$' -v ./internal/dropby
```

两次分别使用正式的 `NewEngine`、`Submit`、`dispatch` 和成员工具。第一项工作完成后断开连接，再提交下一条消息。复用同一实验库和私聊。测试核对两项工作的完成状态、浏览器调用、私聊回复和实验前后人物正文。终端报告每项工作的已结算金额及待核对笔数。完整操作与回执、消息、用量分别留在实验目录下 `dropby.sqlite` 的 `tool_runs`、`messages`、`usage_calls`，不另行打印或导出日常账号内容。

验收还要核对两项工作的实际页面和回复。确认每次提交的正文和次数、回答末尾、重新接入后的页面地址和新快照。只列出标签组也算一次成功的工具调用，自动测试通过无法证明成员阅读了正确的页面。费用统计要包括整理上下文等辅助请求，核对整库状态。

### 2026-12-12 日常 ChatGPT 两次工作验收

使用已有成员的人格副本、独立私聊和实验库，沿用已配对的 Chrome。模型为 OpenAI gpt-6.1-terra。首轮任务要求新建对话，询问两家芯片公司的竞争关系，等回答结束后追问 HBM 长期需求。下一项工作要求回原网页核对第一答，不再提问。

| 工作 | 用时 | 浏览器成功 / 总调用 | 模型请求 | 输入 | 缓存命中 | 输出 | 本地结算（美元） |
|---|---:|---:|---:|---:|---:|---:|---:|
| 新建、提问、追问和回复 | 9 分 23 秒 | 44 / 46 | 50 | 1,945,153 | 1,632,029 | 3,552 | 0.470801 |
| 重新连接并核对原文 | 41 秒 | 2 / 3 | 5 | 407,039 | 370,097 | 805 | 0.068707 |
| 合计 | 10 分 04 秒 | 46 / 49 | 55 | 2,352,192 | 2,002,126 | 4,357 | 0.539508 |

- 工作窗口记录了按需展开的 `browser`。第一项工作点击新对话，在网页输入区填写，两次点击发送。等待阶段一次无效加载参数、一次等待元素消失超时，随后重新观察。第一答的生成按钮消失，出现该回答的复制按钮及末段，再填写追问。第二答也核对到末段和对应的操作按钮。
- 第二项工作显式引用旧页号，被拒绝且未执行。成员调用 `tabs` 选择新编号，重新 `observe`。两次工作最后的快照具有相同的站内对话地址，页号不同。两次填写的原文在这两份快照中均各出现一次，两段回答的末尾均匹配。第二项工作只查看，没有再次提问。两次均在实验私聊发回一条消息，抽查所引用的数字、前提和段落与网页相符。只核验了网页操作及转述，未核实网页回答中的产业判断。
- 55 笔均为 `settled`，含一次上下文压缩 0.083014 美元。没有未结算记录。按本地用量和定价计算，未与供应商发票核对，不含网页账号的订阅或额度消耗。真实对话留在该账号内，未将对话地址、账号页面或原始数据库放入仓库。
- 首项工作运行时暴露了定时等待被误解为页面加载的问题。25 次 `{"time":20000}` 未实际等待指定时长，导致多次模型往返。上述账单包含这些请求。已另行修复，现在条件等待的 `timeout` 是上限，无条件单独给 `options.time` 才等待指定毫秒数，回执带等待类型和实际耗时。临时 Chrome 实测请求 20 秒，进程外计时 20.007 秒，另一次中途取消约 0.23 秒返回。没有再向真实账号重复提交同一组问题，不能用本轮费用推断修复后的费用。

## 最初四轮实验记录

以下是当时的实现状态和结果，实验阶段仅使用一次性连接，正式服务接入后的生命周期见上文。

2026-12-12，基于 `edb8039`。第一轮用脚本验证扩展连接。第二轮把浏览器接入真实成员行动循环，在独立实验库调用模型。第三轮验证多标签页和视觉输入，第四轮同时提供三种网页工具，并用日常 Chrome 访问 YouTube。正式服务未启用工具，未接入权限模型或站点规则。

在下文四轮实验之后，浏览器已接入成员工具发现。启用托管工具发现时，`local_browser` 用一句话介绍用途，`browser` 的完整参数随请求以延迟加载方式声明。成员按需展开后可以连续操作，首次实际操作才连接 Chrome。`search` 和 `read_page` 仍直接可用。未启用工具发现的接入点沿用完整函数声明。

## 浏览器行动记录

浏览器回执沿用 `tool_runs`。在「朋友动态」或「成员动态」的「最近行动」中，每次工作按成员归到一条记录。个人探索即便没有发消息，也能从该成员的私聊查看。列表概括浏览的网页和互动，详情按操作顺序展示时间、页面链接、目标、页面反馈和失败情况。成员可以用 `description` 说明意图。原始参数与结果保留在「技术细节」中。

即使关闭快照，也会尝试记录操作前的页面、按钮名称及所在内容的标题和作者。点击或按键后，只有可识别的点赞按钮在同一页面、同一元素上显示 `aria-pressed` 从 false 变为 true 或反向变化，才标注点赞或取消点赞。按钮被替换、状态未变或反馈较晚时，记录可能只能显示点击。页面的即时反馈不能证明服务端最终保存了更改。识别只影响展示，不重试操作，也不调用模型。

从仓库根目录运行 `DROPBY_BROWSER_ACTIVITY_TEST=1 go test -count=1 -v -run '^TestBrowserActivity' ./internal/dropby`，使用临时 Chrome 和本地测试页核对真实点击、作者归属、失败回执、列表和详情。另用未登录的临时 Chrome 只读查看过 [3Blue1Brown 的视频](https://www.youtube.com/watch?v=zqzk43bSdDI)，读到了视频标题、链接、频道名、点赞按钮及未选中状态，没有点击真实网站上的点赞按钮。

## 本机重跑

在仓库的 `internal/dropby/tools/browser/` 目录执行。使用 Node.js 20 以上版本，实测 23.11.0、Playwright Core 1.66.0、Playwright Extension 0.7.0、macOS。日常 Chrome 为 159.0.8154.58，Chrome for Testing 为 160.0.8195.19。

```sh
npm ci --ignore-scripts
PLAYWRIGHT_SKIP_BROWSER_GC=1 node_modules/.bin/playwright-core install chromium --no-shell
npm test
npm run test:restart
npm run test:navigation
```

以上命令使用临时的有窗口 Chrome for Testing 和两台回环 HTTP 服务。默认从本机 Chrome Default 目录复制已安装的官方扩展程序文件，测试资料目录单独创建并清理。也可以用 `DROPBY_EXTENSION_DIR` 指定扩展程序目录，`DROPBY_TEST_CHROME` 指定测试浏览器。无窗口版本首次连接在 12 秒内未成功，未确定根因。

以下命令会使用日常 Chrome。扩展管理页复制的配对值放在本地环境 `DROPBY_BROWSER_TOKEN`、`PLAYWRIGHT_MCP_EXTENSION_TOKEN` 或仓库已忽略的 `data/browser-experiment.token` 中。兼容复制按钮带变量名的格式。令牌可以代表该配置连接浏览器，勿写入源码或日志。扩展管理页可以轮换令牌。macOS 的焦点采样使用 Swift 和 osascript，只有已获得 Automation 权限时才比较 Chrome 标签页 ID。

```sh
npm run test:profile
npm run test:restart:profile
npm run test:live
```

前两项使用本地测试网站。最后一项访问真实 YouTube 首页和 Hacker News，可能留下正常浏览、搜索和历史记录。它只检查 YouTube 账号按钮，不保存账号信息。网页结构和搜索结果可能随时间改变。测试等待时间可以用 `DROPBY_PROBE_TIMEOUT_MS` 调整。输出位于仓库内已忽略的 `test-results/browser-*`。

## 实测结果

| 场景 | 观察 |
| --- | --- |
| 初次连接与再次连接 | 复用同一令牌，获得新的空白页，无需手选标签页或逐次确认。 |
| 登录 | 在测试配置中由原始页面建立 HttpOnly 登录态，两个独立连接均被服务端识别为已登录。日常配置能看到 YouTube 的账号按钮，未查验账号身份或私人内容。 |
| 真实网页 | 在 Hacker News 搜索 Playwright，点击进入 [讨论](https://news.ycombinator.com/item?id=41173335)。当时页面有 212 条评论。折叠并恢复一条评论，滚动到末尾，成功读取结构和 PNG。YouTube 首次导航曾超时，后续两轮完成。 |
| 并发 | 两个客户端同时在独立页面搜索 Alpha 和 Bravo，滚动内嵌评论列表，加载回复。各自读到对应的文字，新增标签仅归属创建它的客户端。 |
| 后台 | 日常 Chrome 已运行。外部采样时，前台应用及原选中页 ID 均保持不变。CDP 内部页面曾报告自己有焦点。离散采样没有覆盖瞬间切换或冷启动。 |
| 恢复 | Chrome 保持运行，普通断线后按唯一组名恢复动态回复。强制终止测试执行进程后，新进程恢复未提交的随机输入。未测试整个浏览器退出或系统重启。 |
| 站点识别 | 从 127.0.0.1 的页面定位到 localhost 内嵌按钮的所属框架，也能看到 302 后目标地址。实际拦截能力见下。 |

## 站点限制实验

`navigation.mjs` 只操作隔离浏览器。一个本地站点发起导航，另一个本地站点记录到达请求。以目标服务器是否收到文档请求为准。

| 测试 | 观察到目标请求 | 路由回调命中目标 | 目标收到请求 |
| --- | --- | --- | --- |
| 直达目标 | 是 | 是 | 否 |
| iframe 嵌入 | 是 | 是 | 否 |
| 普通 route.continue() 后由服务器 302 跳转 | 是 | 否 | **是** |

本地对照实验用 `route.fetch({maxRedirects:0})` 先拿到跳转响应并核对 Location，再停止。起始站点已收到请求，目标站点没有收到。没有将此方法用于代理真实网站或重发用户请求。另行试用扩展连接创建原始 CDP 会话，返回 `Target.attachToBrowserTarget: Not allowed`。

对于需要逐次确认的网站，执行下一次页面交互前可以重新核对实际来源。若要求任何请求都不能到达某个站点，普通 Playwright 路由仍有缺口。没有验证脚本导航、Service Worker、第三方弹窗等所有通路。没有在真实支付网站执行操作。

会话恢复通过扩展的组名匹配。实验为每轮创建唯一名称，恢复后另外核对页面及内容。组名可被人修改，不能单独作为授权依据。外部写操作中断时，恢复标签页也无法证明操作是否已经生效。

## 第二轮 · 成员自主操作浏览器

实验入口是 `internal/dropby/browser_live_test.go` 的 `TestLiveBrowserMember`。只读指定成员名字和人格正文，在新库创建私聊并运行原有 `memberAction`。副本的可选网站工具只配 browser，原本的 search 和 read_page 没有参与，聊天和记录等内置能力仍可用。没有把测试步骤写进成员系统提示词。正式引擎未注入浏览器会话，实验不会自动运行。

`worker.mjs` 为一次工作启动独立的有窗口 Chrome for Testing。它不使用日常配对值。Go 与 Node 通过标准输入输出交换 JSON。工具支持多个标签页、导航、查看页面结构、指向元素的操作、键盘、局部或整页滚动、等待。网页元素编号由 Playwright 的 AI 快照产生。指令后可直接带回快照，也可用 snapshot=false 跳过，再自行 observe。原生选项见 browser.go 中的 options、snapshot_options。本轮没有把截图传给模型，也没有让模型调用任意代码。

### 复现实验

从仓库根目录运行。以下用真实模型并产生费用，实验目录必须是新路径。保留现有模型配置和请求超时。控制页实验不设置 DROPBY_BROWSER_TASK，第二轮可用它提供自然语言任务，访问公开网页。测试浏览器不登录个人账号，网页内容会随工具回执进入模型。费用在实验库里单独记录，不计入正式库周账本。

```sh
export DROPBY_CONFIG="$PWD/config.yaml"
export DROPBY_BROWSER_SOURCE="$PWD/data/dropby.sqlite"
export DROPBY_BROWSER_MEMBER="<现有成员 ID>"
export DROPBY_BROWSER_TRIAL_DIR="$PWD/test-results/browser-agent-$(date +%s)"
go test -count=1 -v -run '^TestLiveBrowserMember$' ./internal/dropby
```

报告文件 `report.json` 保存任务、消息、完整工具参数及回执和模型用量。核算时取 Usage 中 status 为 settled 的 cost_micros 之和除以一百万。reserved_micros 是原始预留值，不是另收的费用。已结算金额按本地计价和实际返回的用量计算，未对账供应商发票。

### 2026-12-12 结果

裴船的人格副本，私聊场景，两次独立工作，实际模型均为 OpenAI gpt-6.1-terra。只向实验私聊发送结果。两轮均已核对实验前后的人格正文一致。

| 场景 | 浏览器动作 | 全部模型请求 | 累计输入 | 其中缓存命中 | 输出 | 结算美元 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 随机回信编号 | 8 | 10 | 63,280 | 51,739 | 290 | 0.018461 |
| Ask HN 公开讨论 | 2 | 4 | 77,466 | 51,594 | 313 | 0.036483 |
| 总计 | 10 | 14 | 140,746 | 103,333 | 603 | 0.054944 |

- 控制页只给出网址、搜索词与目标。成员打开页面、填入关键词、点击搜索、点击结果、两次滚动评论区、展开回复、等待。第一次滚动后紧接着的快照还没有新按钮，点击展开后的首份快照也还没有编号。最后一次快照有随机生成的回信编号，实验库内回复完整匹配。等待操作使用的 timeout 是等待上限，不能解读成实际等待了这么久。
- 公开页只给出 [Ask HN](https://news.ycombinator.com/ask) 入口、自己挑选讨论的要求和需要回传的线索。角色在首份快照中选择 e77，进入 [讨论](https://news.ycombinator.com/item?id=50859956)，回复引用的 [lubujackson 评论](https://news.ycombinator.com/item?id=50861796) 的作者、链接和核心意思与第二份快照吻合。页面文字已包含评论，没有必要再点开评论。这个样本不能证明对所有站点都能正确操作。
- 两份真实网页快照分别为 34,425 与 48,771 个字符。公开页未命中缓存的输入为 25,872 token，受控页为 11,541 token。费用需要覆盖每个工具往返、发送消息与之后结束行动的模型调用。这里没有额外的判断模型费用。

## 第三、四轮 · 视觉输入和自主选择工具

仍用裴船的人格副本、独立实验库和真实成员行动循环。第三轮只提供 browser 作为网页工具。第四轮同时声明 search、read_page、browser，任务只提目标和访问范围，成员自行决定用哪些工具。没有改成员人格，也没有给系统提示词加选工具的顺序。四次均为收到私聊任务后的行为，未测试主动唤醒。

### 实际执行

- 成员可用 find 按文字定位、observe 查看局部结构、wait 等待文字或元素。screenshot 默认截取视口，也能选元素、整页、裁切、遮罩、格式和质量。mask 使用元素编号。文件位置由实验库管理，不能通过截图的 path 指定本地写入位置。
- 工具记录保存完整原图。工作窗口和工具索引只保存图片引用及页面信息，组装模型请求时才恢复图片。read_tool_result 回读截图也能拿到原图。仍在行动窗口内的图片可能随多次模型请求重复发送。OpenAI 做过真实验证，Gemini 只核对本机构造的请求。
- daily 会使用已配对的日常 Chrome。页面结构和所截画面会交给配置的模型服务，可能含个性化信息。实验结束时关闭该连接创建的标签页，网站访问和历史记录可能保留。实验工具没有操作风险判断或域名规则，任务里的范围是给成员的文字要求。
- 实测后改为在首次 browser 调用时连接 Chrome。纯搜索的那轮实测当时已启动测试浏览器，成员没有调用它。按需启动、局部观察、等待、JPEG 元素截图和跨标签页 PNG 裁切可在 `internal/dropby/tools/browser/` 目录运行 `node test/worker-test.mjs` 验证，无需模型。

### 2026-12-12 结果

| 本地实验名 | 观察到的操作 | 模型请求 | 模型美元 | 搜索和读页美元 | 总计美元 |
| --- | --- | ---: | ---: | ---: | ---: |
| vision1 | browser 10 次，含 1 次等待超时 | 9 | 0.029621 | 0 | 0.029621 |
| choose1 | search 3 次、read_page 3 次 | 4 | 0.102502 | 0.004500 | 0.107002 |
| daily1 | browser 导航和元素截图 | 4 | 0.044337 | 0 | 0.044337 |
| mixed1 | browser 导航、read_page、browser 元素截图 | 4 | 0.038951 | 0.000750 | 0.039701 |
| 合计 | browser 14 次、search 3 次、read_page 4 次 | 21 | 0.215411 | 0.005250 | 0.220661 |

模型为 OpenAI gpt-6.1-terra，搜索与正文使用 DeepSeek Search / Fetch。累计输入 417,230 token，其中缓存命中 262,970，输出 1,889。四个实验库的 28 笔用量记录均为 settled。以上按本地账本计价，未核对供应商发票，不含前两轮。

1. 两张独立画卡在点击后异步绘入 Canvas。成员猜测会出现“显影完成”，等待超时后主动重看两页，看到“已显影”，分别截图。答出甲卡蓝色正方形 650042，乙卡红色正方形 602796。两张都与生成值一致。剔除截图字节后，全部浏览器返回文字均不含两个编号。
2. 查地铁图与电路图的关系时，成员选择搜索与正文，回复区分了博物馆的说明和设计者本人的直接证据。该样本没有验证全部史料。
3. 使用日常 Chrome 打开 [3Blue1Brown 频道](https://www.youtube.com/@3blue1brown)，快照含 Account menu。成员选了[一条视频](https://www.youtube.com/watch?v=zqzk43bSdDI)，只截取对应的缩略图元素。公式、黄色曲线和人像可核对，人像排布描述较粗。没有打开账号菜单、发出播放命令或执行互动。未验证账号身份和私人内容。
4. 给出日期让成员寻找 [NASA APOD 原页](https://apod.nasa.gov/apod/ap240409.html)。成员自己构造日期网址，观察重定向，又读正文、截取主图。剪影、三脚架与湖面反光可以核对，人物举起的设备是否为手机无法确定。

### 重跑

沿用第二轮的 DROPBY_CONFIG、DROPBY_BROWSER_SOURCE、DROPBY_BROWSER_MEMBER。以下每条命令独立运行，都会产生费用。choice 用临时 Chrome，daily 用日常登录态。两者都需要搜索配置。用新的目录名保留旧记录。

```sh
DROPBY_BROWSER_MODE=visual DROPBY_BROWSER_TRIAL_DIR="$PWD/test-results/browser-agent-visual-$(date +%s)" go test -count=1 -v -run '^TestLiveBrowserMember$' ./internal/dropby
DROPBY_BROWSER_MODE=choice DROPBY_BROWSER_TASK='找出 NASA APOD 在 2024 年 4 月 9 日的原页面，描述一个你看见的画面细节，与官方说明分开说。' DROPBY_BROWSER_TRIAL_DIR="$PWD/test-results/browser-agent-choice-$(date +%s)" go test -count=1 -v -run '^TestLiveBrowserMember$' ./internal/dropby
DROPBY_BROWSER_MODE=daily DROPBY_BROWSER_TASK='在 https://www.youtube.com/@3blue1brown 看看页头有没有账号入口，选一张缩略图描述并附视频链接。只看公开频道，不进账号菜单、不播放、不互动。' DROPBY_BROWSER_TRIAL_DIR="$PWD/test-results/browser-agent-daily-$(date +%s)" go test -count=1 -v -run '^TestLiveBrowserMember$' ./internal/dropby
```

在 test-results/browser-agent-实验名/ 下，report.json 包含实验任务、实际工具列表、参数、结果、回复和用量。截图字节保存在 dropby.sqlite 的 tool_runs 原始结果，另按工具记录 ID 导出图片。报告和数据库可能包含登录后的页面内容，保留在本机。
