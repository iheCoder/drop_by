'use strict';

const cardKinds = {chain:'接龙',poll:'投票',reveal:'揭晓'};
const prompts = {chain:'接龙主题',poll:'投票题目',reveal:'谜面或悬念'};
const trigger = $('open-cards'), shelf = $('card-picker');
const cardDrafts = new Map(), postingCards = new Set();
const keyFor = (room,kind) => room + '/' + kind;
const narrowCardEditor = matchMedia('(max-width:760px)');

// 入口作为输入栏的一行工具展开。在手机上与输入栏一起排版，聊天始终有自己的滚动区。
shelf.innerHTML = Object.entries(cardKinds).map(([key,name]) =>
  '<button type="button" data-kind="'+key+'">'+cardGlyph(key)+'<span>'+name+'</span></button>').join('');
function showCardPicker(open) {
  if (open === !shelf.hidden) return;
  const body = $('chat-body'), follow = body.scrollHeight-body.scrollTop-body.clientHeight < 3;
  shelf.hidden = !open; trigger.setAttribute('aria-expanded',String(open));
  if (open) { closeTransient(); $('mention-options').hidden = true; }
  if (follow) body.scrollTop = body.scrollHeight;
  updateLatestButton();
}
trigger.onclick = event => {
  showCardPicker(shelf.hidden);
  if (!shelf.hidden && event.detail === 0) shelf.querySelector('button').focus();
};
document.addEventListener('pointerdown',event => {
  if (!shelf.hidden && !shelf.contains(event.target) && !trigger.contains(event.target)) showCardPicker(false);
});
$('composer').addEventListener('keydown',event => {
  if (event.key === 'Escape' && !shelf.hidden && !event.isComposing) {
    event.stopPropagation(); showCardPicker(false); trigger.focus();
  }
});

function pollLine(value,index) {
  const n = index+1;
  return '<div class="option-rule"><span class="option-dot" aria-hidden="true"></span><input name="option" autocomplete="off" aria-label="选项 ' +
    n + '" placeholder="选项 ' + n + '" value="' + escapeHTML(value) +
    '"><button class="tiny-action" type="button" data-compose="remove" aria-label="移除选项 '+n+'">'+icon('x')+'</button></div>';
}
function writerFields(kind,draft) {
  if (kind === 'poll') return '<div class="option-rules">' + draft.options.map(pollLine).join('') +
    '</div><button class="add-option" type="button" data-compose="add">'+icon('plus')+'添加选项</button>';
  if (kind === 'reveal') return '<label class="answer-leaf"><span>'+cardGlyph('reveal')+
    '点开后可见</span><textarea name="answer" rows="2" placeholder="写下要揭晓的内容…">' +
    escapeHTML(draft.answer) + '</textarea></label>';
  return '<div class="first-entry"><div class="entry-label"><span>第一条</span><small>选填</small></div><div class="relay-signature">' +
    relayIdentity('user')+'</div><textarea name="first" rows="1" aria-label="我的第一条接龙，选填" placeholder="我先接一条…">'+
    escapeHTML(draft.first)+'</textarea></div>';
}
function readDraft(form) {
  return {title:form.elements.titleText.value, options:[...form.querySelectorAll('[name=option]')].map(f => f.value),
    first:form.elements.first?.value || '', answer:form.elements.answer?.value || ''};
}
function syncDraft(form) {
  const {room,kind} = form.dataset, draft = readDraft(form);
  cardDrafts.set(keyFor(room,kind),draft);
  const options = draft.options.map(t => t.trim());
  const duplicate = options.some((t,i) => t && options.indexOf(t) !== i);
  form.querySelector('.draft-error').textContent = duplicate ? '有两个选项相同' : '';
  form.querySelector('[type=submit]').disabled = postingCards.has(keyFor(room,kind)) || !draft.title.trim() || (kind === 'poll' &&
    (duplicate || options.length < 2 || options.some(t => !t))) || (kind === 'reveal' && !draft.answer.trim());
  form.querySelectorAll('.option-rule').forEach((row,i) => {
    const input = row.querySelector('input'), rm = row.querySelector('button');
    input.placeholder = '选项 '+(i+1); input.setAttribute('aria-label',input.placeholder);
    rm.hidden = options.length <= 2; rm.setAttribute('aria-label','移除'+input.placeholder);
  });
}
function closeCardEditor() {
  closePanel(false);
  trigger.focus({preventScroll:true});
  if (history.state?.cardWriter) history.back();
}

function openCardEditor(kind,fromHistory = false) {
  if (!selected || roomData?.conversation.id !== selected || !Object.hasOwn(cardKinds,kind)) return;
  // 新打开的卡片编辑器也应保留，不能被迟到的搜索关闭。
  readingRequest++;
  showCardPicker(false);
  const room = selected, c = roomData.conversation, title = '发起' + cardKinds[kind];
  const draft = cardDrafts.get(keyFor(room,kind)) || {title:'',options:['',''],first:'',answer:''};
  const destination = c.kind === 'direct' ? avatar(member(c.member_ids[0]),true) : groupAvatar(c);
  // 直接用现有的详情栏位置。聊天列表在返回时恢复，普通聊天的文本、图片与引用一直留在原输入区。
  const html = '<form id="card-editor" data-kind="'+kind+'" data-room="'+escapeHTML(room)+'" aria-labelledby="editor-title">' +
    '<header class="write-nav"><button type="button" data-compose="back" aria-label="收起编辑页并保留草稿">' +
    icon('arrow-left')+'返回</button><button type="submit" class="ink-button" aria-label="发送'+cardKinds[kind]+'">发送'+icon('arrow-up')+'</button></header>' +
    '<div class="write-scroll"><div class="write-mast"><span class="work-symbol">'+cardGlyph(kind)+'</span>' +
    '<div><h2 id="editor-title">'+title+'</h2><span class="to-room">'+destination+escapeHTML(c.name)+'</span></div></div>' +
    '<label class="subject-rule"><span>'+prompts[kind]+'</span>' +
    '<textarea name="titleText" rows="1" required placeholder="'+({chain:'想请大家一起接什么？',poll:'想问大家什么？',reveal:'先留个悬念…'}[kind])+'">'+
    escapeHTML(draft.title)+'</textarea></label>'+writerFields(kind,draft)+'<p class="draft-error" aria-live="polite"></p></div></form>';
  // 窄屏独立页也响应浏览器的返回手势。桌面并排编辑不占浏览历史。
  if (narrowCardEditor.matches && !fromHistory) {
    const next = {...history.state, cardWriter:{room,kind}};
    if (history.state?.cardWriter) history.replaceState(next,'');
    else history.pushState(next,'');
  }
  showPanel(title,'',html,'compose:'+kind);
  const form = $('card-editor');
  form.querySelectorAll('textarea').forEach(fitWriting);
  syncDraft(form);
  if (narrowCardEditor.matches) form.querySelector('[data-compose=back]').focus({preventScroll:true});
  else form.elements.titleText.focus({preventScroll:true});
  form.oninput = event => {
    if (event.target.matches('textarea')) fitWriting(event.target);
    syncDraft(form);
  };
  form.onclick = event => {
    const button = event.target.closest('[data-compose]');
    if (!button) return;
    const action = button.dataset.compose;
    if (action === 'back') { closeCardEditor(); return; }
    if (action === 'add') {
      const rows = form.querySelector('.option-rules');
      rows.insertAdjacentHTML('beforeend',pollLine('',rows.children.length));
      syncDraft(form); rows.lastElementChild.querySelector('input').focus();
    }
    if (action === 'remove') {
      const row = button.closest('.option-rule'), next = row.nextElementSibling || row.previousElementSibling;
      row.remove(); syncDraft(form); next?.querySelector('input').focus();
    }
  };
  form.onkeydown = event => {
    if (event.isComposing || event.keyCode === 229) { event.stopPropagation(); return; }
    if (event.key === 'Escape') {
      event.stopPropagation(); event.preventDefault(); form.querySelector('[data-compose=back]').click();
    } else if (event.key === 'Enter' && (event.metaKey || event.ctrlKey)) {
      event.preventDefault(); form.requestSubmit();
    } else if (event.key === 'Enter' && event.target.name === 'option') {
      event.preventDefault();
      const next = event.target.closest('.option-rule').nextElementSibling;
      (next?.querySelector('input') || form.querySelector('[data-compose=add]')).focus();
    }
  };
  form.onsubmit = async event => {
    event.preventDefault();
    const button = form.querySelector('[type=submit]');
    if (button.disabled) return;
    const value = readDraft(form), card = {kind};
    const key = keyFor(room,kind);
    if (kind === 'poll') card.options = value.options.map(s => s.trim());
    if (kind === 'reveal') card.reveal = value.answer.trim();
    // 接龙第一条随题目一起发送，由服务端记在发起人的名下。
    if (kind === 'chain' && value.first.trim()) card.first_entry = value.first.trim();
    const stillHere = captureReadingPosition();
    postingCards.add(key);
    button.disabled = true;
    try {
      const sent = await post('/api/conversations/'+room+'/messages',{body:value.title.trim(),card});
      // 发送期间也可以返回或继续修改，成功回执只清掉刚才实际发出的草稿。
      const current = $('card-editor');
      const sameDraft = JSON.stringify(cardDrafts.get(key)) === JSON.stringify(value);
      const following = sameDraft && current?.dataset.room === room && current.dataset.kind === kind;
      if (sameDraft) {
        cardDrafts.delete(key);
        if (following) closeCardEditor();
      }
      scheduleRefresh();
      // 搜索窗口里也可能包含刚发出的卡片。只有发送后一直停在原处，
      // 且本次刷新生效时，才跟随到这张卡片。
      if (!stillHere()) return;
      const applied = await loadConversation(room, !(following && hasLater));
      if (applied && following && stillHere()) {
        const row = $('message-'+sent.id);
        row?.classList.add('paper-delivered');
        row?.scrollIntoView({block:'nearest'});
      }
    } catch (error) {
      toast(error.message);
    } finally {
      postingCards.delete(key);
      const current = $('card-editor');
      if (current?.dataset.room === room && current.dataset.kind === kind) syncDraft(current);
    }
  };
}
shelf.onclick = event => {
  const item = event.target.closest('[data-kind]');
  if (item) openCardEditor(item.dataset.kind);
};
window.addEventListener('popstate',event => {
  const target = event.state?.cardWriter;
  if (target?.room === selected) openCardEditor(target.kind,true);
  else if (panelView.startsWith('compose:')) {
    closePanel(false); trigger.focus({preventScroll:true});
  }
});
