'use strict';

// 目录只显示服务端给出的范围。尤其在群聊里，成员的配置清单不能代替这次聊天能实际使用的工具。
function capabilityRow(item, expanded) {
  const skill = item.kind === 'skill';
  const people = item.members?.map(id => member(id)?.name || id);
  const unavailable = item.issue || !item.enabled || people?.length === 0;
  const status = item.issue ? '有异常' : item.installable ? '可安装' : !item.enabled ? (skill ? '已停用' : '不可用') :
    people?.length === 0 ? '暂不可用' : skill ? '已启用' : people ? `${people.length} 位朋友` : '';
  let actions = '';
  if (item.installable && !item.issue) {
    actions = `<div class="capability-actions"><button type="button" class="secondary" data-change="install" data-source="${escapeHTML(item.source)}">安装</button></div>`;
  } else if (skill && !item.installable) {
    actions = `<div class="capability-actions">
    ${item.managed ? '<button type="button" class="quiet" data-change="remove">移除登记</button>' : ''}
    <button type="button" class="secondary" data-change="${item.enabled ? 'disable' : 'enable'}">${item.enabled ? '停用' : '启用'}</button></div>`;
  }
  return `<details class="capability-row" data-id="${escapeHTML(item.id)}" data-name="${escapeHTML(item.name)}" ${expanded ? 'open' : ''}>
    <summary><strong>${escapeHTML(item.title || (skill ? '/' : '') + item.name)}</strong><small class="${unavailable ? 'inactive' : ''}">${status}</small>${icon('chevron-down')}
      <span>${escapeHTML(item.description)}</span></summary>
    ${item.issue ? `<p class="form-error">${escapeHTML(item.issue)}</p>` : ''}
    <dl>
      ${item.title ? `<dt>工具名</dt><dd>${escapeHTML(item.name)}</dd>` : ''}
      <dt>来源</dt><dd>${escapeHTML(item.source)}</dd>
      ${item.dependencies?.length ? `<dt>依赖</dt><dd>${escapeHTML(item.dependencies.join('、'))}</dd>` : ''}
      ${people ? `<dt>可用成员</dt><dd>${escapeHTML(people.join('、') || '当前没有可用的朋友')}</dd>` : ''}
    </dl>${actions}</details>`;
}

function openCapabilities() {
  const room = roomData?.conversation;
  showWorkspace('工具与技能', '', `<div class="capabilities">
    <div class="capability-toolbar">
      <button class="quiet" type="button" data-action="account">${icon('arrow-left')}返回个人中心</button>
      <button class="secondary" type="button" data-import aria-expanded="false" aria-controls="skill-import">${icon('plus')}导入技能</button>
    </div>
    <form id="skill-import" hidden>
      <label class="field"><span>本机技能目录或 SKILL.md 文件的路径</span>
        <input name="path" autocomplete="off" spellcheck="false" required></label>
      <div class="capability-actions"><span class="empty-note">成员能读取此目录及子目录中的文件。移除登记会保留原文件。</span><button type="submit" class="primary">导入</button></div>
    </form>
    <label class="picker-search">${icon('search')}<input type="search" placeholder="搜索名称、用途或依赖" aria-label="搜索工具与技能" autocomplete="off"></label>
    ${room ? `<label class="capability-scope"><input type="checkbox">查看「${escapeHTML(room.name)}」中的可用情况</label>` : ''}
    <div data-notice role="status"></div>
    <div data-list>正在读取…</div>
  </div>`, 'capabilities');
  const view = $('workspace-content').querySelector('.capabilities');
  const form = $('skill-import'), importer = view.querySelector('[data-import]');
  const query = view.querySelector('[type="search"]'), scope = view.querySelector('[type="checkbox"]');
  const list = view.querySelector('[data-list]'), notice = view.querySelector('[data-notice]');

  function filter() {
    const term = query.value.trim().toLocaleLowerCase();
    let any = false;
    for (const section of list.querySelectorAll('section')) {
      let count = 0;
      for (const row of section.querySelectorAll('details')) {
        row.hidden = !row.textContent.toLocaleLowerCase().includes(term);
        if (!row.hidden) count++;
      }
      section.querySelector('small').textContent = count;
      section.hidden = Boolean(term) && !count;
      if (count) any = true;
    }
    const empty = list.querySelector('[data-empty]');
    if (empty) empty.hidden = !term || any;
  }

  function busy(value) {
    form.querySelector('button').disabled = value;
    importer.disabled = value;
    if (scope) scope.disabled = value;
    list.inert = value;
  }

  // 写入后回读实际目录，保留筛选、已展开项和键盘位置。读取失败时不沿用旧的启用状态。
  async function load(message = '', focusID = '') {
    const expanded = new Set([...list.querySelectorAll('details[open]')].map(row => row.dataset.id));
    busy(true);
    notice.textContent = message;
    try {
      const suffix = scope?.checked ? '?conversation_id=' + encodeURIComponent(room.id) : '';
      const {items, issues} = await api('/api/capabilities' + suffix);
      if (!view.isConnected) return;
      const section = (kind, title, empty) => {
        const rows = (items || []).filter(item => item.kind === kind);
        return `<section><h2>${title}<small></small></h2>
          ${kind === 'skill' && rows.length ? '<p class="empty-note">聊天时输入 / 选择技能，可在一条消息里指定多个。</p>' : ''}
          ${rows.map(item => capabilityRow(item, expanded.has(item.id))).join('') || `<p class="empty-note">${empty}</p>`}</section>`;
      };
      list.innerHTML = (issues || []).map(text => `<p class="form-error">${escapeHTML(text)}</p>`).join('') +
        section('skill', '技能', '还没有技能。可从本机导入带有 SKILL.md 的目录。') +
        section('tool', '工具', '当前没有工具。') +
        '<p class="empty-note" data-empty hidden>没找到匹配的工具或技能。</p>';
      filter();
    } catch (error) {
      list.innerHTML = `<p class="form-error" role="alert">${escapeHTML(error.message)}</p><button class="secondary" type="button" data-retry>重新读取</button>`;
    } finally {
      busy(false);
      if (focusID && view.isConnected) {
        const row = list.querySelector(`[data-id="${CSS.escape(focusID)}"]`);
        (row && !row.hidden ? row.querySelector('summary') : query).focus({preventScroll:true});
      }
    }
  }

  importer.onclick = () => {
    form.hidden = !form.hidden;
    importer.setAttribute('aria-expanded', String(!form.hidden));
    if (!form.hidden) form.elements.path.focus();
  };
  query.oninput = filter;
  if (scope) scope.onchange = () => load();

  // 管理操作都由用户发起；发现的目录可停用，只有用户导入的技能显示移除登记。
  async function save(request, message, id = '') {
    busy(true);
    notice.textContent = '正在保存…';
    try {
      await request();
      if (!view.isConnected) return;
      if (!id) {
        form.reset();
        form.hidden = true;
        importer.setAttribute('aria-expanded', 'false');
        query.value = '';
        query.focus();
      }
      await load(message, id);
    } catch (error) {
      notice.textContent = error.message;
      notice.scrollIntoView({block:'nearest'});
      busy(false);
    }
  }
  form.onsubmit = event => {
    event.preventDefault();
    const path = form.elements.path.value;
    save(() => post('/api/skills', {path}), '技能已导入。');
  };
  list.onclick = event => {
    if (event.target.closest('[data-retry]')) return load();
    const button = event.target.closest('[data-change]');
    if (!button) return;
    const {name, id} = button.closest('details').dataset;
    if (button.dataset.change === 'install') {
      return save(() => post('/api/skills', {path:button.dataset.source}), `已安装「${name}」。`, id);
    }
    const remove = button.dataset.change === 'remove', enabled = button.dataset.change === 'enable';
    const options = remove ? {method:'DELETE'} : {method:'PATCH', body:JSON.stringify({enabled})};
    const result = remove ? '已移除登记，原文件保留。' : enabled ? '已启用。' : '已停用。';
    save(() => api('/api/skills/' + encodeURIComponent(name), options), `「${name}」${result}`, id);
  };
  load();
}
