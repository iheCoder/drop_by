'use strict';

// 必须在 drop 事件内取得目录入口。Chromium 会把同一目录拆成多批，
// 直到返回空数组才算读完。保留 File 引用，确认前不读取其他文件的正文。
async function droppedSkillFiles(transfer) {
  const items = Array.from(transfer.items).filter(item => item.kind === 'file');
  if (items.length > 1) throw new Error('请一次拖入一个技能文件夹。');
  const folder = items[0]?.webkitGetAsEntry?.();
  if (!folder?.isDirectory) throw new Error('请拖入包含 SKILL.md 的文件夹，或点击重新选择。');
  const files = [];
  async function visit(dir) {
    const reader = dir.createReader();
    for (;;) {
      const entries = await new Promise((resolve,reject) => reader.readEntries(resolve,reject));
      if (!entries.length) break;
      for (const entry of entries) {
        if (entry.isDirectory) await visit(entry);
        else {
          const file = await new Promise((resolve,reject) => entry.file(resolve,reject));
          files.push({path:entry.fullPath.slice(1), file});
        }
      }
    }
  }
  await visit(folder);
  return files;
}

// 目录覆盖聊天和列表。左栏和原来的聊天 DOM 都保留，返回时草稿、附件和阅读位置不变。
function changeDirectoryView(change) {
  if (!document.startViewTransition || matchMedia('(prefers-reduced-motion:reduce)').matches) return change();
  document.startViewTransition(change);
}

function openCapabilities(slash) {
  // 从个人中心展开时共享同一个容器。斜杠入口直接沿用聊天草稿与插入位置。
  const fromAccount = workspaceView === 'account';
  if (fromAccount) return changeDirectoryView(() => showDirectory(slash, true));
  showDirectory(slash, false);
}

function showDirectory(slash, fromAccount) {
  const page = $('capability-page');
  if (!page.hidden) return;
  skillPicker.close();
  closeWorkspace(false);
  closePanel();
  closeTransient();
  rememberDraft();
  $('sidebar').classList.remove('open');
  $('mobile-nav').setAttribute('aria-expanded','false');
  const {glyph,mark,categories,featured,match} = skillCatalog;
  const room = roomData?.conversation, esc = escapeHTML;
  const lifetime = new AbortController(), {signal} = lifetime;
  let tab='discover', category='', query=slash?.query || '';
  const pages = {}, requests = {};
  let shown=[], remote=null, lookup, saving=false;
  let hovered, entering, leaving, detailItem;
  const tabs = [
    ['discover','发现技能','Compass'], ['installed','已安装','SquaresFour'],
    ['tools','工具','Wrench'], ['history','安装记录','ClockCounterClockwise']
  ];
  const overlay = `<div class="folder-overlay" aria-hidden="true">${glyph('document_folder',60)}松开以预览技能</div>`;
  page.hidden = false;
  page.innerHTML = `
    <header class="bar">
      <div class="bar-title"><h1 tabindex="-1">工具与技能</h1></div>
      <nav aria-label="目录">${tabs.map(([key,label,icon]) => `<button data-tab="${key}">${glyph(icon,18)}${label}${key==='installed' ? '<small></small>':''}</button>`).join('')}</nav>
      <div class="bar-tail"><button class="square" data-do="exit" aria-label="关闭工具与技能">${glyph('X',18)}</button></div>
    </header>
    <div class="scroller"><div class="content">
      <div data-head></div><div data-controls></div><div data-notice role="status"></div>
      <div data-issues></div><div data-list></div>
    </div></div>
    <aside class="peek" aria-label="技能预览" hidden></aside>
    ${overlay}
    <dialog></dialog>`;
  const find = selector => page.querySelector(selector);
  const scroller = find('.scroller'), preview = find('.peek'), dialog = find('dialog');
  const list = find('[data-list]'), controls = find('[data-controls]'), notice = find('[data-notice]');
  const installed = () => pages.installed?.items || [];
  const records = () => pages.history?.items || [];
  const buttons = () => page.querySelectorAll('[data-do="install"],[data-do="toggle"],[data-do="import"],[data-do="restore"],[data-do="remove"]');
  function leave() {
    if (!fromAccount) return exit();
    changeDirectoryView(() => {
      exit();
      account();
      document.querySelector('[data-action="capabilities-open"]').focus({preventScroll:true});
    });
  }

  // 选技能去聊天、直接点击侧栏时不重开个人中心。
  function exit() {
    dialog.close();
    hidePreview();
    lookup?.abort();
    for (const request of Object.values(requests)) request.abort();
    lifetime.abort();
    clearDrop();
    page.replaceChildren();
    page.hidden = true;
    page.onclick = page.onpointerdown = page.onkeydown = null;
    ($('composer-wrap').hidden ? $('welcome-action') : $('message-input')).focus({preventScroll:true});
  }

  // 公开推荐是可离线浏览的选单，安装态来自登记记录。同名技能按完整来源区分。
  function decorate(item) {
    const local = item.source !== 'skills.sh';
    const record = records().find(r => r.kind === 'skill' && r.active &&
      (local ? r.name === item.name : r.source === 'skills.sh' && r.origin === item.id));
    const sourceID = local ? (record?.source === 'skills.sh' ? record.origin : '') : item.id;
    const own = record && installed().find(s => s.name === record.name);
    // 来源目录和实际名称可能不同。已安装页保留包的真实身份，
    // 发现页同时标明它登记成了哪个名称，旧记录也不靠猜测改写。
    const renamed = own && sourceID && sourceID.split('/').at(-1) !== own.name;
    if (local && renamed) return {...own,sourceID,record};
    const known = featured.find(s => s.id === sourceID);
    // 发现页需要同时核对市场来源和本机目录。未读到、读取失败、两份数据不一致都不能冒充未安装。
    let installState = '';
    if (!local) {
      if (!pages.installed || !pages.history) installState = '正在读取…';
      else if (pages.installed.error || pages.history.error || (record && !own)) installState = '状态未知';
    }
    return {...known,...item,...own,installState,
      installable:!installState && !own && Boolean(item.installable),title:known?.title || item.title || item.name,
      description:item.description || known?.description || own?.description || '',sourceID,record,renamed};
  }
  const title = s => esc(s.title || s.name);
  const usable = s => s.enabled && !s.issue && s.members?.length !== 0;
  function publisher(s) {
    if (s.sourceID) return s.sourceID.split('/').slice(0,-1).join('/');
    if (s.record) return s.record.origin;
    if (s.kind === 'tool') return s.source;
    return '本机目录';
  }
  function source(s) {
    if (!s.sourceID) return esc(publisher(s));
    // 官网发布的技能与 GitHub 仓库在 skills.sh 使用不同的详情页路径。
    const parts = s.sourceID.split('/');
    const url = 'https://skills.sh/' + (parts.length === 2 ? 'site/' : '') + parts.map(encodeURIComponent).join('/');
    return `<a class="link" href="${esc(url)}" target="_blank" rel="noopener noreferrer">${esc(publisher(s))}${glyph('ArrowUpRight',14)}</a>`;
  }
  function status(s) {
    if (s.installState) return s.installState;
    if (s.issue) return '有异常';
    if (s.installable) return '未安装';
    if (s.kind === 'tool') return usable(s) ? '可用' : '暂不可用';
    return s.enabled ? '已启用' : '已停用';
  }
  const code = s => `<code>${s.kind === 'tool' ? '' : '/'}${esc(s.name)}</code>`;
  function tile(s,i) {
    const tool = s.kind === 'tool', manage = tab === 'installed';
    let action = '';
    if (manage) {
      action = `<button class="switch" role="switch" aria-checked="${s.enabled}" aria-label="${s.enabled?'停用':'启用'}${title(s)}" data-do="toggle"></button>`;
    } else if (!tool && s.installState) {
      action = `<button class="tagbtn owned" data-do="detail">${s.installState}</button>`;
    } else if (s.installable && !s.issue) {
      action = `<button class="tagbtn" data-do="install" aria-label="安装${title(s)}">${glyph('Plus',14)}安装</button>`;
    } else if (!tool) {
      const label = usable(s) ? (s.renamed ? '登记为 /'+esc(s.name) : '已安装') : status(s);
      action = `<button class="tagbtn owned" data-do="detail">${glyph(usable(s)?'Check':'PauseCircle',15)}${label}</button>`;
    }
    return `<article class="tile ${s.issue || s.enabled === false ? 'paused':''}" data-index="${i}">
      <div class="tile-top">${mark(s)}<div class="tile-identity">
        <h3><button data-do="detail" aria-label="查看${title(s)}详情">${title(s)}</button></h3>
        ${tool ? (usable(s) ? '' : '<div class="metadata">暂不可用</div>') : `<div class="metadata"><span>${esc(publisher(s))}</span></div>`}
      </div>${action ? `<div class="tile-actions">${action}</div>` : ''}</div>
      <p>${esc(s.issue || s.summary || s.description || '查看来源与使用说明')}</p>
      ${manage ? `<div class="tile-end">${code(s)}<button data-do="compose" ${!usable(s) || !room ? 'disabled':''}>${usable(s)?'去聊天':status(s)}${glyph('ArrowUpRight',14)}</button></div>` : ''}
    </article>`;
  }

  const actor = r => !r.member_id || r.member_id === 'user' ? '你手动安装' : (member(r.member_id)?.name || r.member_id)+' 自动安装';
  const when = r => new Date(r.created_at).toLocaleString('zh-CN',{dateStyle:'medium',timeStyle:'short'});
  const recordStatus = r => r.active ? r.enabled === false ? '已停用' : '已登记' : '历史版本';
  function recordList(items) {
    return `<section class="records"><h2>安装记录</h2>${items.map((r,i) => `<button class="record" data-index="${i}" data-do="record">
      ${mark(r,40)}<span><strong>${esc(r.name)}</strong><small>${esc(actor(r))} · ${esc(r.origin)}</small></span>
      <small>${recordStatus(r)}</small><time>${esc(when(r))}</time>${glyph('CaretRight')}</button>`).join('')}
      ${!items.length ? '<p>暂无安装记录。</p>' : ''}</section>`;
  }

  function heading() {
    const discover = tab === 'discover', manage = tab === 'installed';
    for (const button of page.querySelectorAll('nav [data-tab]')) {
      if (button.dataset.tab === tab) button.setAttribute('aria-current','page');
      else button.removeAttribute('aria-current');
    }
    find('.content').classList.toggle('non-discovery',!discover);
    const prompt = matchMedia('(max-width:350px)').matches ? '搜索技能或用途' : '搜索技能，或输入你想做的事';
    const placeholder = discover ? prompt : manage ? '搜索已安装的技能' : '搜索工具名或用途';
    find('[data-head]').innerHTML = tab === 'history' ? '' : `
      <section class="${discover ? 'scene' : 'manage-head'}">
        <h2>${discover ? '想让朋友学会什么？' : manage ? '已安装的技能' : '可用工具'}</h2>
        <form class="finder" role="search">
          ${glyph('MagnifyingGlass',21)}
          <input type="text" autocomplete="off" placeholder="${placeholder}" aria-label="搜索" value="${esc(query)}">
          <button type="button" class="square clear" aria-label="清空搜索" data-do="clear" hidden>${glyph('X',14)}</button><kbd>⌘ K</kbd>
          ${discover ? `<button class="online" aria-label="在线搜索 skills.sh" type="submit">${glyph('Globe',17)}在线搜索</button>` : ''}
        </form>
        ${discover ? '<div class="hint"></div>' : manage ? `<button class="btn white" data-do="import">${glyph('Plus')}导入技能</button>` : ''}
      </section>`;
    const form = find('.finder');
    if (!form) return;
    form.onsubmit = event => { event.preventDefault(); if (discover) online(); };
    form.oninput = event => change(event.target.value);
    const input = form.querySelector('input');
    input.onfocus = input.onblur = () => requestAnimationFrame(() => {
      if (form.isConnected) hint();
    });
  }

  function hint() {
    const input = find('.finder input');
    if (!input) return;
    find('.clear').hidden = !query;
    find('kbd').hidden = Boolean(query);
    if (tab !== 'discover') return;
    const el = find('.hint');
    if (query.trim()) {
      el.textContent = remote ? '来源 · skills.sh 在线目录' : '回车或点「在线搜索」，将搜索词发给 skills.sh';
    } else if (document.activeElement === input) {
      el.innerHTML = '试试' + ['做 PPT','整理笔记','PDF','海报'].map(term => `<button data-do="term">${term}</button>`).join('');
    } else {
      el.replaceChildren();
    }
  }

  // 一些公开索引只提供名称。只加载滚动到的卡片，并让悬停与详情共用这一份说明。
  const descriptions = new Map();
  const visible = new IntersectionObserver(entries => {
    for (const entry of entries) {
      const card = entry.target;
      if (!entry.isIntersecting || !card.isConnected) continue;
      visible.unobserve(card);
      const item = shown[card.dataset.index];
      if (item.description || !item.sourceID) continue;
      const id = item.sourceID;
      if (!descriptions.has(id)) {
        descriptions.set(id, api('/api/market/description?' + new URLSearchParams({id}), {signal})
          .then(result => result.description).catch(() => ''));
      }
      descriptions.get(id).then(description => {
        if (!card.isConnected || !description || signal.aborted) return;
        item.description = description;
        card.querySelector('p').textContent = description;
        if (hovered === card) preview.querySelector('p').textContent = description;
        if (dialog.open && detailItem === item) {
          const target = dialog.querySelector('.description');
          if (target) target.textContent = description;
        }
      });
    }
  },{root:scroller});
  signal.addEventListener('abort', () => visible.disconnect());

  function render() {
    visible.disconnect();
    hidePreview();
    find('nav small').textContent = !pages.installed ? '…' : pages.installed.error ? '—' : installed().length;
    const sources = tab === 'tools' ? [pages.tools] : [pages.installed, pages.history];
    const issues = sources.flatMap(data => data?.error ? [data.error] : data?.issues || []);
    find('[data-issues]').innerHTML = issues.length ? `<details><summary>有 ${issues.length} 项未能读取</summary>
      ${issues.map(reason => `<p>${esc(reason)}</p>`).join('')}<button class="link" data-do="refresh">重新读取</button></details>` : '';
    controls.innerHTML = '';
    hint();
    if (tab === 'history') {
      list.innerHTML = !pages.history ? '正在读取…' : pages.history.error ? '暂时无法读取安装记录' : recordList(records());
      return;
    }
    const q = query.trim(), discover = tab === 'discover', manage = tab === 'installed';
    if (discover && !q) {
      controls.innerHTML = `<div class="subnav">
        <div class="cats">${categories.map((categoryName,i) => `<button aria-pressed="${category === (i ? categoryName : '')}" data-category="${i ? categoryName : ''}">${categoryName}</button>`).join('')}</div>
      </div>`;
    } else if (manage) {
      controls.innerHTML = `<div class="info-line">聊天时输入 / 可以直接点名，也可以一次选多个技能。
        ${room ? `<button data-do="compose">去聊天试试${glyph('ArrowUpRight',14)}</button>` : ''}</div>`;
    }
    if (remote) {
      shown = remote.items.map(decorate);
    } else if (discover) {
      shown = featured.filter(item => !category || item.category === category).map(decorate);
    } else {
      shown = manage ? installed().map(decorate) : (pages.tools?.items || []).filter(s => s.kind === 'tool').map(skillCatalog.presentTool);
    }
    // 目录到达后列表可能重排。筛选前按市场 ID 或本机 ID 找回同一条技能，同步打开的详情。
    if (dialog.open && detailItem?.kind === 'skill') {
      const current = shown.find(s => discover ? s.sourceID === detailItem.sourceID : s.id === detailItem.id);
      if (current) detail(current);
    }
    if (q) {
      if (!remote) shown = shown.map(s => ({s,score:match(s,q)})).filter(hit => hit.score)
        .sort((a,b) => b.score-a.score).map(hit => hit.s);
      controls.insertAdjacentHTML('beforeend',`<div class="subnav query"><span>${remote?'skills.sh 在线结果':discover?'精选技能':'搜索结果'} <small>${shown.length}</small></span>
        <button class="link" data-do="${remote?'offline':'clear'}">${remote?'返回精选结果':'清空筛选'}${glyph(remote?'ArrowLeft':'X',14)}</button></div>`);
    }
    let body = shown.length ? `<div class="grid">${shown.map(tile).join('')}</div>` : '';
    if (remote?.loading || (!discover && !pages[tab])) {
      body += '<p role="status">正在读取…</p>';
    } else if (!discover && pages[tab].error) {
      body = `<p role="status">暂时无法读取${manage?'已安装的技能':'工具目录'}</p>`;
    } else if (remote?.error) {
      body += `<div class="empty">${glyph('warning',50)}<h3>暂时无法读取在线目录</h3><p>${esc(remote.error)}</p><button class="btn" data-do="online">重试</button></div>`;
    } else if (!shown.length) {
      const empty = manage && !installed().length ? '还没有安装技能' : '没有匹配的结果';
      body = `<div class="empty">${glyph('search_sparkle',54)}<h3>${empty}</h3>
        ${discover && !remote && q ? '<button class="btn" data-do="online">去 skills.sh 搜索</button>' : discover ? '<button class="btn" data-do="clear">换个关键词</button>' : '<button class="btn" data-tab="discover">去发现技能</button>'}</div>`;
    } else if (remote?.has_more) {
      body += `<button class="btn more" data-do="online">查看更多结果${glyph('CaretDown',14)}</button>`;
    }
    list.innerHTML = body;
    if (remote) list.querySelectorAll('.tile').forEach(card => visible.observe(card));
    for (const button of buttons()) button.disabled = saving;
  }

  function change(value) {
    lookup?.abort();
    remote = null;
    query = value;
    category = '';
    if (find('.finder input')) find('.finder input').value = value;
    render();
  }

  // 输入仅过滤当前目录。主动提交搜索词才请求线上目录，连续翻页用服务端返回的游标。
  async function online(more = false) {
    if (!query.trim()) return find('.finder input').focus();
    find('.finder input').blur();
    lookup?.abort();
    const request = lookup = new AbortController();
    if (!more || !remote) remote = {items:[]};
    remote.loading = true;
    remote.error = '';
    render();
    try {
      const params = new URLSearchParams({source:'skills.sh', query:query.trim(), offset:remote.next_offset || 0, limit:24});
      const results = await api('/api/market?' + params, {signal:request.signal});
      if (request.signal.aborted) return;
      const found = (results.items || []).map(s => ({kind:'skill', ...s, installable:true}));
      remote = {...results, items:[...remote.items, ...found]};
    } catch (error) {
      if (request.signal.aborted) return;
      remote.loading = false;
      remote.error = error.message;
    }
    render();
  }

  function navigate(key) {
    clearDrop();
    lookup?.abort();
    requests.tools?.abort();
    tab = key;
    query = category = '';
    remote = null;
    scroller.scrollTop = 0;
    heading();
    if (tab === 'tools') refreshTools();
    else render();
    find('nav [aria-current]').focus({preventScroll:true});
  }

  function hidePreview() {
    clearTimeout(entering);
    clearTimeout(leaving);
    hovered?.classList.remove('raised');
    hovered = null;
    preview.hidden = true;
  }
  function showPreview(card) {
    if (tab === 'tools' || dialog.open || !matchMedia('(hover:hover) and (min-width:740px)').matches) return;
    hidePreview();
    entering = setTimeout(() => {
      if (!card.isConnected) return;
      const index = card.dataset.index, s = shown[index];
      hovered = card;
      card.classList.add('raised');
      preview.innerHTML = `<header>${mark(s,27)}<b>${title(s)}</b></header>
        <p>${esc(s.issue || s.more || s.description || publisher(s))}</p>
        ${example(s)}<footer>${code(s)}<button class="link" data-index="${index}" data-do="detail">查看详情${glyph('CaretRight',12)}</button></footer>`;
      preview.hidden = false;
      const b = card.getBoundingClientRect(), w = preview.offsetWidth, h = preview.offsetHeight;
      let x = b.right + 12, y = b.top + (b.height - h) / 2;
      if (x + w > innerWidth - 12) x = b.left - w - 12;
      if (x < 10) { x = b.left; y = b.bottom + 10; if (y+h > innerHeight) y = b.top-h-10; }
      preview.style.top = Math.max(10,Math.min(y,innerHeight-h-10)) + 'px';
      preview.style.left = Math.max(10,Math.min(x,innerWidth-w-10)) + 'px';
    }, 400);
  }
  list.onpointerover = event => {
    const card = event.target.closest('.tile');
    if (!card || event.pointerType !== 'mouse') return;
    if (event.target.closest('.tile-actions,.tile-end')) return hidePreview();
    if (!card.contains(event.relatedTarget)) showPreview(card);
  };
  list.onpointerout = event => {
    const card = event.target.closest('.tile');
    if (card && !card.contains(event.relatedTarget)) {
      clearTimeout(entering);
      if (hovered === card) leaving = setTimeout(hidePreview, 180);
    }
  };
  list.addEventListener('focusin', event => {
    if (event.target.matches('.tile h3 button:focus-visible')) showPreview(event.target.closest('.tile'));
  });
  list.addEventListener('focusout', hidePreview);
  preview.onpointerenter = () => clearTimeout(leaving);
  preview.onpointerleave = hidePreview;
  scroller.onscroll = hidePreview;
  window.addEventListener('resize', hidePreview, {signal});

  function example(s) {
    return s.example ? `<div class="example"><b>可以这样说</b><p>${esc(s.example)}</p></div>` : '';
  }
  function modal(label, content, item, origin) {
    hidePreview();
    detailItem = item;
    dialog.setAttribute('aria-label',label);
    dialog.innerHTML = `<div class="paper"><header><h2>${esc(label)}</h2>
      <button class="square" data-do="dismiss" aria-label="关闭">${glyph('X',18)}</button></header>
      <div class="dialog-body"><div role="alert"></div>${content}</div></div>`;
    if (!dialog.open) {
      dialog.showModal();
      // 先测量目标容器，位移只提示点击方向，背景与纸面同时淡入。
      const r = dialog.getBoundingClientRect();
      const b = origin?.getBoundingClientRect();
      const dx = b ? (b.x+b.width/2-r.x-r.width/2)*.1 : 0;
      const dy = b ? (b.y+b.height/2-r.y-r.height/2)*.1 : 14;
      dialog.style.setProperty('--dx', Math.max(-36, Math.min(36, dx))+'px');
      dialog.style.setProperty('--dy', Math.max(-24, Math.min(24, dy))+'px');
      dialog.getBoundingClientRect();
      dialog.classList.add('lit');
    }
  }
  function skillActions(s) {
    let actions = '';
    if (s.installState) {
      if (pages.installed && pages.history) actions = '<button class="btn" data-do="refresh">重新读取</button>';
    } else if (s.installable) {
      if (!s.issue) actions = `<button class="btn" data-do="install">${glyph('Plus')}安装技能</button>`;
    } else {
      actions = `${s.managed ? `<button class="link remove" data-do="remove">${glyph('TrashSimple')}移除登记</button>` : ''}
        <button data-do="toggle" class="btn white">${s.enabled?'停用':'启用技能'}</button>
        ${usable(s) && room ? `<button class="btn" data-do="compose">${glyph('ChatCircleDots',18)}在聊天中使用</button>` : ''}`;
    }
    return actions;
  }

  function detail(s, origin) {
    const tool = s.kind === 'tool';
    const actions = tool ? '' : skillActions(s);
    modal(tool?'工具详情':'技能详情', `
      <section class="identity">${mark(s,62)}<div><h2>${title(s)}</h2><p>${source(s)}</p></div></section>
      ${tool ? example(s) : ''}
      <p class="description">${esc(s.summary || s.description)}${esc(s.more)}</p>
      ${s.summary && s.description ? `<details><summary>原始工具说明</summary><p>${esc(s.description)}</p></details>` : ''}
      ${tool ? '' : example(s)}
      ${s.id === 'tool:run_command' ? `<div class="example"><b>${s.enabled ? '可以直接使用' : '尚未启用'}</b>
        <p>${s.enabled ? '无需安装技能。朋友可以在临时目录运行命令，也可以把项目放进个人目录，留到下次继续。' : '在 Mac 上将 capabilities.workspace.enabled 设为 true，重启 Drop By 后即可使用。'}</p></div>` : ''}
      <dl><dt>${tool?'工具名':'点名使用'}</dt><dd>${code(s)}</dd>
      ${s.installs ? `<dt>安装量</dt><dd>${esc(s.installs.toLocaleString('zh-CN'))} · skills.sh</dd>` : ''}
      ${s.aliases?.length ? `<dt>别名</dt><dd>${esc(s.aliases.join('、'))}</dd>` : ''}
      ${s.dependencies?.length ? `<dt>依赖</dt><dd>${esc(s.dependencies.join('、'))}</dd>` : ''}
      ${!tool && s.source !== 'skills.sh' ? `<dt>本机目录</dt><dd>${esc(s.source)}</dd>` : ''}
      ${s.members ? `<dt>可用成员</dt><dd>${esc(s.members.map(id => member(id)?.name || id).join('、') || '当前聊天中无人可用')}</dd>` : ''}
      <dt>当前状态</dt><dd>${status(s)}${s.issue ? ' · '+esc(s.issue) : ''}</dd>
      ${s.record ? `<dt>安装记录</dt><dd><button class="link" data-do="record">${esc(actor(s.record))} · ${esc(when(s.record))}${glyph('CaretRight',13)}</button></dd>` : ''}
      </dl>${actions ? `<footer>${actions}</footer>` : ''}`, s, origin);
  }

  function showRecord(r) {
    const type = {mcp:'MCP 服务',environment:'运行环境',skill:'技能'}[r.kind];
    const manage = r.active && (r.kind !== 'skill' || installed().some(s => s.name === r.name && s.managed));
    modal('安装记录', `<section class="identity">${mark(r)}<div><h2>${esc(r.name)}</h2><p>${esc(actor(r))} · ${esc(when(r))}</p></div></section>
      <dl><dt>类型</dt><dd>${type}</dd>
      <dt>来源</dt><dd>${esc(r.source)} · ${esc(r.origin)}</dd>
      <dt>版本</dt><dd>${esc(r.version)}</dd>
      <dt>当前状态</dt><dd>${recordStatus(r)}</dd></dl>
      <footer>
        ${manage ? '<button class="link remove" data-do="remove">移除登记</button>' : ''}
        ${r.active ? `<button class="btn" data-do="toggle">${r.enabled === false?'启用':'停用'}</button>` :
          '<button class="btn" data-do="restore">恢复此版本</button>'}
      </footer>`, r);
  }

  // 整个已安装页都能接收目录。弹窗打开时只让本机导入表单接管拖放，
  // 其余标签页以及聊天里的拖放、文字选择保持原来的行为。
  function dropTarget(event) {
    if (tab !== 'installed' || !event.dataTransfer.types.includes('Files')) return;
    event.preventDefault();
    if (saving || closing) return;
    return dialog.open ? find('#skill-import [data-local]:not([hidden])') : page;
  }
  function clearDrop() {
    page.classList.remove('receiving');
    find('[data-local]')?.classList.remove('receiving');
  }
  page.addEventListener('dragover', event => {
    const target = dropTarget(event);
    if (!target) return;
    event.dataTransfer.dropEffect = 'copy';
    if (!target.classList.contains('receiving')) {
      hidePreview();
      target.classList.add('receiving');
    }
  }, {signal});
  page.addEventListener('dragleave', event => {
    if (!page.contains(event.relatedTarget)) clearDrop();
  }, {signal});
  page.addEventListener('drop', event => {
    clearDrop();
    const target = dropTarget(event);
    if (!target) return;
    if (target === page) importer();
    previewDrop(droppedSkillFiles(event.dataTransfer));
  }, {signal});

  let previewDrop;
  function importer() {
    modal('导入技能', `<form id="skill-import">
      <div class="sources" role="group" aria-label="来源">
        <button type="button" data-source="local" aria-pressed="true">本机文件夹</button>
        <button type="button" data-source="github" aria-pressed="false">GitHub 仓库</button>
      </div>
      <section data-local>
        ${overlay}
        <input type="file" name="folder" webkitdirectory multiple hidden>
        <button class="folder-pick" type="button" data-pick>
          ${glyph('document_folder',54)}
          <strong>将技能文件夹拖到这里</strong>
          <span>选择文件夹</span>
        </button>
        <div class="folder-preview" hidden>
          <div data-summary aria-live="polite"></div>
          <button type="button" class="link" data-pick>重新选择</button>
        </div>
      </section>
      <section data-git hidden>
        <label>仓库<input name="repo" spellcheck="false" autocomplete="off" placeholder="owner/repo"></label>
        <label>技能目录<small>选填</small><input name="path" placeholder="skills/reading-notes" spellcheck="false"></label>
        <label>分支、标签或提交<small>选填</small><input name="ref" placeholder="默认分支" spellcheck="false"></label>
      </section>
      <footer><button class="btn" type="submit" disabled>导入</button></footer>
    </form>`);
    const form = $('skill-import'), fields = form.elements;
    const sources = form.querySelectorAll('[data-source]');
    const submit = form.querySelector('[type=submit]');
    const summary = find('[data-summary]'), alert = dialog.querySelector('[role=alert]');
    let local = true, selection, pending;

    function update() {
      find('[data-local]').hidden = !local;
      find('[data-git]').hidden = local;
      submit.parentElement.hidden = local && !selection;
      submit.disabled = local ? !selection : !fields.repo.value.trim();
      submit.textContent = local ? '导入技能' : '导入';
      alert.textContent = '';
    }

    // 选择和拖放都先读取声明。重新选择时，让旧请求失效，避免慢响应覆盖新预览。
    async function previewFolder(files) {
      const current = pending = files;
      selection = null;
      update();
      find('.folder-pick').hidden = true;
      find('.folder-preview').hidden = false;
      summary.textContent = '正在读取文件夹…';
      try {
        const items = await files;
        const entry = items.find(item => item.path.split('/').length === 2 && item.path.endsWith('/SKILL.md'));
        if (!entry) throw new Error('这个文件夹中没有找到 SKILL.md。请选择直接包含它的文件夹。');
        const body = new FormData();
        body.append('metadata', entry.file);
        const skill = await api('/api/skills/upload?preview=1', {method:'POST', body, signal});
        if (current !== pending || !form.isConnected) return;
        selection = {skill, items};
        summary.innerHTML = `<div class="identity">${mark(skill,44)}<div><h2>${esc(skill.name)}</h2>
          <p>${esc(entry.path.split('/')[0])} · ${items.length} 个文件</p></div></div>
          <p>${esc(skill.description)}</p>`;
      } catch (error) {
        if (current !== pending || !form.isConnected) return;
        summary.textContent = error.message;
      }
      if (local) update();
    }

    previewDrop = previewFolder;
    // 清空原生控件，支持修正文件后再次选中同一个目录。取消选择保留之前的预览。
    for (const button of form.querySelectorAll('[data-pick]')) button.onclick = () => fields.folder.click();
    fields.folder.onchange = () => {
      const items = Array.from(fields.folder.files, file => ({path:file.webkitRelativePath, file}));
      fields.folder.value = '';
      if (items.length) previewFolder(items);
    };
    fields.repo.oninput = update;
    for (const button of sources) button.onclick = () => {
      local = button.dataset.source === 'local';
      for (const el of sources) el.setAttribute('aria-pressed', el === button);
      update();
    };
    form.onsubmit = event => {
      event.preventDefault();
      if (submit.disabled) return;
      if (!local) {
        const args = {source:'github', id:fields.repo.value, path:fields.path.value, ref:fields.ref.value};
        return save(() => post('/api/install', args), '技能已导入。');
      }
      // 字段名携带相对路径，文件本身直接交给浏览器传输，不转换成 Base64。
      const body = new FormData();
      for (const {path,file} of selection.items) body.append(encodeURIComponent(path), file);
      save(() => api('/api/skills/upload', {method:'POST', body}), '已导入「'+selection.skill.name+'」。');
    };
    update();
    find('.folder-pick').focus({preventScroll:true});
  }

  // 每页独立返回，能先看到的技能或记录不必等另一份数据。离开工具页时丢弃旧响应。
  async function readPage(key, url) {
    requests[key]?.abort();
    const request = requests[key] = new AbortController();
    const data = await api(url, {signal:request.signal}).catch(error => ({error:error.message}));
    if (request.signal.aborted) return;
    pages[key] = data;
    render();
  }

  function refreshSkills() {
    pages.installed = pages.history = null;
    render();
    return Promise.all([readPage('installed','/api/capabilities?kind=skill'), readPage('history','/api/installations')]);
  }

  // 完整目录可能启动预先配置的 MCP。仅在工具页读取，响应中的技能不覆盖本机技能页。
  function refreshTools() {
    pages.tools = null;
    render();
    return readPage('tools','/api/capabilities');
  }

  async function save(send, message, installButton) {
    if (saving) return;
    saving = true;
    const original = installButton?.innerHTML;
    if (installButton) installButton.textContent = '安装中…';
    const form = dialog.querySelector('form'), errorBox = dialog.querySelector('[role=alert]');
    notice.textContent = '正在处理…';
    const submit = form?.querySelector('[type=submit]'), label = submit?.textContent;
    if (submit) {
      errorBox.textContent = '';
      submit.textContent = '正在导入…';
    } else if (dialog.open) errorBox.textContent = '正在处理…';
    if (form) form.inert = true;
    for (const button of buttons()) button.disabled = true;
    try {
      await send();
      if (signal.aborted) return;
      if (dialog.open && errorBox?.isConnected) await collapse();
      if (form?.id === 'skill-import' && tab === 'installed') change('');
      await refreshSkills();
      if (!signal.aborted) { notice.textContent = ''; toast(message); }
    } catch (error) {
      if (signal.aborted) return;
      notice.textContent = '';
      if (dialog.open && errorBox?.isConnected) errorBox.textContent = error.message;
      else {
        notice.textContent = error.message;
        notice.scrollIntoView({block:'nearest'});
      }
    } finally {
      if (installButton?.isConnected) installButton.innerHTML = original;
      if (submit) submit.textContent = label;
      if (form) form.inert = false;
      if (!signal.aborted) {
        saving = false;
        for (const button of buttons()) button.disabled = false;
      }
    }
  }

  page.onclick = event => {
    // 卡片空白、图标和正文都走标题的详情操作，独立的安装和开关按钮优先。
    const target = event.target.closest('button') || event.target.closest('.tile')?.querySelector('h3 button');
    if (!target) return;
    const {tab:key, category:cat, do:action} = target.dataset;
    if (key) { if (dialog.open) collapse(); return navigate(key); }
    if (cat !== undefined) {
      category = cat;
      render();
      find('.cats [aria-pressed=true]').scrollIntoView({block:'nearest', inline:'nearest'});
      return;
    }
    const index = target.closest('[data-index]')?.dataset.index;
    // 详情页操作使用当前弹窗对应的条目，避免列表重排后选错对象。
    const item = dialog.contains(target) ? detailItem : shown[index];
    switch (action) {
      case 'exit': return leave();
      case 'detail': return detail(item, target.closest('.tile'));
      case 'dismiss': return collapse();
      case 'record': return showRecord(dialog.contains(target) ? detailItem.record : records()[index]);
      case 'import': return importer();
      case 'refresh': return tab === 'tools' ? refreshTools() : refreshSkills();
      case 'term': change(target.textContent); return find('.finder input').focus();
      case 'clear': change(''); return find('.finder input').focus();
      case 'offline': return change(query);
      case 'online': return online(Boolean(remote));
      case 'compose':
        exit();
        if (item) skillPicker.add(item,slash);
        else skillPicker.open();
        return;
      case 'install': return save(() => post('/api/install', {source:item.source,id:item.id}), '已安装「'+item.name+'」。',target);
      case 'restore': return save(() => post('/api/install', {restore:item.id}), '已恢复「'+item.name+'」。');
      case 'remove':
      case 'toggle': {
        const remove = action === 'remove';
        const resource = {mcp:'managed-mcp',environment:'managed-environments',skill:'skills'}[item.kind];
        const path = '/api/' + resource + '/' + encodeURIComponent(item.name);
        const options = remove ? {method:'DELETE'} : {method:'PATCH', body:JSON.stringify({enabled:!item.enabled})};
        const result = remove ? '已移除登记。' : item.enabled ? '已停用。' : '已启用。';
        return save(() => api(path,options), '「'+item.name+'」'+result);
      }
    }
  };
  // 等背景恢复清晰后再移除模态层。减少动态效果时没有需要等待的过渡。
  let closing;
  function collapse() {
    if (closing) return closing;
    dialog.classList.remove('lit');
    closing = Promise.allSettled(dialog.getAnimations().map(animation => animation.finished)).then(() => {
      dialog.close();
      clearDrop();
      previewDrop = null;
      dialog.replaceChildren();
      closing = null;
    });
    return closing;
  }
  dialog.oncancel = event => { event.preventDefault(); collapse(); };
  dialog.onclick = event => { if (event.target === dialog) collapse(); };
  page.onpointerdown = event => { if (event.target.closest('[data-do="term"]')) event.preventDefault(); };
  page.onkeydown = event => {
    if (event.isComposing || event.keyCode === 229) { event.stopPropagation(); return; }
    if (event.key === 'Escape') {
      event.stopPropagation();
      if (dialog.open) return;
      event.preventDefault();
      if (!preview.hidden) hidePreview();
      else if (query) change('');
      else leave();
    }
    if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === 'k' && !dialog.open && find('.finder')) {
      event.preventDefault();
      find('.finder input').focus();
      find('.finder input').select();
    }
  };
  document.querySelector('.app-rail').addEventListener('click', exit, {capture:true,signal});
  heading();
  find('h1').focus({preventScroll:true});
  refreshSkills();
}
