'use strict';

let imageDraft = [];
const pollDrafts = new Map();
const openReveals = new Set(), chainDrafts = new Map(), savingCardEntries = new Set();

function imageGallery(message) {
  if (!message.images?.length) return '';
  return `<div class="chat-images ${message.images.length > 1 ? 'chat-images-grid' : ''}">${message.images.map((image, i) => {
    const src = `/api/conversations/${encodeURIComponent(message.conversation_id)}/messages/${encodeURIComponent(message.id)}/images/${i}`;
    const width = Math.min(image.width, 420, 320 * image.width / image.height);
    const size = message.images.length === 1 ? ` style="--image-width:${width}px; --image-ratio:${image.width}/${image.height}"` : '';
    return `<button type="button" class="chat-image"${size} data-image-src="${src}" data-image-name="${escapeHTML(image.name)}" aria-label="放大图片：${escapeHTML(image.name)}"><img src="${src}" alt="${escapeHTML(image.name)}" loading="lazy" width="${image.width}" height="${image.height}"></button>`;
  }).join('')}</div>`;
}

function interactiveCard(message) {
  const card = message.card;
  if (!card) return '';
  const id = escapeHTML(message.id), entries = card.entries || [];
  if (card.kind === 'reveal') return `<details class="chat-reveal" data-reveal="${id}" ${openReveals.has(message.id) ? 'open' : ''}><summary><span>展开看看</span>${icon('chevron-right')}</summary><div class="reveal-content">${richText(card.reveal || '')}</div></details>`;
  if (card.kind === 'poll') {
    const own = entries.find(e => e.actor_id === 'user');
    if (!own) {
      const draft = pollDrafts.get(message.id);
      return `<form class="chat-card poll-form" data-card-id="${id}" aria-label="投票"><div class="card-caption">投完可见大家的选择</div>
        <fieldset class="question-options" aria-label="选择一项" ${savingCardEntries.has(message.id) ? 'disabled' : ''}>${card.options.map((option, i) => `<label class="question-option poll-choice"><input type="radio" name="option" value="${i}" ${draft === i ? 'checked' : ''}><span>${escapeHTML(option)}</span></label>`).join('')}</fieldset>
        <button type="submit" class="question-option poll-submit" ${draft == null || savingCardEntries.has(message.id) ? 'disabled' : ''}>投票</button></form>`;
    }
    return `<div class="chat-card poll-results" tabindex="-1" aria-label="投票结果"><div class="card-caption">投票 · ${entries.length} 票</div><div class="question-options">${card.options.map((option, i) => {
      const voters = entries.filter(e => e.option === i);
      const ratio = Math.round(100 * voters.length / entries.length);
      return `<div class="question-option poll-option" style="--vote-share:${ratio}%"><div><span>${escapeHTML(option)}</span>${own.option === i ? icon('check') : ''}<small>${voters.length} 票 · ${ratio}%</small></div>${voters.length ? `<p>${voters.map(e => escapeHTML(e.actor_id === 'user' ? '我' : authorName(e.actor_id))).join('、')}</p>` : ''}</div>`;
    }).join('')}</div>${card.reveal ? `<div class="reveal-content">${richText(card.reveal)}</div>` : ''}</div>`;
  }
  if (card.kind === 'chain') {
    const hasEntry = entries.some(e => e.actor_id === 'user');
    return `<div class="chat-card"><div class="card-caption">接龙 · ${entries.length} 人参与</div>${entries.length ? `<ol class="chain-items">${entries.map(e => `<li><span><b>${escapeHTML(authorName(e.actor_id))}</b>${escapeHTML(e.text)}</span></li>`).join('')}</ol>` : ''}<form class="chain-form" data-card-id="${id}"><input name="entry" aria-label="接龙内容" value="${escapeHTML(chainDrafts.get(message.id) || '')}" placeholder="${hasEntry ? '改一下你接的这条…' : '我也接一条…'}" required><button type="submit" class="question-option">${hasEntry ? '更新' : '加入'}</button></form></div>`;
  }
  return '';
}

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
$('image-viewer-close').onclick = () => lightbox.close();
lightbox.addEventListener('close', () => { $('viewed-chat-image').removeAttribute('src'); });
lightbox.addEventListener('click', event => { if (event.target === lightbox) lightbox.close(); });

async function submitCardEntry(id, input) {
  if (savingCardEntries.has(id)) return;
  savingCardEntries.add(id);
  const room = selected;
  try {
    const card = await api(`/api/conversations/${room}/messages/${id}/card-entry`, {method:'PUT',body:JSON.stringify(input)});
    if (input.option != null) pollDrafts.delete(id);
    if (input.entry != null && chainDrafts.get(id) === input.entry) chainDrafts.delete(id);
    if (room === selected) {
      const message = messages.find(m => m.id === id);
      if (message) { message.card = card; renderMessages(false); }
      document.getElementById(`message-${id}`)?.querySelector('.poll-results, .chain-form input')?.focus({preventScroll:true});
    }
  } catch (e) { toast(e.message); scheduleRefresh(); }
  finally {
    savingCardEntries.delete(id);
    const form = document.getElementById(`message-${id}`)?.querySelector('.poll-form');
    if (form) {
      form.querySelector('fieldset').disabled = false;
      form.querySelector('.poll-submit').disabled = !pollDrafts.has(id);
    }
  }
}
$('messages').addEventListener('click', event => {
  const image = event.target.closest('[data-image-src]');
  if (image) {
    $('viewed-chat-image').src = image.dataset.imageSrc;
    $('viewed-chat-image').alt = image.dataset.imageName;
    lightbox.showModal();
  }
});
$('messages').addEventListener('change', event => {
  const form = event.target.closest('.poll-form');
  if (!form || event.target.name !== 'option') return;
  pollDrafts.set(form.dataset.cardId, Number(event.target.value));
  form.querySelector('.poll-submit').disabled = savingCardEntries.has(form.dataset.cardId);
});
$('messages').addEventListener('input', event => {
  const form = event.target.closest('.chain-form');
  if (form) chainDrafts.set(form.dataset.cardId, event.target.value);
});
$('messages').addEventListener('submit', event => {
  if (event.target.matches('.poll-form')) {
    event.preventDefault();
    const form = event.target, choice = form.querySelector('input:checked');
    if (choice) {
      form.querySelector('fieldset').disabled = true;
      form.querySelector('.poll-submit').disabled = true;
      submitCardEntry(form.dataset.cardId, {option:Number(choice.value)});
    }
    return;
  }
  if (!event.target.matches('.chain-form')) return;
  event.preventDefault();
  const text = event.target.elements.entry.value;
  if (text.trim()) submitCardEntry(event.target.dataset.cardId, {entry:text});
});
$('messages').addEventListener('toggle', event => {
  const id = event.target.dataset.reveal;
  if (id) event.target.open ? openReveals.add(id) : openReveals.delete(id);
}, true);
