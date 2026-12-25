'use strict';

// 诊断回执可能包含整篇网页。先保留原文，只有展开对应记录时才给可见的 JSON 着色。
function technicalCode(raw) {
  return `<div class="activity-code"><button type="button" data-action="copy-record" aria-label="复制原文" title="复制原文">${icon('copy')}</button><pre tabindex="0"><code>${escapeHTML(raw)}</code></pre></div>`;
}
function technicalJSON(value) {
  return technicalCode(JSON.stringify(value, null, 2));
}
function technicalRecord(value) {
  return `<details class="technical-record"><summary>技术细节</summary>${technicalJSON(value)}</details>`;
}
function highlightRecord(box) {
  const code = box.querySelector('code');
  const raw = code.textContent;
  try { JSON.parse(raw); } catch { return; }
  // 在原始词法单元上缩进，长整数、重复字段和转义序列均不会被 JS 数值转换改写。
  const tokens = raw.match(/"(?:[^"\\]|\\.)*"|-?\d+(?:\.\d+)?(?:[Ee][+-]?\d+)?|true|false|null|[{}[\],:]/g);
  let depth = 0;
  const indent = () => '\n' + '  '.repeat(depth);
  code.innerHTML = tokens.map((part, i) => {
    if (part === '{' || part === '[') {
      depth++;
      return part + (tokens[i+1] === '}' || tokens[i+1] === ']' ? '' : indent());
    }
    if (part === '}' || part === ']') {
      depth--;
      return (tokens[i-1] === '{' || tokens[i-1] === '[' ? '' : indent()) + part;
    }
    if (part === ',') return ',' + indent();
    if (part === ':') return ': ';
    const kind = part[0] !== '"' ? 'value' : tokens[i+1] === ':' ? 'key' : 'string';
    return `<span class="json-${kind}">${escapeHTML(part)}</span>`;
  }).join('');
  const button = box.querySelector('button');
  button.title = button.ariaLabel = '复制 JSON';
}
document.addEventListener('toggle', event => {
  const record = event.target;
  if (!record.matches('details.technical-record[open]')) return;
  for (const box of record.querySelectorAll(':scope > .activity-code')) {
    if (!box.querySelector('code span')) highlightRecord(box);
  }
}, true);
async function copyTechnicalRecord(button) {
  const name = button.title;
  try {
    await navigator.clipboard.writeText(button.parentElement.querySelector('code').textContent);
    button.innerHTML = icon('check');
    button.ariaLabel = '已复制';
    setTimeout(() => { button.innerHTML = icon('copy'); button.ariaLabel = name; }, 1400);
  } catch { toast('请选中内容后使用系统复制。'); }
}

// 已导出的快照无需等到成员选择分享，也能从这次行动详情下载。
function activityFiles(tools) {
  const links = [];
  for (const tool of tools || []) {
    if (!['workspace_file','workspace'].includes(tool.name) || tool.status !== 'succeeded' || tool.arguments?.action !== 'export') continue;
    let file;
    try { file = JSON.parse(tool.result); } catch { continue; }
    if (file?.url === '/api/workspace-files/' + tool.id) links.push(fileDownload(file));
  }
  return links.length ? `<section class="detail-part"><h4>导出文件</h4>${links.join('')}</section>` : '';
}

const toolNamesForDetail = {
  workspace:'工作区', install_capability:'安装扩展能力', build_environment:'搭建运行环境', install_mcp:'接入 MCP', run_command:'运行命令', workspace_file:'传递文件',
  search_capabilities:'查找工具与技能', load_skill:'阅读技能', install_skill:'安装技能', call_mcp_tool:'调用外部工具',
  browser:'使用浏览器', generate_image:'生成图片', web:'搜索与阅读网页', search:'搜索网页', read_page:'阅读网页', send_message:'发送消息',
  send_private:'发起私聊', ask_question:'提问', remember:'更新关于我', save_artifact:'保存作品',
  whiteboard:'群白板', schedule_work:'管理后续', schedule_exploration:'安排后续', schedule_followup:'安排后续', cancel_work:'取消后续',
  apply_instruction:'更新约定', delegate_work:'安排协作', close_responsibility:'结束分工',
  set_wakeup_rhythm:'调整自主活动', read_domain_profile:'查看领域画像', switch_mode:'切换模式', read_conversation:'查看聊天',
  organize_context:'整理思路', read_work:'查看进展', recall:'回顾', external_recall:'核对材料', artifact_app:'使用网页作品', chat_card:'互动卡片'
};
function workspaceCommandLine(command, fallback = '') {
  const line = String(command || '').split('\n').map(s => s.trim()).find(Boolean) || String(fallback || '').trim();
  const compact = line.replace(/\s+/g, ' ');
  return compact.length > 100 ? compact.slice(0, 100) + '…' : compact;
}
function stepFailure(tool) {
  if (tool.status !== 'failed') return '';
  let message = tool.result;
  try { message = JSON.parse(message)?.error; } catch { /* 旧回执可能是纯文本。 */ }
  return String(message).match(/\bHTTP\s+(\d{3})\b/i)?.[0] || '未完成';
}
function activityDiagnostics(d) {
  const errors = d.errors || [], tools = d.tools || [];
  if (!d.work && !errors.length && !tools.length) return '';
  const failed = tools.find(t => t.status === 'failed');
  // 先让人看懂哪一步出错，完整入参和回执按时间保留在下面，不能只留下摘要。
  const first = failed ? technicalJSON({
    status:failed.status, error:stepFailure(failed), url:failed.arguments?.url, query:failed.arguments?.query, time:failed.created_at
  }) : '';
  const work = d.work ? technicalJSON({work:d.work, failure_reason:d.failure_reason}) : '';
  const trace = errors.map(e => `<details class="technical-record"><summary>输入计数失败<small>${escapeHTML(activityTime(e.at))}</small></summary>${technicalCode(e.output || '未保存服务商响应')}</details>`).join('');
  const steps = tools.map((t, idx) => {
    const title = t.name === 'schedule_work' ? ({list:'查看后续安排',cancel:'取消后续安排'}[t.arguments?.action] || '安排后续') : toolNamesForDetail[t.name] || t.name;
    const context = t.arguments?.url || t.arguments?.query || t.arguments?.title || t.arguments?.mode || t.arguments?.path ||
      (t.arguments?.command ? workspaceCommandLine(t.arguments.command) : '') ||
      (t.arguments?.prompt ? String(t.arguments.prompt).slice(0, 48) : '');
    const techKey = t.id || `${t.name}:${idx}`;
    return `<details class="technical-record" data-tech-key="${escapeHTML(techKey)}"><summary><span>${escapeHTML(title)}<small>${escapeHTML(activityTime(t.created_at))}${context ? ' · '+escapeHTML(context) : ''}</small></span>
      ${t.status === 'failed' ? `<em>${escapeHTML(stepFailure(t))}</em>` : t.status === 'running' ? '<em>进行中</em>' : ''}</summary>
      ${technicalJSON({status:t.status,arguments:t.arguments})}${technicalCode(t.result)}</details>`;
  }).join('');
  return `<details class="technical-record activity-technical"><summary>技术细节</summary>${first}${trace}${steps}${work}</details>`;
}

function activityStep(glyph, title, content = '', preview = '', stepKey = '') {
  // 原生折叠项保留键盘、焦点和展开状态。短摘要紧贴标题，展开后由原文替代。
  const keyAttr = stepKey ? ` data-step-key="${escapeHTML(stepKey)}"` : '';
  const body = content ? `<details${keyAttr}><summary>${escapeHTML(title)}${icon('chevron-down')}</summary>${content}</details>` : `<h4>${escapeHTML(title)}</h4>`;
  return `<section class="journal-step">${activityIcon(glyph)}<div>${body}${preview}</div></section>`;
}
function activityQuote(message) {
  const options = message.question?.options || [];
  return `<figure class="activity-quote"><figcaption>${escapeHTML(authorName(message.author_id))} · ${escapeHTML(activityTime(message.at))}</figcaption>
    <blockquote>${richText(message.body || message.question?.text)}</blockquote>
    ${options.length ? `<ul>${options.map(o => `<li>${escapeHTML(o)}</li>`).join('')}</ul>` : ''}
    ${sourceLink(message.id)}</figure>`;
}
function stepPreview(text) {
  return `<p class="step-preview">${escapeHTML(text)}</p>`;
}
// 独立搜索可以改写成员交给它的问题。并列展示真实检索词和可点击的来源，
// 不把供应商没有提供的词补成原问题，也不把全部检索结果说成成员引用过的网页。
function webSources(t) {
  let data;
  try { data = JSON.parse(t.result); } catch { return ''; }
  if (data?.provider !== 'openai') return '';
  const actions = data.actions || [];
  const queries = actions.flatMap(a => a.queries || (a.query ? [a.query] : []));
  const searched = queries.length && queries.join(' · ') !== t.arguments.query ?
    `<p class="journal-url">实际检索词 · ${escapeHTML(queries.join(' · '))}</p>` : '';
  const links = new Map();
  const sources = actions.flatMap(a => a.sources || []).concat(data.response?.action?.sources || []);
  for (const item of [...(data.citations || []), ...(data.results || []), ...sources]) {
    const url = item?.url || item?.image_url;
    if (url && !links.has(url)) links.set(url, browserPageLink(url, item.title));
  }
  return searched + [...links.values()].map(link => `<p class="journal-url">${link}</p>`).join('');
}
function requestSteps(d, kind) {
  const search = kind === 'search', field = search ? 'query' : 'url';
  const runs = (d.tools || []).flatMap(t => {
    if (t.name === 'web' && !search && Array.isArray(t.arguments?.urls)) {
      let pages = [];
      try { pages = JSON.parse(t.result)?.pages || []; } catch { /* 未完成的批次没有正文 */ }
      return t.arguments.urls.map((url, i) => ({
        arguments:{url}, status:pages[i]?.error ? 'failed' : t.status, result:JSON.stringify(pages[i])
      }));
    }
    if (search && t.name === 'web' && t.arguments?.type === 'search') return [t];
    return (t.name === 'web' || t.name === kind) && t.arguments?.[field] ? [t] : [];
  });
  if (!runs.length) return '';
  const failed = runs.filter(t => t.status === 'failed');
  const running = runs.filter(t => t.status === 'running');
  const done = runs.filter(t => t.status === 'succeeded');
  const count = new Set(done.map(t => t.arguments[field]).filter(Boolean)).size;
  const summary = d.facts?.find(f => (search ? ['搜索','复用搜索'] : ['阅读','查看缓存']).includes(f.label));
  const rows = runs.map(t => {
    const value = t.arguments[field] || '供应商未返回检索词';
    const outcome = t.status === 'succeeded' ? '' : stepFailure(t) || (t.status === 'running' ? '进行中' : '未完成');
    return `<p class="journal-url">${search ? escapeHTML(value) : browserPageLink(value)}
      ${outcome ? `<small${t.status === 'running' ? ' class="journal-live"' : ''}>${escapeHTML(outcome)}</small>` : ''}</p>${search ? webSources(t) : ''}`;
  }).join('');
  const activeRun = running.at(-1) || done[0] || runs[0];
  const hint = activeRun.arguments[field] || '供应商未返回检索词';
  let title;
  if (search) {
    if (running.length) title = count ? `搜索了 ${count} 组关键词（进行中）` : '正在搜索';
    else title = !done.length ? '尝试搜索' : !count ? '搜索网页' : summary?.label === '复用搜索' ? '复用搜索结果' : `搜索了 ${count} 组关键词`;
  } else {
    if (running.length) title = count ? `阅读了 ${count} 个网页（进行中）` : '正在阅读 ' + pageHost(hint) + (runs.length > 1 ? ' 等' : '');
    else title = !count ? '尝试阅读 ' + pageHost(hint) + (runs.length > 1 ? ' 等' : '') :
      summary?.label === '查看缓存' ? '查看缓存' : `阅读了 ${count} 个网页`;
  }
  const preview = search || count || running.length ? stepPreview(search ? hint : running.length ? pageHost(hint) : summary?.text || pageHost(hint)) : '';
  let warning = '';
  if (failed.length) {
    const codes = [...new Set(failed.map(stepFailure))];
    const label = search ? '搜索未完成' : count ? '部分网页未打开' : '网页未打开';
    const code = codes.length === 1 && codes[0].startsWith('HTTP') ? ' · ' + codes[0].slice(5) : '';
    warning = `<span class="journal-warning">${activityIcon('triangle-alert')}${escapeHTML(label + code)}</span>`;
  }
  return activityStep(search ? 'search' : 'file-text', title, rows, preview + warning, search ? 'search' : 'read_page');
}
function workspaceSteps(d) {
  const runs = (d.tools || []).filter(t =>
    ['workspace','run_command','workspace_file'].includes(t.name) &&
    t.arguments?.action !== 'export' && t.arguments?.action !== 'import'
  );
  if (!runs.length) return '';
  const done = runs.filter(t => t.status === 'succeeded');
  const running = runs.filter(t => t.status === 'running');
  const failed = runs.filter(t => t.status === 'failed');
  const rows = runs.map(t => {
    const cmd = workspaceCommandLine(t.arguments?.command, t.arguments?.environment || '运行命令');
    const time = t.created_at ? `<time datetime="${escapeHTML(t.created_at)}">${escapeHTML(timeLabel(t.created_at))}</time>` : '';
    const outcome = t.status === 'succeeded' ? '' : t.status === 'running' ? '进行中' : stepFailure(t) || '未完成';
    const badge = outcome ? `<small${t.status === 'running' ? ' class="journal-live"' : ''}>${escapeHTML(outcome)}</small>` : '';
    return `<p class="journal-url"><code>${escapeHTML(cmd)}</code>${time}${badge}</p>`;
  }).join('');
  const latest = running.at(-1) || done.at(-1) || runs.at(-1);
  const hint = workspaceCommandLine(latest?.arguments?.command, latest?.arguments?.environment || '');
  let title;
  if (running.length) title = done.length ? `在工作区运行了 ${done.length} 次（进行中）` : '正在工作区运行';
  else if (done.length) title = `在工作区运行了 ${done.length} 次`;
  else title = '尝试在工作区运行';
  const preview = hint ? stepPreview(hint) : '';
  const warning = failed.length ? `<span class="journal-warning">${activityIcon('triangle-alert')}${escapeHTML(done.length ? '部分命令未完成' : '命令未完成')}</span>` : '';
  return activityStep('wrench', title, rows, preview + warning, 'workspace');
}
function pageHost(value) {
  try { return new URL(value).hostname.replace(/^www\./,'') || value; }
  catch { return value; }
}

function imageSteps(d) {
  const runs = (d.tools || []).filter(t => t.name === 'generate_image');
  if (!runs.length) return '';
  const failed = runs.filter(t => t.status === 'failed');
  const running = runs.filter(t => t.status === 'running');
  let totalImages = 0;
  const rows = runs.map(t => {
    let data = null;
    try { data = JSON.parse(t.result); } catch {}
    const imgs = Array.isArray(data?.images) ? data.images.filter(im => attachmentKind(im?.url || '') === 'image') : [];
    totalImages += imgs.length;
    const meta = [
      data?.model_alias || t.arguments?.model,
      data?.endpoint === 'edits' ? (data?.used_edit_state ? '连续改图' : '参考图改图') : (data?.endpoint ? '文生图' : ''),
      typeof data?.cost_micros === 'number' ? '$' + (data.cost_micros / 1e6).toFixed(4) : (data?.cost_status === 'unconfirmed' ? '费用待确认' : '')
    ].filter(Boolean).join(' · ');
    const outcome = t.status === 'succeeded' ? '' : stepFailure(t) || (t.status === 'running' ? '进行中' : '未完成');
    const prompt = t.arguments?.prompt || '';
    const thumbs = imgs.length ? `<div class="activity-images">${imgs.map((im, idx) =>
      `<a class="activity-thumb" href="${escapeHTML(im.url)}" target="_blank" rel="noopener noreferrer" title="查看原图">
        <img src="${escapeHTML(im.url)}" alt="生成图片 ${idx + 1}" loading="lazy">
        ${im.width && im.height ? `<span>${im.width}×${im.height}</span>` : ''}
      </a>`).join('')}</div>` : '';
    const refs = Array.isArray(data?.references) && data.references.length ?
      `<p class="journal-url">参考图 · ${data.references.map(r => escapeHTML(r)).join(' · ')}</p>` : '';
    return `<div class="activity-image-run"><p class="journal-url">${escapeHTML(prompt)}${outcome ? ` <small>${escapeHTML(outcome)}</small>` : ''}</p>${meta ? `<p class="journal-url"><small>${escapeHTML(meta)}</small></p>` : ''}${refs}${thumbs}</div>`;
  }).join('');
  const firstPrompt = (running.at(-1) || runs[0]).arguments?.prompt || '';
  const title = running.length ? (totalImages > 0 ? `生成了 ${totalImages} 张图片（进行中）` : '正在生成图片') :
    totalImages > 0 ? `生成了 ${totalImages} 张图片` : '尝试生成图片';
  const preview = firstPrompt ? stepPreview(firstPrompt) : '';
  const warning = failed.length ? `<span class="journal-warning">${activityIcon('triangle-alert')}${escapeHTML(totalImages > 0 ? '部分生图未完成' : '生图未完成')}</span>` : '';
  return activityStep('image', title, rows, preview + warning, 'image');
}

function savedPiece(save) {
  const title = escapeHTML(save.title);
  // 老回执有时只有标题，个人草稿也不一定已分享到当前聊天。没有可读版本时保留保存事实。
  if (!save.readable) return `<p>${title}${save.version ? `<small>第 ${save.version} 版 · 本聊天中不可阅读</small>` : ''}</p>`;
  return `<button class="saved-piece" data-action="artifact" data-id="${escapeHTML(save.id)}" data-version="${save.version}">
    ${coverImage(save)}<span>${title}<small>阅读第 ${save.version} 版 ${icon('chevron-right')}</small></span></button>`;
}
function activityDetailBody(d) {
  const facts = d.facts || [], replies = d.messages || [];
  const author = d.member_id ? authorName(d.member_id) : '群聊';
  const group = roomData.conversation.kind === 'group';
  const meta = [group && roomData.conversation.name, d.trigger, activityTime(d.at)].filter(Boolean).join(' · ');
  const source = d.source;
  // 短问题直接成为标题。长消息、投票和多段原文原样保留，避免把整页聊天排成大标题。
  const concise = source?.body && !source.question && !source.body.includes('\n') && source.body.length <= 72 && activityPlainText(source.body) === source.body.trim();
  const heading = concise ? source.body : d.title;
  const intro = !source ? '' : concise ?
    `<div class="journal-source"><span>${d.reply_reference ? '回复' : '来自'} ${escapeHTML(authorName(source.author_id))} · ${escapeHTML(activityTime(source.at))}</span>${sourceLink(source.id)}</div>` :
    `<h4>${d.reply_reference ? '回复的消息' : '从这条消息开始'}</h4>${activityQuote(source)}`;

  const files = activityFiles(d.tools);
  const wsSteps = workspaceSteps(d);
  let steps = '';
  const modeFact = facts.find(f => f.label === '切换模式');
  if (modeFact) {
    steps += activityStep(factIcon(modeFact.label), modeFact.label, '', stepPreview(modeFact.text));
  }
  steps += requestSteps(d,'search') + requestSteps(d,'read_page') + wsSteps + imageSteps(d);
  const note = facts.find(f => f.label === '笔记' || f.label === '关于我');
  if (note || ['保存了笔记','更新了关于我'].includes(d.status) || d.tools?.some(t => t.name === 'remember' && (t.status === 'succeeded' || t.status === 'running'))) {
    const noteTitle = note?.more === '进行中' ? '正在更新关于我' : '更新了关于我';
    steps += activityStep('sticky-note', noteTitle, '', note ? stepPreview(note.text) : '');
  }
  if (d.saves?.length) steps += activityStep('download','保存了作品','',d.saves.map(savedPiece).join(''));
  for (const f of facts) {
    if (f.message_excerpt || ['切换模式','搜索','复用搜索','查看缓存','阅读','网页','笔记','关于我','失败','保存','生成图片'].includes(f.label)) continue;
    if (f.label === '工作区' && wsSteps) continue;
    if (f.label === '导出文件' && files) continue;
    if (f.label === '未完成' && f.text === '阅读网页' && d.tools?.some(t=>t.name==='read_page' && t.status==='failed')) continue;
    if (f.label === '未完成' && f.text === '工作区' && wsSteps) continue;
    if (f.label === '提问' && replies.some(m => m.question)) continue;
    const title = typeof factHeadline === 'function' ? factHeadline(f) : f.label;
    const redundantMore = (f.count && f.more?.startsWith('共 ')) || (!f.count && f.more === '进行中' && title.startsWith('正在'));
    const more = redundantMore ? '' : f.more;
    steps += activityStep(factIcon(f.label), title, '', stepPreview([f.text,more].filter(Boolean).join(' · ')));
  }
  if (replies.length) {
    const excerptFact = facts.find(f => f.message_excerpt);
    const first = excerptFact?.text || replies[0].body || replies[0].question?.text || '';
    const title = (d.source_id ? '已回复 ' : '已发送 ') + replies.length + ' 条消息';
    steps += activityStep('messages-square', title, replies.map(activityQuote).join(''), stepPreview('“'+activityPlainText(first)+'”'), 'replies');
  }
  for (const f of facts.filter(f => f.label === '失败')) {
    steps += activityStep('triangle-alert', f.text, '', f.at ? stepPreview(activityTime(f.at)) : '');
  }
  // 只根据本人的送达记录、工作状态给出结果。网页失败不抹掉已送达的回复，未结束也不标为完成。
  const partial = d.tools?.some(t=>t.status === 'failed') || facts.some(f=>['未完成','结果未确认'].includes(f.label));
  let status = d.running ? (d.status || '进行中') : (d.status && !['已回复','保存了笔记','更新了关于我'].includes(d.status) ? d.status : '');
  if (!status && d.failed && !facts.some(f => f.label === '失败')) status = '未完成';
  if (!status && !d.failed && !replies.length) {
    status = {running:'进行中', waiting_budget:'等待额度恢复', paused:'已暂停', stopped:'已停止'}[d.work?.status] || '';
  }
  let success = '';
  if (!d.failed && !d.running && !status) {
    if (replies.length && (partial || !d.work || d.work.status !== 'done')) success = d.source_id ? '回复已发出' : '消息已发出';
    else if (!partial && d.work?.status === 'done') success = '行动已完成';
  }
  const result = success ? `<div class="journal-complete">${activityIcon('circle-check')}${success}</div>` :
    d.running ? `<p class="journal-status journal-live">${escapeHTML(status)}</p>` :
    status ? `<p class="journal-status">${escapeHTML(status)}</p>` : '';
  return `<div class="activity-owner">${d.member_id ? avatar(member(d.member_id),true) : icon('users')}
    <span><strong>${escapeHTML(author)}</strong><small>${escapeHTML(meta)}</small></span></div>
    <h3 class="detail-title">${escapeHTML(heading)}</h3>${intro}
    ${steps ? `<div class="journal-steps">${steps}</div>` : ''}${result}${files}${browserTimeline(d.browser)}${activityDiagnostics(d)}`;
}
