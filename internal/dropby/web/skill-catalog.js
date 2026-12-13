'use strict';

// 精选项只提供公开来源和中文介绍。实际登记、启用状态和在线搜索结果由本机服务返回。
// 用完整来源定位条目，避免把同名的本地技能误标成另一个项目。
const skillCatalog = (() => {
  const categories = ["全部","办公效率","阅读写作","研究分析","设计创意","开发工具"];
  const featured = [
    ["anthropics/skills/pptx","演示文稿","slide_text_sparkle","办公效率","把零散的笔记整理成一套可编辑的幻灯片，也能按现有模板改稿。","先理清每页的观点，再处理布局、配色和图文位置。适合读书分享、项目汇报和路演。","把这份读书会笔记做成 5 页 PPT，每段留一个问题。","PowerPoint 幻灯片 slides 演讲 演示 pptx 做PPT 汇报"],
    ["obsidianmd/obsidian-skills/obsidian-markdown","Obsidian 笔记","obsidian-color","阅读写作","给笔记补上双向链接和标签，把零散的想法串成一张知识网。","按 Obsidian 的写法整理属性、提示框、嵌入内容和内部链接，保留 Markdown 原文。","把这几条阅读摘录整理成互相关联的双链笔记。","双链 第二大脑 黑曜石 知识库 笔记 markdown"],
    ["tavily-ai/skills/tavily-research","深度研究","tavily-color","研究分析","围绕一个问题查找多方资料，交叉核对观点，写出附有来源的报告。","把大问题拆成几个值得追问的小问题，对照不同出处，梳理共识和仍有争议的地方。","研究一下最近几年独立书店的经营方式，标明每条数据的来源。","research 搜索 文献 分析 调研 综述 资料 报告 研究"],
    ["anthropics/skills/pdf","PDF 工具箱","document_text","办公效率","提取扫描件里的文字和表格，合并、拆分 PDF，或填写表单。","按页处理扫描件，识别图片里的文字，提取需要的表格。也能调整页序、旋转页面和添加水印。","从这份 PDF 中抽出所有表格，注明它们在原文的页码。","扫描 ocr 合并 拆分 文档 论文 读pdf 提取文字"],
    ["figma/mcp-server-guide/figma-use","Figma 设计助手","figma-color","设计创意","在画布上调整组件、文字和布局，直接修改现有设计稿。","通过 Figma 的连接读取画布结构和现有样式，从选中的画框开始修改，复用已有组件。","把这个按钮的三种状态排在一个画框里。","figma 画布 排版 UI 原型 页面 设计稿"],
    ["anthropics/skills/xlsx","电子表格","table","研究分析","清理乱糟糟的表格，补上公式，做一张能跟着数据更新的图。","读取和修改工作簿，修正格式、公式与引用，把分散的工作表整理成可复用的 Excel 文件。","把三个工作表的开支按月份汇总，做一张趋势图。","Excel xls 表格 csv 数据分析 函数 统计 可视化 作图 图表"],
    ["jimliu/baoyu-skills/baoyu-article-illustrator","文章配图","image","设计创意","读懂文章结构，挑出值得配图的段落，生成风格统一的插画。","根据文章气质决定画面的类型和表现风格，规划配图位置，将插画放回相应的正文段落。","给这篇海边随笔配几张水彩插画，留出一点空白。","图片 插画 画图 生图 配图 公众号"],
    ["remotion-dev/skills/remotion-best-practices","Remotion 视频","video","设计创意","用 React 编排字幕、转场和音轨，制作能反复修改的动态视频。","结合逐帧动画、时间线和字幕组织画面，调整素材节奏。适合片头、数据动画和短片。","把这三张照片剪成带字幕的 15 秒开场。","视频 动画 剪辑 声音 音频 配乐 motion"],
    ["anthropics/skills/frontend-design","前端界面设计","code_block","开发工具","从一段需求出发，设计网页和交互组件，写出能运行的前端代码。","先选定视觉方向，再落实字体、配色、间距、动效和响应式布局，适合网站、工作台和交互原型。","做一个极简的读书进度页，在手机上也能用。","网站 编程 html css 代码 网页 应用 ui 设计 开发"],
    ["anthropics/skills/docx","Word 文档","document_edit","办公效率","整理标题、目录和页码，保留批注和修订，交付可编辑的 Word 文档。","可以读取文档、替换段落、修改样式，并处理表格、插图和分节。","给这份报告加上目录，统一各级标题的格式。","word doc 文字 文档 排版"],
    ["openai/skills/notion-research-documentation","Notion 资料整理","notion","阅读写作","从多个 Notion 页面汇总资料，写成能回到原文的项目简报。","在已连接的工作区检索页面，把来自不同资料的结论和出处放在一起。","整理工作区里和这次活动有关的决定，附上原始链接。","笔记 知识库 查询 Notion 调研"],
    ["anthropics/skills/canvas-design","海报创作","paint_brush","设计创意","把主题、色彩和字体组织成一张适合印刷或分享的静态海报。","结合构图和留白决定阅读顺序，适合邀请函、读书会封面和活动海报，导出 PNG 或 PDF。","设计一张海边读书会邀请函，给海风和天空多留点空间。","海报 制图 画画 平面设计 设计 图片 封面"],
    ["claude-office-skills/skills/meeting-notes","会议纪要","people_chat","办公效率","从讨论里提炼决议、待办事项和负责人，留下还没有答案的问题。","适合访谈、周会和复盘。将已达成的共识和仍在讨论的提议分开，未明确的负责人保持待定。","把刚才的讨论整理成纪要，列出接下来谁要做什么。","会议 纪要 总结 转录 待办 开会"],
    ["anthropics/skills/doc-coauthoring","协作写作","book_open_lightbulb","阅读写作","从提纲到初稿逐段打磨，最后换到读者的角度再读一遍。","梳理读者和目的，整理散落的材料，逐节改写含混的部分，适合方案、提案和说明文档。","陪我写一份读书会招募文案，先从提纲开始。","写作 文章 文案 编辑 润色 写文章 改稿 长文 创作 阅读"],
    ["vercel-labs/agent-skills/web-design-guidelines","网页体验检查","vercel","开发工具","检查页面的交互反馈、键盘操作和可读性，标出需要调整的细节。","按网页设计指南看界面代码，给出能定位到文件和行的建议。","帮我检查搜索框在键盘和触屏下是否好用。","审查 界面 设计 review ux 网页 开发"],
    ["vercel-labs/skills/find-skills","寻找技能","search_sparkle","开发工具","从公开目录寻找适合当前任务的技能，比较来源和使用方式。","用需求生成搜索词，判断已有技能能否覆盖当前任务，再给出对应的项目地址和安装方式。","找一个能把网页整理成 Markdown 的技能。","找技能 发现 skill 搜索 工具"],
    ["obsidianmd/obsidian-skills/defuddle","网页精读","news","阅读写作","去掉网页里的广告和导航，提取正文，整理成干净的 Markdown。","保留标题、正文和原始链接，便于后续批注，也便于存进自己的笔记库。","把这个链接里的文章转成 Markdown，保留文中链接。","阅读 抓取 提取 网页 文章 web markdown"],
    ["jimliu/baoyu-skills/baoyu-infographic","信息图","chart_multiple","研究分析","从复杂材料中找出主次，用流程图、时间线或对比图讲清关系。","按内容选择合适的图形结构，组织视觉层级，生成便于演示和分享的图解。","把这段产品演进史做成一张时间线。","图表 流程图 数据 可视化 图解"],
    ["obra/superpowers/brainstorming","头脑风暴","lightbulb","阅读写作","从一个还很模糊的想法开始，讨论不同方向，写下最值得尝试的方案。","围绕目标、受众和约束追问，权衡不同做法，逐步明确一份可以执行的设计方案。","我想办一个不一样的读书会，和我一起想几个方向。","创意 头脑风暴 碰撞 想法 方案 脑暴"],
    ["anthropics/skills/webapp-testing","网页自动化测试","globe","开发工具","启动浏览器核对页面、填写表单、检查跳转，留下可复查的截图。","在本机应用中走完操作流程，查看页面内容、浏览器日志和错误信息。","验证一下这个表单在手机和电脑上能不能提交。","测试 验证 网页 浏览器 playwright 自动化"],
    ["claude-office-skills/skills/weekly-report","工作周报","calendar_clock","办公效率","整理一周的工作记录，分清已经完成的事、遇到的问题和下周的计划。","从记录中梳理本周进展，提炼关键成果，避免把还没做的事写成已完成。","把这周的工作笔记整理成可以给团队看的周报。","汇报 工作周报 总结 进度"]
  ].map(([id, title, icon, category, description, more, example, keywords]) => ({
    id, title, icon, category, description, more, example, keywords,
    name:id.split('/').at(-1), source:'skills.sh', kind:'skill', installable:true
  }));

  // 图标和中文名只影响展示与界面内的搜索，不改成员工具的原名、说明或排序。
  const toolMarks = {
    apply_instruction:'settings', set_wakeup_rhythm:'calendar_clock', set_personal_focus:'flag',
    read_domain_profile:'book_open', organize_context:'clipboard_task', send_message:'send',
    read_tool_result:'document_text', recall:'library', remember:'notebook', read_work:'clipboard_task',
    save_artifact:'document_folder', cancel_work:'flag', group_chat:'people_chat',
    schedule_followup:'calendar_clock', schedule_exploration:'lightbulb', close_responsibility:'flag',
    delegate_work:'agents', react_to_message:'comment_multiple', chat_card:'data_pie',
    ask_question:'chat', send_private:'drafts', search:'globe', read_page:'news',
    browser:'globe', read_conversation:'chat_multiple', search_capabilities:'search_sparkle',
    load_skill:'book_open', install_skill:'toolbox', call_mcp_tool:'wrench', run_command:'code_block',
    install_mcp:'toolbox', build_environment:'code_block', workspace_file:'document_folder'
  };

  // 只为内置工具补充面向用户的短说明，保留原文供搜索和展开查看。
  const summaries = {
    apply_instruction: '按你的明确要求暂停或继续工作，调整分工和人物设定。',
    set_wakeup_rhythm: '让朋友自己决定多久醒来一次，安排自主活动。',
    set_personal_focus: '记下最近感兴趣的事，以及想继续追问的地方。',
    read_domain_profile: '查看朋友自己在某个领域的完整画像和版本。',
    organize_context: '把眼下用得上的消息和笔记留在手边。',
    send_message: '在聊天里发一条消息，或分几次把话说完。',
    read_tool_result: '找回先前使用工具时得到的原始结果。',
    recall: '从过去的对话、作品和经历里找线索。',
    remember: '写下个人经历，记住或更正你特意交代的事。',
    read_work: '看看当前聊天里还有哪些事没做完，查阅已有结果。',
    artifact_app: '以朋友自己的身份打开和操作互动网页作品。',
    save_artifact: '把文章、卡片或网页保存成可以再次打开的作品。',
    cancel_work: '撤销自己之前安排的跟进或研究。',
    group_chat: '了解在群聊里什么时候接话、如何补充新观点。',
    schedule_followup: '约个时间再回来看看，事情有没有新进展。',
    schedule_exploration: '把需要时间的研究或创作放到后台继续。',
    close_responsibility: '事情办完后，结束自己在这件事里的临时职责。',
    delegate_work: '按群里的分工，邀请另一位朋友完成具体任务。',
    react_to_message: '在原消息下留下表情，也可以收回。',
    chat_card: '发起投票、接龙，或分享点击后才揭晓的内容。',
    ask_question: '给出几个选项，也留出自由回答的空间。',
    send_private: '单独给你发一条消息。',
    search: '查找公开网页，浏览标题、链接和摘要。',
    read_page: '打开一个公开链接，读取网页正文。',
    browser: '在本机浏览器里打开页面、查找内容和操作网页。',
    read_conversation: '看看自己参与的聊天最近说到了哪里。',
    search_capabilities: '根据要做的事，查找本机或在线目录里的工具和技能。',
    load_skill: '阅读已启用技能的说明和随附资料。',
    build_environment: '在 Mac 沙盒里为朋友们安装可共用的命令行工具。',
    run_command: '在 Mac 沙盒里编写、运行和测试程序，项目可以留到下次继续。',
    workspace_file: '在聊天和工作区之间传递附件与成果。',
    install_skill: '把选中的技能装到本机，供朋友们以后使用。',
    install_mcp: '连接远程服务，或在本机沙盒里安装并试连 MCP 服务。',
    call_mcp_tool: '使用已连接的 MCP 服务提供的工具。',
  };
  const examples = {
    apply_instruction: '先暂停整理这份报告，等我补齐资料再继续。',
    run_command: '在临时目录里跑一遍测试，告诉我哪一步失败了。',
    read_page: '读一下这篇文章，找出作者最重要的三个判断。'
  };
  function presentTool(tool) {
    const {name, id} = tool;
    if (id !== 'tool:'+name || !Object.hasOwn(summaries, name)) return tool;
    return {...tool, title:tool.title || (name === 'artifact_app' ? '使用互动作品' : name),
      summary:summaries[name], example:examples[name]};
  }

  function glyph(key, size=16, cls='') {
    return `<svg class="${cls}" aria-hidden="true" width="${size}" height="${size}"><use href="/capability-icons.svg#c-${escapeHTML(key)}"/></svg>`;
  }

  function mark(item, size=46) {
    let key = item.icon;
    if (!key && item.kind === 'tool') key = Object.hasOwn(toolMarks, item.name) ? toolMarks[item.name] : 'wrench';
    if (!key && item.kind === 'mcp') key = 'toolbox';
    if (!key && item.kind === 'environment') key = 'code_block';
    if (!key) {
      const name = item.name.toLowerCase();
      if (/ppt|slide|presentation|演示/.test(name)) key = 'slide_text_sparkle';
      else if (/doc|pdf|文档/.test(name)) key = 'document_text';
      else if (/video|视频/.test(name)) key = 'video';
      else if (/design|image|draw|设计|图片/.test(name)) key = 'paint_brush';
      else if (/spreadsheet|xlsx|表格/.test(name)) key = 'table';
      else if (/write|edit|draft|写|编辑/.test(name)) key = 'document_edit';
      else if (/web|search|research|搜索|研究/.test(name)) key = 'globe';
      else if (/dev|test|code|react|代码|开发/.test(name)) key = 'code_block';
      else key = 'puzzle_piece';
    }
    return glyph(key, size, 'mark');
  }

  function match(item, query, inComposer = false) {
    const q = query.trim().replace(/^\//, '').toLowerCase();
    if (!q) return 1;
    const name = item.name.toLowerCase();
    if (name === q) return 100;
    if (name.startsWith(q)) return 80;
    const heading = [item.name, item.title, item.keywords, ...(item.aliases || [])].join(' ').toLowerCase();
    if (heading.includes(q)) return 60;
    // 手打斜杠只匹配名称、别名、用途。不能因为本机来源是 /tmp/... 就在输入 /tmp 时抢占回车。
    if (inComposer) return item.description?.toLowerCase().includes(q) ? 40 : 0;
    const body = [item.id, item.summary, item.description, item.more, item.source, item.origin,
      item.category, ...(item.dependencies || [])].join(' ').toLowerCase();
    if (body.includes(q)) return 40;
    const terms = q.match(/[a-z0-9.+#]+|[\p{Script=Han}]+/gu) || [];
    return terms.filter(term => heading.includes(term) || body.includes(term)).length;
  }

  return {categories, featured, glyph, mark, match, presentTool};
})();
