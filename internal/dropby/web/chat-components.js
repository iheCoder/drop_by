'use strict';

let imageDraft = [];

function imageGallery(message) {
  if (!message.images?.length) return '';
  return `<div class="chat-images ${message.images.length > 1 ? 'chat-images-grid' : ''}">${message.images.map((image, i) => {
    const src = `/api/conversations/${encodeURIComponent(message.conversation_id)}/messages/${encodeURIComponent(message.id)}/images/${i}`;
    const width = Math.min(image.width, 420, 320 * image.width / image.height);
    const size = message.images.length === 1 ? ` style="--image-width:${width}px; --image-ratio:${image.width}/${image.height}"` : '';
    return `<button type="button" class="chat-image"${size} data-image-src="${src}" data-image-name="${escapeHTML(image.name)}" aria-label="放大图片：${escapeHTML(image.name)}"><img src="${src}" alt="${escapeHTML(image.name)}" loading="lazy" width="${image.width}" height="${image.height}"></button>`;
  }).join('')}</div>`;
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

$('messages').addEventListener('click', event => {
  const image = event.target.closest('[data-image-src]');
  if (image) {
    $('viewed-chat-image').src = image.dataset.imageSrc;
    $('viewed-chat-image').alt = image.dataset.imageName;
    lightbox.showModal();
  }
});
