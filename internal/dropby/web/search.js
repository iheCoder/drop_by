'use strict';

(() => {
  const dialog = $('global-search'), launcher = $('chat-search'), input = $('search-query');
  const list = $('search-results'), preview = $('search-preview'), status = $('search-status');
  const open = $('search-open'), back = $('search-back'), filters = dialog.querySelectorAll('[data-type]');
  const narrow = matchMedia('(max-width: 700px)');
  const esc = escapeHTML;
  const roomFor = hit => state.conversations.find(c => c.id === hit.room);
  const person = id => id === 'user' ? state.profile : member(id);
  const byline = id => id === 'system' ? '系统消息' : authorName(id);
  const kindLabel = kind => cardKinds[kind] || ({html:'网页',markdown:'文稿'})[kind] || '产物';
  let results = [], active = -1, filter = '';
  let pending, detailRequest, timer, returning = false, savedTop = 0;
  launcher.querySelector('kbd').textContent = /Mac|iPhone|iPad/.test(navigator.platform) ? '⌘ K' : 'Ctrl K';

  // 列表显示命中处的一小段原话。汉字、拼音和近音都标原文，隐藏在
  // 选项、接龙行或旧版深处的词也能从结果行中一眼辨认。
  function matchedLine(hit) {
    const target = hit.targets?.find(t => t.field !== 'title') || hit.targets?.[0];
    if (target?.field === 'member') return esc(hit.title);
    if (!target) return esc(hit.title || hit.excerpt || '查看消息');
    const before = Array.from(target.before);
    const start = before.length > 6 ? '…' : '';
    let line = start + esc(before.slice(-6).join('')) + `<mark>${esc(target.text)}</mark>`;
    // 同一个摘要中能看见的后续关键词一起标注。字段位置按去除空白后的
    // UTF-16 长度计，与原文定位一致，避免重复词误标到另一处。
    let rest = target.after;
    let offset = target.offset + target.text.replace(/\s/g,'').length;
    for (const next of hit.targets) {
      if (next.field !== target.field || next.key !== target.key || next.offset < offset) continue;
      const at = rest.indexOf(next.text);
      if (at < 0 || offset + rest.slice(0,at).replace(/\s/g,'').length !== next.offset) continue;
      line += esc(rest.slice(0,at)) + `<mark>${esc(next.text)}</mark>`;
      rest = rest.slice(at + next.text.length);
      offset = next.offset + next.text.replace(/\s/g,'').length;
    }
    return line + esc(rest);
  }

  function row(hit, i) {
    const room = roomFor(hit);
    let portrait, subtitle;
    switch (hit.type) {
      case 'chat':
        portrait = room?.kind === 'group' ? groupAvatar(room) : avatar(member(room?.member_ids[0]));
        subtitle = room?.kind === 'group' ? `群聊 · ${room.member_ids.length} 位朋友` : '私聊';
        const participant = hit.targets?.find(t => t.field === 'member');
        if (participant) subtitle = '群聊 · ' + byline(participant.key);
        break;
      case 'friend':
        portrait = avatar(member(hit.id));
        subtitle = '朋友 · ' + (hit.targets?.some(t => t.field === 'profile') ? hit.title : memberIntroduction(member(hit.id)));
        break;
      case 'product':
        portrait = `<span class="search-symbol">${hit.version ? icon(hit.kind === 'html' ? 'external-link' : 'notebook') : cardGlyph(hit.kind)}</span>`;
        const version = hit.version ? ` · 第 ${hit.version} 版` : '';
        subtitle = kindLabel(hit.kind) + version + ' · ' + (hit.targets?.some(t => t.field !== 'title') ? hit.title : room?.name || byline(hit.author));
        break;
      default:
        portrait = hit.author === 'system' ? `<span class="search-symbol">${icon('bell')}</span>` : avatar(person(hit.author));
        subtitle = [byline(hit.author), room?.name].filter(Boolean).join(' · ');
    }
    return `<div role="option" id="search-row-${i}" data-index="${i}" aria-selected="false">
      ${portrait}<div class="search-copy"><strong>${matchedLine(hit)}</strong><small>${esc(subtitle)}</small></div></div>`;
  }

  // 预览只读可见内容。无需挂载聊天中的投票表单、媒体播放器或网页脚本，
  // 也不调用打开聊天、打开阅读器等会改变已读状态的函数。
  function cardPreview(m, hit) {
    const card = m.card;
    if (!card) return '';
    const entries = card.entries || [];
    const options = (card.options || []).map((text,i) => {
      const count = entries.filter(e => e.option === i).length;
      const votes = entries.length ? `<small>${count} 票</small>` : '';
      return `<li><span data-part="option">${esc(text)}</span>${votes}</li>`;
    }).join('');
    const lines = entries.filter(e => e.text).map(e => `<li><small>${esc(byline(e.actor_id))}</small><span data-part="entry" data-key="${esc(e.actor_id)}">${esc(e.text)}</span></li>`).join('');
    // 仅仅看相邻消息或浏览题面，不能顺带揭开一张还没打开的卡。
    const revealed = card.kind !== 'reveal' || openReveals.has(m.id) || hit?.targets?.some(t => t.field === 'reveal');
    const answer = revealed && card.reveal ? `<div data-part="reveal">${richText(card.reveal)}</div>` : '';
    return `<div class="search-card"><small>${kindLabel(card.kind)}</small><ul>${options}${lines}</ul>${answer}</div>`;
  }

  function messagePreview(m, current) {
    const quote = m.artifact_quote;
    const question = m.question;
    const author = m.author_id;
    const images = (m.images || []).map(file => `<img data-part="attachment" data-key="${esc(file.name)}" class="search-photo" src="${esc(file.url)}" alt="${esc(file.name)}" width="${file.width}" height="${file.height}">`).join('');
    const files = (m.media || []).map(file => `<small data-part="attachment" data-key="${esc(file.name)}">${esc(file.name)}</small>`).join('');
    const choices = m.question_status === 'open' ? (question?.options || []).map(o => `<p data-part="choice">${esc(o)}</p>`).join('') : '';
    const body = author === 'system' ? esc(m.body) : richText(m.body);
    return `<article class="search-message" ${current ? 'data-current' : ''}>
      ${author === 'system' ? icon('bell') : avatar(person(author),true)}
      <div><header>${esc(byline(author))}<time>${timeLabel(m.created_at)}</time></header>
      ${quote ? `<blockquote data-part="quote">${esc(quote.title)} ${esc(quote.text)}</blockquote>` : ''}
      <div data-part="${m.card ? 'title' : 'body'}">${body}</div>
      ${question && question.text !== m.body ? `<p data-part="question">${esc(question.text)}</p>` : ''}
      ${choices}${images}${files}${cardPreview(m,current)}
      </div></article>`;
  }

  function previewHeading(title) {
    return `<div class="search-heading">${esc(title)}</div>`;
  }

  async function previewHTML(hit, signal) {
    if (hit.type === 'friend') {
      const m = member(hit.id);
      return `<article class="search-article">${avatar(m)}<h2 data-part="title">${esc(hit.title)}</h2><p data-part="profile">${esc(m?.profile)}</p></article>`;
    }
    if (hit.version) {
      const versions = await readVersions(hit.room,hit.id,signal);
      const work = versions.find(a => a.version === hit.version);
      if (!work) throw new Error('暂时无法读取这个版本。');
      const template = artifactMarkup(work);
      if (work.format === 'html') template.content.querySelectorAll('title,head,button,form').forEach(el => el.remove());
      const body = renderProse(template.innerHTML,['div','section','article','main','figcaption']);
      return `<article class="search-article"><small>${esc(byline(hit.author))} · ${kindLabel(hit.kind)} · 第 ${work.version} 版</small>
        <h2 data-part="title">${esc(work.title)}</h2><div data-part="body">${body}</div></article>`;
    }
    const chat = hit.type === 'chat';
    const path = `/api/conversations/${hit.room}/messages` + (chat ? '' : '?around=' + encodeURIComponent(hit.id));
    let {messages} = await api(path,{signal});
    const call = !chat && messages.find(m=>m.voice_time?.target===hit.id);
    if (call) {
      const detail = await api(`/api/conversations/${hit.room}/voice/${call.voice_call}?index&message=${encodeURIComponent(hit.id)}`,{signal});
      messages = detail.turns.map(t=>({...t,created_at:new Date(Date.parse(call.voice_time.started)+t.start_ms).toISOString()}));
    }
    const index = chat ? messages.length - 1 : messages.findIndex(m => m.id === hit.id);
    const focus = messages[index];
    const date = focus ? '　' + chatDateLabel(new Date(focus.created_at),new Date()) : '';
    const room = roomFor(hit);
    const title = previewHeading((room?.name || '') + date);
    const roster = chat && room?.kind === 'group' ? `<p data-part="member">${esc(room.member_ids.map(authorName).join('、'))}</p>` : '';
    const nearby = messages.slice(Math.max(0,index - (chat ? 2 : 1)),index + 2);
    return title + roster + (nearby.map(m => messagePreview(m, !chat && m.id === hit.id ? hit : null)).join('') || '<p>还没有聊天记录。</p>');
  }

  // 按字段找回预览内的实际段落，标题和选项都命中时优先展示具体选项。
  function markPreview(hit) {
    CSS.highlights?.delete('search-preview');
    preview.scrollTop = 0;
    const current = preview.querySelector('[data-current]') || preview;
    const targets = [...(hit.targets || [])].sort((a,b) => (a.field === 'title') - (b.field === 'title'));
    let focused;
    for (const t of targets) {
      const parts = current.querySelectorAll(`[data-part="${t.field}"]`);
      let part = parts[0];
      if (t.field === 'option' || t.field === 'choice') part = parts[Number(t.key)];
      if (t.field === 'entry' || t.field === 'attachment') part = [...parts].find(p => p.dataset.key === t.key);
      if (t.field === 'url') part = searchLink(current,t.key);
      if (t.field === 'title' && hit.type === 'chat') part = preview.querySelector('.search-heading');
      if (!part) continue;
      const range = highlightSearchTargets(part,[t],!focused);
      if (!focused && !range && ['url','attachment'].includes(t.field)) {
        part.scrollIntoView({block:'center'});
        part.classList.add('search-focus');
        focused = true;
      }
      focused ||= range;
    }
    if (!focused && current !== preview) current.scrollIntoView({block:'nearest'});
  }

  async function showPreview() {
    detailRequest?.abort();
    const hit = results[active];
    if (!hit || (narrow.matches && back.hidden)) return;
    const request = detailRequest = new AbortController();
    open.hidden = false;
    open.querySelector('span').textContent = hit.type === 'friend' ? '查看朋友资料' : hit.type === 'chat' ? '打开聊天' : hit.version ? '打开原文' : '回到原消息';
    preview.textContent = '';
    CSS.highlights?.delete('search-preview');
    try {
      const html = await previewHTML(hit,request.signal);
      if (request.signal.aborted) return;
      preview.innerHTML = html;
      markPreview(hit);
    } catch (error) {
      if (!request.signal.aborted) preview.textContent = error.message;
    }
  }

  // 同一轮搜索的顺序固定，滚动和方向键都只追加这一批摘要的下一页。
  // 跨页按键可能先于浏览器的 scroll 事件到达，要先创建对应的选项。
  function appendRows() {
    const start = list.childElementCount;
    const batch = results.slice(start, start + 60);
    list.insertAdjacentHTML('beforeend', batch.map((hit,i) => row(hit,start+i)).join(''));
  }

  function select(index, scroll = true) {
    if (index >= list.childElementCount) appendRows();
    list.children[active]?.setAttribute('aria-selected','false');
    active = index;
    const el = list.children[index];
    if (!el) return;
    el.setAttribute('aria-selected','true');
    input.setAttribute('aria-activedescendant',el.id);
    if (scroll) el.scrollIntoView({block:'nearest'});
    void showPreview();
  }

  function showList() {
    dialog.classList.remove('show-detail');
    if (!back.hidden) list.scrollTop = savedTop;
    back.hidden = true;
  }

  function clearResults() {
    list.inert = preview.inert = open.disabled = false;
    results = [];
    active = -1;
    input.removeAttribute('aria-activedescendant');
    list.replaceChildren();
    preview.replaceChildren();
    open.hidden = true;
    status.textContent = '';
    CSS.highlights?.delete('search-preview');
  }

  // 每次输入或换类型都取消旧查询与旧预览，慢响应不能覆盖后来选中的结果。
  async function load() {
    clearTimeout(timer);
    const request = pending = new AbortController();
    const params = new URLSearchParams({q:input.value.trim(),type:filter});
    list.setAttribute('aria-busy','true');
    try {
      const page = await api('/api/search?' + params,{signal:request.signal});
      if (request.signal.aborted) return;
      clearResults();
      results = page.results;
      const total = results.length;
      status.textContent = total ? `找到 ${total} 条结果` : input.value.trim() ? '没有找到，试试换个词或输入拼音。' : '还没有相关内容。';
      status.classList.toggle('sr-only',!!total);
      if (total) select(0);
      return true;
    } catch (error) {
      if (request.signal.aborted) return;
      clearResults();
      status.classList.remove('sr-only');
      status.textContent = error.message;
    } finally {
      if (pending === request) {
        pending = null;
        list.removeAttribute('aria-busy');
      }
    }
  }

  function update(delay = 0) {
    clearTimeout(timer);
    pending?.abort();
    detailRequest?.abort();
    showList();
    // 输入期间保留上一帧，防止结果栏随每次按键闪空。旧结果此时不可操作，
    // 包括快速按下回车的情况也要先取到本轮的新结果。
    list.inert = preview.inert = open.disabled = true;
    if (delay) timer = setTimeout(load,delay);
    else void load();
  }

  function setFilter(type) {
    filter = type;
    filters.forEach(b => b.setAttribute('aria-pressed',String(b.dataset.type === filter)));
    update();
    input.focus();
  }

  function show() {
    if (dialog.open) { input.focus(); input.select(); return; }
    closeTransient();
    dialog.showModal();
    showList();
    // 从命中处再次唤起，保留关键词、范围及列表位置。普通关闭后下一次从全部开始。
    if (returning) {
      list.scrollTop = savedTop;
      void showPreview();
    } else {
      input.value = '';
      setFilter('');
    }
    returning = false;
    input.focus();
    input.select();
  }

  function dismiss(keep = false) {
    returning = keep;
    // 手机预览时列表已经隐藏，读取 scrollTop 会丢掉进预览前的位置。
    if (back.hidden) savedTop = list.scrollTop;
    clearTimeout(timer);
    pending?.abort();
    detailRequest?.abort();
    CSS.highlights?.delete('search-preview');
    dialog.close();
    if (!keep) clearResults();
  }

  async function visit() {
    // 快速输入后直接回车也按新词搜索，不会打开上一轮的首项。
    if (list.inert || !results.length) {
      pending?.abort();
      if (!await load()) return;
    }
    const hit = results[active];
    if (!hit || !dialog.open) return;
    dismiss(true);
    try { await openSearchHit(hit,launcher); }
    catch (error) { toast(error.message); }
  }

  launcher.onclick = show;
  $('search-close').onclick = () => dismiss();
  back.onclick = () => { showList(); input.focus(); };
  dialog.addEventListener('cancel',e => { e.preventDefault(); dismiss(); });
  dialog.addEventListener('click',e => {
    if (e.target !== dialog) return;
    const box = dialog.getBoundingClientRect();
    if (e.clientX < box.left || e.clientX > box.right || e.clientY < box.top || e.clientY > box.bottom) dismiss();
  });
  filters.forEach(b => b.onclick = () => setFilter(b.dataset.type));
  input.addEventListener('input',e => { if (!e.isComposing) update(130); });
  input.addEventListener('compositionend',() => update(130));
  list.addEventListener('scroll',() => {
    if (!list.inert && list.childElementCount < results.length && list.scrollHeight-list.scrollTop-list.clientHeight < 160) appendRows();
  },{passive:true});
  list.onclick = e => {
    const el = e.target.closest('[data-index]');
    if (!el) return;
    if (narrow.matches) {
      savedTop = list.scrollTop;
      dialog.classList.add('show-detail');
      back.hidden = false;
      input.blur();
    } else input.focus();
    select(Number(el.dataset.index),false);
  };
  list.ondblclick = e => { if (e.target.closest('[data-index]')) void visit(); };
  open.onclick = visit;
  narrow.addEventListener('change',() => {
    if (!dialog.open) return;
    showList();
    void showPreview();
  });

  // 原生对话框管理焦点。捕获 Escape 避免同一次按键又收起底下的阅读器；
  // 中文输入法确认候选词的回车、方向键都留给输入法。
  document.addEventListener('keydown',e => {
    if (e.isComposing || e.keyCode === 229) {
      if (dialog.open) e.stopPropagation();
      return;
    }
    if ((e.metaKey || e.ctrlKey) && !e.altKey && !e.shiftKey && e.key.toLowerCase() === 'k') {
      if (!dialog.open && document.querySelector('dialog[open]')) return;
      e.preventDefault();
      e.stopPropagation();
      show();
    }
    if (!dialog.open) return;
    if (e.key === 'Escape') {
      e.stopPropagation();
      e.preventDefault();
      if (!back.hidden) back.click();
      else dismiss();
    } else if (e.target === input) {
      if (e.key === 'Enter') { e.preventDefault(); void visit(); }
      if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
        e.preventDefault();
        if (!list.inert && results.length) select(Math.min(results.length - 1,Math.max(0,active + (e.key === 'ArrowDown' ? 1 : -1))));
      }
    }
  },true);
})();
