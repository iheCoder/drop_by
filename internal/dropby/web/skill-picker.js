'use strict';

// 手打的 /名称 随原文发送。点选的技能保存在当前会话草稿里，可以逐个撤销，提交时统一还原为 /名称。
const skillPicker = (() => {
  const {glyph, mark, match} = skillCatalog;
  const input = $('message-input'), panel = $('skill-options'), trigger = $('open-skills');
  const list = $('skill-choices'), preview = panel.querySelector('aside'), chips = $('skill-chips');
  let current = null, chosen = [];

  function close() {
    current = null;
    panel.hidden = true;
    trigger.setAttribute('aria-expanded','false');
    input.removeAttribute('aria-activedescendant');
    input.removeAttribute('aria-controls');
  }

  // 每次增减都生成新数组。发送等待期间若用户继续编辑，旧请求的回执不会清掉新选择。
  function restore(items = []) {
    chosen = items;
    chips.hidden = !chosen.length;
    chips.innerHTML = chosen.map((s,i) => `<button type="button" data-remove="${i}" aria-label="取消选择${escapeHTML(s.name)}">
      ${mark(s,19)}/${escapeHTML(s.name)}${glyph('X',13)}</button>`).join('');
  }
  function edit(items) {
    close();
    restore(items);
    input.focus({preventScroll:true});
    sizeComposer();
    rememberDraft();
  }
  function add(item, token) {
    // 从“发现更多”返回时，只有用户确实点选了技能，才移除草稿中的检索词。
    if (token && input.value.slice(token.start,token.end) === '/' + token.query) {
      input.setRangeText('',token.start,token.end,'end');
    }
    if (!chosen.some(s => s.name === item.name)) edit([...chosen,item]);
    else edit(chosen);
  }
  chips.onclick = event => {
    const button = event.target.closest('button');
    if (button) edit(chosen.filter((_,i) => i !== Number(button.dataset.remove)));
  };

  function slashAtCaret() {
    const end = input.selectionStart, before = input.value.slice(0,end);
    if (end !== input.selectionEnd || /^[\/\\]/.test(input.value.slice(end))) return;
    const token = before.match(/(?:^|\s)\/([\p{L}\p{N}_.:-]*)$/u);
    if (!token) return;
    // 路径和链接中间的 / 不会匹配空白边界。输入代码时也不抢走回车。
    let fence = '';
    for (const [, marker] of before.matchAll(/^[ \t]*(`{3,}|~{3,})/gm)) {
      if (!fence) fence = marker;
      else if (marker.startsWith(fence)) fence = '';
    }
    const line = before.slice(before.lastIndexOf('\n')+1);
    if (fence || (line.match(/(?<!\\)`+/g) || []).length % 2) return;
    return {start:end-token[1].length-1, end, query:token[1]};
  }

  function highlight(index, scroll = true) {
    const option = list.children[index], s = current.matches[index];
    list.querySelector('[aria-selected="true"]')?.setAttribute('aria-selected','false');
    option.setAttribute('aria-selected','true');
    input.setAttribute('aria-activedescendant',option.id);
    current.index = index;
    preview.innerHTML = `<header>${mark(s,39)}<div><strong>${escapeHTML(s.title || s.name)}</strong>
      <span>${escapeHTML(s.source)}</span></div></header><p>${escapeHTML(s.description)}</p>
      <button type="button" data-select>${glyph('Plus',14)}选择此技能</button>`;
    if (scroll) option.scrollIntoView({block:'nearest'});
  }

  function render() {
    const {query,skills} = current;
    const matches = skills.filter(s => !chosen.some(c => c.name === s.name))
      .map(s => ({s,score:match(s,query,true)})).filter(hit => hit.score)
      .sort((a,b) => b.score-a.score).map(hit => hit.s);
    current.matches = matches;
    current.index = -1;
    input.removeAttribute('aria-activedescendant');
    preview.replaceChildren();
    list.innerHTML = matches.map((s,i) => `<button type="button" tabindex="-1" role="option" aria-selected="false" id="skill-choice-${i}" data-index="${i}">
      ${mark(s,34)}<div><strong>${escapeHTML(s.title || s.name)}</strong><code>/${escapeHTML(s.name)}</code>
      <span>${escapeHTML(s.description)}</span></div>${glyph('ArrowElbowDownLeft')}</button>`).join('');
    if (!matches.length) list.innerHTML = '<p>没有匹配的已启用技能，试试去「发现更多」找找。</p>';
    panel.hidden = false;
    trigger.setAttribute('aria-expanded','true');
    input.setAttribute('aria-controls','skill-choices');
    sizeComposer();
    if (matches.length) highlight(0);
  }

  // 一次输入 / 后只取一次目录。换聊天、关闭候选或继续写正文后，晚到的结果不会重新弹出。
  async function update() {
    const token = slashAtCaret();
    if (!token) return close();
    if (current?.start === token.start) {
      Object.assign(current,token);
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

  function open() {
    input.focus({preventScroll:true});
    if (current) return close();
    $('mention-options').hidden = true;
    // 保留原草稿和选区附近的文字；工具栏入口只在末尾补一个独立斜杠。
    const value = input.value;
    input.setSelectionRange(value.length,value.length);
    if (!slashAtCaret()) {
      const suffix = value && !/\s$/.test(value) ? ' /' : '/';
      if (value.length+suffix.length > input.maxLength) return toast('消息已满。');
      input.setRangeText(suffix,value.length,value.length,'end');
      rememberDraft();
    }
    update();
  }
  function choose(index) {
    if (!current || current.end !== input.selectionStart) return close();
    add(current.matches[index],current);
  }
  function keydown(event) {
    if (event.isComposing || event.keyCode === 229) return;
    if (event.key === 'Backspace' && !input.value && chosen.length) {
      edit(chosen.slice(0,-1));
      event.preventDefault();
      return true;
    }
    if (!current) return;
    if (event.key === 'Escape') {
      close();
      event.preventDefault();
      event.stopPropagation();
      return true;
    }
    if (event.shiftKey || event.ctrlKey || event.metaKey || event.altKey || current.index < 0) return;
    const {index,query,matches} = current;
    if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      const n = matches.length;
      highlight((index + (event.key === 'ArrowDown' ? 1 : -1) + n) % n);
    } else if (event.key === 'Tab' || event.key === 'Enter') {
      if (event.key === 'Enter' && matches[index].name === query) return;
      choose(index);
    } else return;
    event.preventDefault();
    return true;
  }

  input.addEventListener('input', event => { if (!event.isComposing) update(); });
  input.addEventListener('compositionend',update);
  input.addEventListener('selectionchange', () => {
    if (current && (input.selectionStart !== current.end || input.selectionEnd !== current.end)) close();
  });
  trigger.onclick = open;
  panel.onmousedown = event => event.preventDefault();
  list.onpointermove = event => {
    const row = event.target.closest('[data-index]');
    if (row && current && event.pointerType === 'mouse' && current.index !== Number(row.dataset.index)) highlight(Number(row.dataset.index),false);
  };
  panel.onclick = event => {
    if (!current) return;
    const option = event.target.closest('[data-index]');
    if (option) choose(Number(option.dataset.index));
    else if (event.target.closest('[data-select]')) choose(current.index);
    else if (event.target.closest('[data-discover]')) {
      const {query,start,end} = current;
      openCapabilities({query,start,end});
    }
  };
  document.addEventListener('pointerdown', event => {
    if (event.target !== input && !panel.contains(event.target) && !trigger.contains(event.target)) close();
  });
  return {close,open,add,keydown,restore,picks:() => chosen};
})();
