'use strict';

let imageDraft = [];
const pollDrafts = new Map(), openVoteLists = new Set();
const openReveals = new Set(), chainDrafts = new Map(), savingCardEntries = new Set();

function imageGallery(message) {
  if (!message.images?.length) return '';
  return `<div class="chat-images ${message.images.length > 1 ? 'chat-images-grid' : ''}">${message.images.map((image, i) => {
    const src = `/api/conversations/${encodeURIComponent(message.conversation_id)}/messages/${encodeURIComponent(message.id)}/images/${i}`;
    const width = Math.min(image.width, 420, 320 * image.width / image.height);
    const size = message.images.length === 1 ? ` style="--image-width:${width}px; --image-ratio:${image.width}/${image.height}"` : '';
    return `<button type="button" class="chat-image"${size} data-image-src="${src}" data-image-name="${escapeHTML(image.name)}" aria-label="放大图片：${escapeHTML(image.name)}"><img class="chat-photo" src="${src}" alt="${escapeHTML(image.name)}" loading="lazy" width="${image.width}" height="${image.height}"></button>`;
  }).join('')}</div>`;
}

// 类型和参与人数放在同一行，题目仍使用发起人的消息原文。
function cardHeading(kind, count) {
  const label = kind === 'poll' ? '投票' : '接龙';
  return `<div class="island-card-head"><svg class="card-mark" viewBox="0 0 24 24" aria-hidden="true"><use href="/island-material.svg#${kind}"/></svg><strong>${label}</strong>${count == null ? '' : `<small>${count} 人参与</small>`}</div>`;
}

function interactiveCard(message) {
  const card = message.card;
  if (!card) return '';
  const id = escapeHTML(message.id), entries = card.entries || [];
  if (card.kind === 'reveal') {
    const open = openReveals.has(message.id);
    return `<section class="chat-reveal"><button type="button" class="reveal-toggle" data-reveal="${id}" aria-controls="reveal-${id}" aria-expanded="${open}"><span>${open ? '收起' : '揭开看看'}</span>${icon('chevron-down')}</button><div class="reveal-fold" id="reveal-${id}" aria-hidden="${!open}" ${open ? '' : 'inert'}><div><div class="reveal-content">${richText(card.reveal)}</div></div></div></section>`;
  }
  if (card.kind === 'poll') {
    const own = entries.find(e => e.actor_id === 'user');
    if (own) return pollResult(message,own.option);
    const choice = pollDrafts.get(message.id), busy = savingCardEntries.has(message.id);
    return `<form class="chat-card poll-form" data-card-id="${id}" aria-label="投票">${cardHeading('poll')}<div class="card-caption">投完再看大家的选择</div>
      <fieldset class="question-options" aria-label="投票选项" ${busy ? 'disabled' : ''}>${card.options.map((option,i) =>
        `<label class="poll-row"><input type="radio" name="option" value="${i}" ${choice === i ? 'checked' : ''}><span class="poll-dot" aria-hidden="true">${icon('check')}</span><span class="poll-label">${escapeHTML(option)}</span></label>`).join('')}</fieldset><div class="vote-foot"><button type="submit" class="primary poll-submit" ${busy || choice == null ? 'disabled' : ''}>投票</button></div></form>`;
  }
  if (card.kind === 'chain') {
    const editing = chainDrafts.has(message.id), own = entries.find(e => e.actor_id === 'user');
    const form = editing ? `<form class="chain-form" data-card-id="${id}"><label><span>我的一条</span><input name="entry" aria-label="接龙内容" value="${escapeHTML(chainDrafts.get(message.id))}" autocomplete="off" required></label><div><button type="submit" class="primary" ${savingCardEntries.has(message.id) ? 'disabled' : ''}>${own ? '保存' : '加入'}</button><button type="button" class="quiet" data-chain="cancel">取消</button></div></form>` : '';
    return `<section class="chat-card chain-card" data-card-id="${id}">${cardHeading('chain',entries.length)}<ul class="chain-items">${entries.map(e => {
      const mine = e.actor_id === 'user';
      const person = mine ? state.profile : member(e.actor_id);
      return `<li><span class="chain-portrait" aria-hidden="true">${avatar(person,true)}</span>${mine && editing ? form : `<span class="chain-name">${escapeHTML(mine ? '你' : authorName(e.actor_id))}</span><span class="chain-text">${escapeHTML(e.text)}</span>${mine ? '<button type="button" class="chain-action" data-chain="edit">改一下</button>' : ''}`}</li>`;
    }).join('')}</ul>${own ? '' : editing ? form : `<button type="button" class="chain-action" data-chain="edit">${icon('plus')}我也接一条</button>`}</section>`;
  }
  return '';
}
// 聊天里用绝对票数表示结果。展开哪一项，就在那一项下呈现成员的聊天头像。
function voterNames(entries) {
  return entries.map(({actor_id:id}) => {
    const person = id === 'user' ? state.profile : member(id);
    return `<li>${avatar(person,true)}<span>${escapeHTML(id === 'user' ? '你' : authorName(id))}</span></li>`;
  }).join('');
}
function pollResult(message,ownChoice) {
  const {options,entries,reveal} = message.card, groups = options.map(() => []);
  for (const entry of entries) groups[entry.option].push(entry);
  const rows = options.map((option,i) => {
    const votes = groups[i], listID = 'voters-' + message.id + '-' + i;
    const label = `<span class="poll-label">${escapeHTML(option)}</span>`;
    if (!votes.length) return `<div class="result-row empty">${label}<small>0 票</small></div>`;
    const open = openVoteLists.has(listID);
    return `<div class="result-option${i === ownChoice ? ' own-choice' : ''}"><button type="button" id="${escapeHTML(listID)}-toggle" class="result-row" data-vote-option="${i}" aria-expanded="${open}" aria-controls="${escapeHTML(listID)}">${label}${i === ownChoice ? '<span class="sr-only">你投了此项</span>' : ''}<small>${votes.length} 票 ${icon('chevron-down')}</small></button><div class="voter-fold" ${open ? '' : 'inert'}><div><ul id="${escapeHTML(listID)}" class="inline-voters" aria-label="${escapeHTML(option)}的投票人">${open ? voterNames(votes) : ''}</ul></div></div></div>`;
  }).join('');
  return `<section class="chat-card poll-form poll-results" data-card-id="${escapeHTML(message.id)}" aria-label="投票结果">${cardHeading('poll',entries.length)}${rows}${reveal ? `<div class="poll-reveal">${richText(reveal)}</div>` : ''}</section>`;
}
$('messages').addEventListener('click',event => {
  const button = event.target.closest('[data-vote-option]');
  if (!button) return;
  const list = $(button.getAttribute('aria-controls')), open = !openVoteLists.has(list.id);
  if (open) {
    const id = button.closest('.poll-results').dataset.cardId, card = messages.find(m => m.id === id)?.card;
    if (!card) return;
    list.innerHTML = voterNames(card.entries.filter(e => e.option === Number(button.dataset.voteOption)));
    openVoteLists.add(list.id); list.scrollTop = 0;
  } else openVoteLists.delete(list.id);
  button.setAttribute('aria-expanded',String(open)); list.closest('.voter-fold').inert = !open;
});

function setImageDraft(images) {
  imageDraft = images;
  const strip = $('image-draft');
  for (const img of strip.querySelectorAll('img')) URL.revokeObjectURL(img.src);
  strip.hidden = !images.length;
  strip.innerHTML = images.map((file, i) => `<div class="image-draft-item"><img src="${URL.createObjectURL(file)}" alt="${escapeHTML(file.name)}"><button type="button" data-remove-image="${i}" aria-label="移除 ${escapeHTML(file.name)}">${icon('x')}</button></div>`).join('');
}
function addDraftImages(files) {
  if (sending || !selected || !files.length) return;
  const next = [...imageDraft];
  let bytes = next.reduce((n, file) => n + file.size, 0);
  for (const file of files) {
    if (!['image/png', 'image/jpeg'].includes(file.type) || file.size > 8 * 1024 * 1024) { toast('请选择 8 MB 以内的 PNG 或 JPEG 图片。'); continue; }
    if (bytes + file.size > 24 * 1024 * 1024) { toast('每条消息的图片合计最多 24 MB。'); break; }
    next.push(file); bytes += file.size;
  }
  setImageDraft(next); sizeComposer(); rememberDraft();
}
$('attach-image').onclick = () => $('image-file').click();
$('image-file').onchange = event => { addDraftImages(event.target.files); event.target.value = ''; };
$('message-input').addEventListener('paste', event => {
  const images = Array.from(event.clipboardData.files).filter(file => file.type.startsWith('image/'));
  if (images.length) addDraftImages(images);
});
$('image-draft').addEventListener('click', event => {
  const button = event.target.closest('[data-remove-image]');
  if (!button || sending) return;
  setImageDraft(imageDraft.filter((_, i) => i !== Number(button.dataset.removeImage))); sizeComposer(); rememberDraft();
});


const lightbox = $('chat-image-viewer');
let photoOrigin = null;
function openChatPhoto(button) {
  const img = button.querySelector('img'), full = $('viewed-chat-image');
  photoOrigin = {room:selected,message:button.closest('.message').dataset.messageId,src:button.dataset.imageSrc};
  transitionCard(button, () => {
    full.src = button.dataset.imageSrc; full.alt = button.dataset.imageName;
    // 原图还在解码时，先用服务端记录的固有尺寸定位，让第一帧就对准缩略图。
    full.width = Number(img.getAttribute('width')); full.height = Number(img.getAttribute('height'));
    lightbox.showModal();
  }, () => lightbox);
}
function closeChatPhoto() {
  const original = photoOrigin;
  const thumb = original?.room === selected && [...($('message-' + original.message)?.querySelectorAll('[data-image-src]') || [])].find(el => el.dataset.imageSrc === original.src);
  transitionCard(lightbox, () => {
    lightbox.close(); $('viewed-chat-image').removeAttribute('src'); photoOrigin = null;
    (thumb || $('message-input')).focus({preventScroll:true});
  }, () => thumb);
}
$('image-viewer-close').onclick = closeChatPhoto;
lightbox.addEventListener('cancel', event => { event.preventDefault(); closeChatPhoto(); });
lightbox.addEventListener('click', event => { if (event.target === lightbox) closeChatPhoto(); });

function redrawChain(message,focus) {
  const card = $('message-' + message.id)?.querySelector('.chain-card');
  if (!card) return;
  card.outerHTML = interactiveCard(message);
  const target = $('message-' + message.id).querySelector(focus);
  target?.focus({preventScroll:true});
  if (target?.matches('input')) target.setSelectionRange(target.value.length,target.value.length);
}
async function submitCardEntry(id, input) {
  if (savingCardEntries.has(id)) return;
  const room = selected;
  savingCardEntries.add(id);
  try {
    const card = await api(`/api/conversations/${room}/messages/${id}/card-entry`,{method:'PUT',body:JSON.stringify(input)});
    if (input.option != null) pollDrafts.delete(id);
    if (input.entry != null && chainDrafts.get(id) === input.entry) chainDrafts.delete(id);
    if (room !== selected) return;
    const message = messages.find(m => m.id === id);
    if (!message) return;
    message.card = card;
    const form = $('message-' + id)?.querySelector('.poll-form');
    if (form) {
      const restoreFocus = form.contains(document.activeElement) || document.activeElement === document.body;
      form.outerHTML = interactiveCard(message);
      if (restoreFocus) $('message-' + id).querySelector('.own-choice button')?.focus({preventScroll:true});
    }
    else redrawChain(message,chainDrafts.has(id) ? '.chain-form input' : '[data-chain="edit"]');
  } catch (e) { toast(e.message); scheduleRefresh(); }
  finally {
    savingCardEntries.delete(id);
    const root = $('message-' + id);
    const poll = root?.querySelector('.poll-form:not(.poll-results)');
    if (poll) { poll.querySelector('fieldset').disabled = false; poll.querySelector('.poll-submit').disabled = !pollDrafts.has(id); }
    const save = root?.querySelector('.chain-form [type="submit"]');
    if (save) save.disabled = false;
  }
}
$('messages').addEventListener('click',event => {
  const image = event.target.closest('[data-image-src]');
  if (image) return openChatPhoto(image);
  const toggle = event.target.closest('[data-reveal]');
  if (toggle) {
    const id = toggle.dataset.reveal, open = !openReveals.has(id);
    if (open) openReveals.add(id); else openReveals.delete(id);
    toggle.setAttribute('aria-expanded',String(open)); toggle.querySelector('span').textContent = open ? '收起' : '揭开看看';
    const answer = $('reveal-' + id); answer.inert = !open; answer.setAttribute('aria-hidden',String(!open)); return;
  }
  const button = event.target.closest('[data-chain]');
  if (!button) return;
  const id = button.closest('.chain-card').dataset.cardId, message = messages.find(m => m.id === id);
  if (savingCardEntries.has(id)) return;
  if (button.dataset.chain === 'edit') {
    const own = message.card.entries?.find(e => e.actor_id === 'user');
    chainDrafts.set(id,own?.text || ''); redrawChain(message,'.chain-form input');
  } else { chainDrafts.delete(id); redrawChain(message,'[data-chain="edit"]'); }
});
$('messages').addEventListener('change',event => {
  const form = event.target.closest('.poll-form');
  if (!form || event.target.name !== 'option') return;
  pollDrafts.set(form.dataset.cardId,Number(event.target.value));
  form.querySelector('.poll-submit').disabled = savingCardEntries.has(form.dataset.cardId);
});
$('messages').addEventListener('input',event => {
  const form = event.target.closest('.chain-form');
  if (form) chainDrafts.set(form.dataset.cardId,event.target.value);
});
$('messages').addEventListener('submit',event => {
  const form = event.target;
  if (!form.matches('.poll-form,.chain-form')) return;
  event.preventDefault();
  if (form.matches('.poll-form')) {
    const choice = form.querySelector('input:checked');
    if (choice) {
      form.querySelector('fieldset').disabled = true; form.querySelector('.poll-submit').disabled = true;
      void submitCardEntry(form.dataset.cardId,{option:Number(choice.value)});
    }
  } else if (form.elements.entry.value.trim()) {
    form.querySelector('[type="submit"]').disabled = true;
    void submitCardEntry(form.dataset.cardId,{entry:form.elements.entry.value});
  }
});
