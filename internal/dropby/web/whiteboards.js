'use strict';

// 群内与个人中心共用同一个目录。每个页面只操作自己的节点，迟到的请求不能覆盖新页面。
(() => {
  const phases = {planning:'筹备中', in_progress:'进行中', paused:'暂停中', completed:'已完结'};
  const esc = escapeHTML;
  const request = args => post('/api/whiteboards', args);
  const options = selected => Object.entries(phases).map(([value,label]) =>
    `<option value="${value}" ${value===selected?'selected':''}>${label}</option>`).join('');
  const phase = b => `<span class="board-phase ${b.phase}">${phases[b.phase]}</span>`;
  const people = b => (b.participants || []).map(id=>esc(authorName(id))).join('、');
  const byline = b => `${esc(authorName(b.editor_id))} · ${memoryDate(b.updated_at)}`;
  const roomName = id => esc(state.conversations.find(c=>c.id===id)?.name);
  const read = (id,version) => request({action:'read',id,version,history:!version});
  let refresh;

  function openBoards(room = '') {
    const personal = !room;
    const title = personal ? '我的白板' : '群白板';
    const shell = '<section class="boards"><div class="board-main"></div><div role="alert" class="board-error"></div></section>';
    if (personal) showWorkspace(title, '', shell, 'boards');
    else showPanel(title, '', shell, 'boards');
    const root = $(personal?'workspace-content':'panel-content').querySelector('.boards');
    const main = root.querySelector('.board-main');
    const error = root.querySelector('.board-error');
    const find = selector => main.querySelector(selector);
    const filters = {phase:'', relation:personal?'mine':'', query:''};
    let revision = 0;
    function render(html, back, label) {
      revision++;
      error.textContent = '';
      main.innerHTML = (back ? `<button class="board-back" type="button">${icon('arrow-left')}${label}</button>` : '') + html;
      if (back) find('.board-back').onclick = back;
      root.parentElement.scrollTop = 0;
    }
    async function run(fn,button) {
      const page = revision;
      if (button) button.disabled = true;
      try { await fn(); }
      catch (e) { if (page === revision) error.textContent = e.message; }
      finally { if (button) button.disabled = button.type === "submit" && !!find(".board-conflict:not(:empty)"); }
    }
    function directory() {
      render(`<div class="board-tools"><label>${icon('search')}<input type="search" aria-label="搜索白板" placeholder="搜索标题、状态或正文" value="${esc(filters.query)}"></label>
        ${personal?'':'<button class="primary" data-new>新建</button>'}</div>
        <div class="board-filter"><select aria-label="按阶段筛选"><option value="">全部阶段</option>${options(filters.phase)}</select>
        <select aria-label="按关系筛选"><option value="">${personal?'所有群白板':'全部白板'}</option>
        ${personal?'<option value="mine">与我有关</option>':''}<option value="participating">我参与的</option><option value="following">我关注的</option></select></div>
        <div class="board-list" aria-live="polite">正在读取…</div>`, personal?account:null, '个人中心');
      const list = find('.board-list');
      const [stage, relation] = main.querySelectorAll('select');
      relation.value = filters.relation;
      let queryID = 0;
      function load() {
        const current = ++queryID;
        filters.phase = stage.value;
        filters.relation = relation.value;
        filters.query = find('input').value;
        const args = {action:'list', conversation_id:room, query:filters.query};
        if (filters.phase) args.phase = filters.phase;
        if (filters.relation && filters.relation !== 'mine') args[filters.relation] = true;
        run(async () => {
          let items = await request(args);
          if (current !== queryID || !list.isConnected) return;
          if (filters.relation === 'mine') items = items.filter(b=>b.participating || b.following);
          list.innerHTML = items.map(b=>`<button class="board-row" data-id="${esc(b.id)}">
            <span class="board-heading"><strong>${esc(b.title)}</strong>${phase(b)}</span>
            ${b.status?`<span class="board-status">${esc(b.status)}</span>`:''}
            <small>${personal?roomName(b.conversation_id)+' · ':''}${people(b)?people(b)+' 参与 · ':''}${b.following?'已关注 · ':''}${memoryDate(b.updated_at)}</small></button>`).join('') ||
            `<p class="empty-note">${filters.phase||filters.query||filters.relation?'没有符合条件的白板。':'还没有白板。新建一块，和大家一起商量分工与进展。'}</p>`;
        });
      }
      if (!personal) find('[data-new]').onclick = () => edit();
      list.onclick = event => {
        const row = event.target.closest('[data-id]');
        if (row) detail(row.dataset.id);
      };
      stage.onchange = relation.onchange = find('input').oninput = load;
      refresh = changed => { if (list.isConnected && (!room || !changed || changed===room)) load(); };
      load();
    }

    function body(b) {
      return `<div class="board-heading"><h2>${esc(b.title)}</h2>${phase(b)}</div>
        ${b.status?`<p class="board-current">${esc(b.status)}</p>`:''}
        <article>${richText(b.content)}</article>`;
    }
    function detail(id) {
      render('<div class="board-sheet">正在读取…</div>', directory, title);
      const sheet = find('.board-sheet');
      let serial = 0;
      async function load() {
        const current = ++serial;
        const b = await read(id);
        if (!sheet.isConnected || current!==serial) return;
        const historyOpen = !!sheet.querySelector('details[open]');
        sheet.innerHTML = `${personal?`<small>${roomName(b.conversation_id)}</small>`:''}
          ${body(b)}
          ${people(b)?`<p class="board-people">参与者　${people(b)}</p>`:''}
          <div class="board-actions">
          <button data-edit class="primary">编辑</button>
          <button data-key="participating" class="secondary" aria-pressed="${!!b.participating}">${b.participating?'退出参与':'参与'}</button>
          <button data-key="following" class="secondary" aria-pressed="${!!b.following}">${b.following?'取消关注':'关注'}</button>
          ${['completed','paused'].includes(b.phase)?'<button class="secondary" data-reopen>重新开启</button>':''}</div>
          <small>参与者对群内可见，关注仅自己可见。</small>
          <details class="board-history" ${historyOpen?"open":""}><summary>修改历史 · ${b.version} 版</summary>
          ${b.history.map(v=>`<button data-version="${v.version}"><strong>第 ${v.version} 版</strong>${byline(v)}${icon('chevron-right')}</button>`).join('')}</details>
          <small>最近修改　${byline(b)}</small>`;
        sheet.onclick = event => {
          const button = event.target.closest('button');
          if (!button) return;
          const {key,version} = button.dataset;
          if (version) return history(id, Number(version));
          if (button.hasAttribute('data-edit')) return edit(b);
          const change = key ? {action:key==='following'?'follow':'participate',[key]:!b[key]}
            : {action:'edit',version:b.version,phase:'in_progress'};
          run(async()=>{ await request({id,...change}); if (sheet.isConnected) await load(); },button);
        };
        refresh = changed => {
          if (sheet.isConnected && (!changed || changed===b.conversation_id)) run(load);
        };
      }
      run(load);
    }

    // 历史展示当时的内容和实际变化，不把今天的参与者当成当时的分工。
    function history(id,version) {
      render('<div class="board-sheet">正在读取…</div>', ()=>detail(id), '当前白板');
      const sheet = find('.board-sheet');
      run(async()=>{
        const [b,prev] = await Promise.all([read(id,version),version>1?read(id,version-1):null]);
        const values = x => [x.title,phases[x.phase],x.status,x.content || ''].join('\n');
        const diff = prev && Diff.diffLines(values(prev),values(b)).map(part=>
          `<span class="${part.added?'added':part.removed?'removed':''}">${esc(part.value)}</span>`).join('');
        sheet.innerHTML = `<small>第 ${version} 版 · ${byline(b)}</small>${body(b)}
          ${prev?`<details open class="board-history"><summary>与第 ${version-1} 版的差异</summary><div class="board-diff">${diff}</div></details>`:''}`;
      });
    }

    function edit(b) {
      const back = b ? ()=>detail(b.id) : directory;
      render(`<form class="board-form">
        <label class="field"><span>标题</span><input name="title" required value="${esc(b?.title)}"></label>
        <label class="field"><span>阶段</span><select name="phase">${options(b?.phase)}</select></label>
        <label class="field"><span>当前状态</span><textarea rows="2" name="status" placeholder="现在到了哪一步？"></textarea></label>
        <label class="field"><span>白板正文 · Markdown</span><textarea rows="10" name="content" placeholder="共同维护分工、约定和接下来需要配合的事"></textarea></label>
        ${b?'':'<label><input type="checkbox" name="participating"> 我参与这件事</label>'}
        <div class="board-conflict"></div>
        <div class="board-actions"><button type="submit" class="primary">${b?'保存修改':'创建白板'}</button>
        <button type="button" class="secondary">取消</button></div></form>`, back, b?'当前白板':title);
      const form = find('form');
      const submit = find('[type=submit]');
      // 使用 DOM 赋值，保留 Markdown 开头的换行和状态中的原始字符。
      form.elements.content.value = b?.content || '';
      form.elements.status.value = b?.status || '';
      const conflict = find('.board-conflict');
      find('.secondary').onclick = back;
      // 编辑过程中收到其他修改时保留输入，给出原文供核对。只提交本人改动过的字段。
      async function compare() {
        const latest = await read(b.id);
        if (!form.isConnected || latest.version<=b.version) return;
        conflict.innerHTML = `<p>${esc(authorName(latest.editor_id))} 刚更新了白板。草稿已保留，请核对第 ${latest.version} 版。</p>
          ${body(latest)}<button class="secondary" type="button">已核对，继续编辑</button>`;
        submit.disabled = true;
        conflict.querySelector('button').onclick = () => {
          for (const field of ['title','phase','status','content']) {
            const input = form.elements[field];
            if (input.value === (b[field]||'')) input.value = latest[field] || '';
          }
          b = latest;
          conflict.replaceChildren();
          error.textContent = '';
          submit.disabled = false;
        };
      }
      refresh = changed => { if (b && form.isConnected && (!changed || changed===b.conversation_id)) run(compare); };
      form.onsubmit = event => {
        event.preventDefault();
        if (submit.disabled) return;
        const args = b ? {action:'edit',id:b.id,version:b.version} : {action:'create',conversation_id:room,participating:form.elements.participating.checked};
        for (const key of ['title','status','phase','content']) {
          if (!b || form.elements[key].value !== (b[key]||'')) args[key]=form.elements[key].value;
        }
        run(async()=>{
          try {
            const saved = await request(args);
            if (form.isConnected) detail(saved.id);
          } catch(e) {
            if (b) await compare();
            throw e;
          }
        },submit);
      };
    }
    directory();
  }
  $('show-boards').onclick = () => panelView==='boards' ? dismissPanel() : openBoards(selected);
  document.addEventListener('click',event=>{
    const action = event.target.closest('[data-action]')?.dataset.action;
    if (action==='boards') openBoards(selected);
    if (action==='my-boards') openBoards();
  });
  stream.addEventListener('whiteboards',event=>refresh?.(JSON.parse(event.data).conversation_id));
  stream.addEventListener('ready',()=>refresh?.());
})();
