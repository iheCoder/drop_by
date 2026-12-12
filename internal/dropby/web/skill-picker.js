'use strict';

// 选择只把 /名称 写入草稿。手打、粘贴、点选最终都发送原文，是否可用由服务端在收到消息时判定。
const skillPicker = (() => {
  const input = $('message-input'), list = $('skill-options');
  let current = null;

  function close() {
    current = null;
    list.hidden = true;
    input.removeAttribute('aria-activedescendant');
    input.removeAttribute('aria-controls');
  }

  function slashAtCaret() {
    const end = input.selectionStart, before = input.value.slice(0, end);
    if (end !== input.selectionEnd || /^[\/\\]/.test(input.value.slice(end))) return;
    const match = before.match(/(?:^|\s)\/([\p{L}\p{N}_.:-]*)$/u);
    if (!match) return;

    // 路径和链接中间的 / 不会匹配上面的空白边界。输入代码时也不抢走回车。
    let fence = '';
    for (const [, marker] of before.matchAll(/^[ \t]*(`{3,}|~{3,})/gm)) {
      if (!fence) fence = marker;
      else if (marker.startsWith(fence)) fence = '';
    }
    const line = before.slice(before.lastIndexOf('\n') + 1);
    if (fence || (line.match(/(?<!\\)`+/g) || []).length % 2) return;
    return {start:end - match[1].length - 1, end, query:match[1]};
  }

  function highlight(index) {
    const option = list.children[index];
    list.querySelector('[aria-selected="true"]')?.setAttribute('aria-selected', 'false');
    option.setAttribute('aria-selected', 'true');
    input.setAttribute('aria-activedescendant', option.id);
    current.index = index;
    option.scrollIntoView({block:'nearest'});
  }

  function render() {
    const query = current.query.toLocaleLowerCase();
    const rank = item => {
      const name = item.name.toLocaleLowerCase();
      if (name === query) return 0;
      if (name.startsWith(query)) return 1;
      if (name.includes(query)) return 2;
      if (item.aliases?.some(alias => alias.toLocaleLowerCase().includes(query))) return 3;
      if (item.description?.toLocaleLowerCase().includes(query)) return 4;
      return Infinity;
    };
    const matches = current.skills.map(item => ({item, rank:rank(item)}))
      .filter(hit => Number.isFinite(hit.rank)).sort((a,b) => a.rank-b.rank).map(hit => hit.item);
    list.innerHTML = matches.map((item,i) => `<button type="button" tabindex="-1" role="option" id="skill-choice-${i}" data-name="${escapeHTML(item.name)}">
      <strong>/${escapeHTML(item.name)}</strong><span>${escapeHTML(item.description)}</span></button>`).join('');
    if (!current.skills.length && !query) list.innerHTML = '<p class="empty-note">暂无可用技能，可在个人中心的「工具与技能」里导入。</p>';
    list.hidden = !list.childElementCount;
    current.index = -1;
    input.removeAttribute('aria-activedescendant');
    if (list.hidden) { input.removeAttribute('aria-controls'); return; }
    input.setAttribute('aria-controls', 'skill-options');
    sizeComposer();
    if (matches.length) highlight(0);
  }

  // 一次输入 / 后只取一次目录。换聊天、关闭候选或继续写正文后，晚到的结果不会重新弹出。
  async function update() {
    const token = slashAtCaret();
    if (!token) return close();
    if (current?.start === token.start) {
      Object.assign(current, token);
      if (current.skills) render();
      return;
    }
    close();
    current = token;
    current.index = -1;
    try {
      const {items} = await api('/api/capabilities?kind=skill');
      if (current !== token) return;
      current.skills = (items || []).filter(item => item.kind === 'skill' && item.enabled && !item.issue);
      render();
    } catch (error) {
      if (current !== token) return;
      close();
      toast(error.message);
    }
  }

  function choose(name) {
    if (!current || current.end !== input.selectionStart) return close();
    const {start, end} = current;
    const stop = input.value[end] === ' ' ? end + 1 : end;
    const text = '/' + name + ' ';
    if (input.value.length - (stop-start) + text.length > input.maxLength) return toast('消息太长，放不下这个技能名称。');
    input.setRangeText(text, start, stop, 'end');
    close();
    input.focus({preventScroll:true});
    sizeComposer();
    rememberDraft();
  }

  function keydown(event) {
    if (!current || event.isComposing || event.keyCode === 229) return;
    if (event.key === 'Escape') {
      close();
      event.preventDefault();
      event.stopPropagation();
      return true;
    }
    if (event.shiftKey || event.ctrlKey || event.metaKey || event.altKey || current.index < 0) return;
    const {index, query} = current;
    if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      const n = list.childElementCount;
      highlight((index + (event.key === 'ArrowDown' ? 1 : -1) + n) % n);
    } else if (event.key === 'Tab' || event.key === 'Enter') {
      const name = list.children[index].dataset.name;
      if (event.key === 'Enter' && name === query) return;
      choose(name);
    } else return;
    event.preventDefault();
    return true;
  }

  input.addEventListener('input', event => { if (!event.isComposing) update(); });
  input.addEventListener('compositionend', update);
  input.addEventListener('selectionchange', () => {
    if (current && (input.selectionStart !== current.end || input.selectionEnd !== current.end)) close();
  });
  list.onmousedown = event => event.preventDefault();
  list.onclick = event => {
    const option = event.target.closest('[data-name]');
    if (option) choose(option.dataset.name);
  };
  document.addEventListener('pointerdown', event => {
    if (event.target !== input && !list.contains(event.target)) close();
  });
  return {close, keydown};
})();
