'use strict';

let imageDraft = [];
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
    return `<div class="chat-card"><div class="card-caption">投票${own ? ` · ${entries.length} 票` : ' · 选完看结果'}</div><div class="question-options">${card.options.map((option, i) => {
      const count = entries.filter(e => e.option === i).length;
      const ratio = entries.length ? Math.round(100 * count / entries.length) : 0;
      return `<button type="button" class="question-option poll-option" aria-pressed="${own?.option === i}" data-vote="${i}" data-card-id="${id}" style="--vote-share:${own ? ratio : 0}%"><span>${escapeHTML(option)}</span><small>${own ? `${count} 票` : ''}${own?.option === i ? icon('check') : ''}</small></button>`;
    }).join('')}</div>${own && card.reveal ? `<div class="reveal-content">${richText(card.reveal)}</div>` : ''}</div>`;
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
    if (input.entry != null && chainDrafts.get(id) === input.entry) chainDrafts.delete(id);
    if (room === selected) {
      const message = messages.find(m => m.id === id);
      if (message) { message.card = card; renderMessages(false); }
      document.getElementById(`message-${id}`)?.querySelector('[aria-pressed="true"], .chain-form input')?.focus({preventScroll:true});
    }
  } catch (e) { toast(e.message); }
  finally { savingCardEntries.delete(id); }
}
$('messages').addEventListener('click', event => {
  const image = event.target.closest('[data-image-src]');
  if (image) {
    $('viewed-chat-image').src = image.dataset.imageSrc;
    $('viewed-chat-image').alt = image.dataset.imageName;
    lightbox.showModal();
  }
  const vote = event.target.closest('[data-vote]');
  if (vote) submitCardEntry(vote.dataset.cardId, {option:Number(vote.dataset.vote)});
});
$('messages').addEventListener('input', event => {
  const form = event.target.closest('.chain-form');
  if (form) chainDrafts.set(form.dataset.cardId, event.target.value);
});
$('messages').addEventListener('submit', event => {
  if (!event.target.matches('.chain-form')) return;
  event.preventDefault();
  const text = event.target.elements.entry.value;
  if (text.trim()) submitCardEntry(event.target.dataset.cardId, {entry:text});
});
$('messages').addEventListener('toggle', event => {
  const id = event.target.dataset.reveal;
  if (id) event.target.open ? openReveals.add(id) : openReveals.delete(id);
}, true);
