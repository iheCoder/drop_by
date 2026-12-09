'use strict';

// 读名单、接下一条、改自己的那条，共用同一行布局。草稿与展开状态按消息保存，
// 群聊刷新或临时收起时仍能在原来的位置继续写。
const writingRelays = new Set(), expandedRelays = new Set();
const relayWindow = 4;
const relayNumber = n => String(n).padStart(2,'0');
function relayIdentity(id) {
  const person = id === 'user' ? state.profile : member(id);
  return '<span class="relay-byline">' + avatar(person,true) + '<span>' +
    escapeHTML(id === 'user' ? '你' : authorName(id)) + '</span></span>';
}

function relayLine(message, number, entry, writing) {
  const mine = entry.actor_id === 'user';
  const pencil = mine && !writing ? '<button type="button" class="relay-pencil" data-relay="write" aria-label="修改我的第 ' +
    number + ' 条" title="修改这一条">' + icon('pencil') + '</button>' : '';
  const value = chainDrafts.get(message.id) ?? entry.text;
  const saved = writing && (message.card.entries || []).some(e => e.actor_id === 'user');
  const busy = savingCardEntries.has(message.id);
  return '<li class="relay-line' + (writing ? ' is-writing' : '') + '" data-actor="' + escapeHTML(entry.actor_id) +
    '"><div class="relay-line-body"><div class="relay-signature">' + relayIdentity(entry.actor_id) +
    '<span class="folio-number" aria-label="第 '+number+' 条">' + relayNumber(number) + '</span>' + pencil + '</div>' +
    (writing ? '<form class="relay-write"><textarea name="entry" rows="1" aria-label="我的第 ' + number +
      ' 条接龙" placeholder="写下你的一条…" required' + (busy ? ' readonly' : '') + '>' + escapeHTML(value) + '</textarea><div class="relay-write-tools">' +
      '<button type="button" data-relay="fold">收起</button><button class="ink-button" type="submit"' +
      (!value.trim() || busy ? ' disabled' : '') + '>' + icon('check') + (saved ? '保存修改' : '接上') +
      '</button></div></form>' : '<p>' + escapeHTML(entry.text) + '</p>') + '</div></li>';
}

function relayCard(message) {
  const id = message.id, entries = message.card.entries || [], total = entries.length;
  const own = entries.findIndex(e => e.actor_id === 'user'), writing = writingRelays.has(id);
  const expanded = expandedRelays.has(id), start = expanded ? 0 : Math.max(0,total - relayWindow);
  const rows = entries.slice(start).map((entry,i) => relayLine(message,start+i+1,entry,writing && entry.actor_id === 'user')).join('');
  const earlier = total > relayWindow ? '<button class="relay-earlier" type="button" data-relay="history" aria-expanded="' +
    expanded + '">' + (expanded ? '收起名单' : '查看前 ' + start + ' 条') + icon('chevron-down') + '</button>' : '';
  const label = chainDrafts.get(id)?.trim() ? '继续写我的一条' : (total ? '接下一条' : '接第一条');
  const next = own < 0 && !writing ? '<button type="button" class="relay-next" data-relay="write"><span class="relay-add-mark">' +
    icon('plus') + '</span><strong>' + label + '</strong><span class="next-place">第 '+(total+1)+' 条</span>' +
    icon('chevron-right') + '</button>' : '';
  const myEarlier = own >= 0 && own < start ? '<button type="button" class="relay-earlier-mine" data-relay="write">' +
    icon('pencil') + '修改我的第 ' + (own+1) + ' 条</button>' : '';
  return '<section class="relay-sheet" aria-label="接龙" data-card-id="' + escapeHTML(id) +
    '"><header class="paper-mast"><span>' + cardGlyph('chain') + '接龙</span><small>' + total +
    ' 人已接</small></header><div class="relay-title">' + richText(message.body) + '</div>' + earlier +
    '<ol class="relay-roster' + (expanded && total > relayWindow ? ' is-expanded' : '') +
    '" start="' + (start+1) + '" aria-label="接龙名单">' + rows + '</ol>' +
    (writing && own < 0 ? '<ol class="relay-pending" start="' + (total+1) + '">' +
      relayLine(message,total+1,{actor_id:'user',text:''},true) + '</ol>' : '') + next + myEarlier + '</section>';
}

function fitWriting(field) {
  if (!field) return;
  field.style.height = 'auto';
  field.style.height = field.scrollHeight + 'px';
}
function rememberRelayPosition() {
  const offsets = [...document.querySelectorAll('.relay-roster.is-expanded')].map(el => [el.closest('.relay-sheet').dataset.cardId,el.scrollTop]);
  const field = document.activeElement.closest?.('.relay-write textarea');
  return {offsets, selection:field && {id:field.closest('.relay-sheet').dataset.cardId, start:field.selectionStart,end:field.selectionEnd}};
}
function restoreRelayPosition({offsets,selection}) {
  document.querySelectorAll('.relay-write textarea').forEach(fitWriting);
  for (const [id,y] of offsets) {
    const list = $('message-'+id)?.querySelector('.relay-roster');
    if (list) list.scrollTop = y;
  }
  if (!selection) return;
  const field = $('message-'+selection.id)?.querySelector('.relay-write textarea');
  field?.focus({preventScroll:true}); field?.setSelectionRange(selection.start,selection.end);
}
function repaintRelay(message) {
  const section = $('message-'+message.id)?.querySelector('.relay-sheet');
  if (!section) return null;
  const top = section.querySelector('.relay-roster').scrollTop;
  section.outerHTML = relayCard(message);
  const result = $('message-'+message.id).querySelector('.relay-sheet');
  result.querySelector('.relay-roster').scrollTop = top;
  fitWriting(result.querySelector('textarea'));
  return result;
}

$('messages').addEventListener('click',event => {
  const button = event.target.closest('[data-relay]');
  if (!button) return;
  const id = button.closest('.relay-sheet').dataset.cardId;
  const message = messages.find(m => m.id === id);
  if (!message || savingCardEntries.has(id)) return;
  if (button.dataset.relay === 'history') {
    if (expandedRelays.has(id)) expandedRelays.delete(id);
    else expandedRelays.add(id);
    const sheet = repaintRelay(message);
    sheet.querySelector('.relay-roster').scrollTop = 0;
    sheet.querySelector('[data-relay=history]').focus({preventScroll:true});
    return;
  }
  if (button.dataset.relay === 'fold') {
    writingRelays.delete(id);
    repaintRelay(message)?.querySelector('[data-relay=write]')?.focus({preventScroll:true});
    return;
  }
  const entries = message.card.entries || [], own = entries.findIndex(e => e.actor_id === 'user');
  if (own >= 0 && own < entries.length-relayWindow) expandedRelays.add(id);
  writingRelays.add(id);
  const field = repaintRelay(message).querySelector('textarea');
  field.focus({preventScroll:true}); field.setSelectionRange(field.value.length,field.value.length);
  field.closest('.relay-line').scrollIntoView({block:'nearest'});
});
$('messages').addEventListener('input',event => {
  const field = event.target.closest('.relay-write textarea');
  if (!field) return;
  chainDrafts.set(field.closest('.relay-sheet').dataset.cardId,field.value);
  fitWriting(field);
  field.form.querySelector('[type=submit]').disabled = !field.value.trim();
});
$('messages').addEventListener('compositionstart',event => {
  if (event.target.matches('.relay-write textarea')) event.target.dataset.composing = '';
});
function finishRelayComposition(event) {
  const field = event.target;
  if (!field.matches('.relay-write textarea[data-composing]')) return;
  delete field.dataset.composing;
  // 输入法的最后一个 input 可能紧随 compositionend。下一帧读取草稿并补画期间到达的消息。
  requestAnimationFrame(() => {
    if (field.isConnected && roomData?.conversation.id === selected) renderMessages(false);
  });
}
$('messages').addEventListener('compositionend',finishRelayComposition);
$('messages').addEventListener('focusout',finishRelayComposition);
$('messages').addEventListener('keydown',event => {
  const form = event.target.closest('.relay-write');
  if (!form) return;
  if (event.isComposing || event.keyCode === 229) { event.stopPropagation(); return; }
  if (event.key === 'Escape') {
    event.preventDefault(); event.stopPropagation(); form.querySelector('[data-relay=fold]').click();
  }
  if (event.key === 'Enter' && (event.metaKey || event.ctrlKey)) { event.preventDefault(); form.requestSubmit(); }
});
$('messages').addEventListener('submit',async event => {
  const form = event.target.closest('.relay-write');
  if (!form) return;
  event.preventDefault();
  const id = form.closest('.relay-sheet').dataset.cardId, text = form.elements.entry.value.trim();
  if (!text || savingCardEntries.has(id)) return;
  form.elements.entry.readOnly = true;
  form.querySelector('[type=submit]').disabled = true;
  await submitCardEntry(id,{entry:text});
});

// 网络回执可能稍晚；如果人已经离开这张卡去写别的内容，只更新名单。
function finishRelayEntry(message) {
  const old = $('message-'+message.id)?.querySelector('.relay-sheet');
  const follow = old?.contains(document.activeElement) || document.activeElement === document.body;
  const sheet = repaintRelay(message), mine = sheet?.querySelector('.relay-line[data-actor=user]');
  mine?.classList.add('just-added');
  if (follow && mine) {
    mine.querySelector('[data-relay=write]')?.focus({preventScroll:true});
    mine.scrollIntoView({block:'nearest'});
  }
}
