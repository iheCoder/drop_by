'use strict';

const artifactPreviews = new Map(), fetchingPreviews = new Map();
let readerOrigin = null, pickedPassage = null, pickingPassage = false;
const narrowReader = matchMedia('(max-width:760px)');
function syncReaderBackground() {
  const app = document.querySelector('.app');
  const covered = panelView.startsWith('artifact') && (narrowReader.matches || app.classList.contains('artifact-expanded'));
  for (const el of [$('main'),$('sidebar'),app.querySelector('.app-rail')]) el.inert = covered;
  if (covered && app.querySelector('#main :focus,.sidebar :focus,.app-rail :focus')) $('panel-title').focus({preventScroll:true});
}
narrowReader.addEventListener('change',syncReaderBackground);
const passageBlocks = 'p,li,blockquote,pre,h1,h2,h3,h4,h5,h6,td,th,figcaption,div';

// 历史消息只带版本摘要。以作品和版次为键，不能把新版文字或封面放到旧版卡片上。
function artifactMarkup(a) {
  const template = document.createElement('template');
  template.innerHTML = a.format === 'html' ? a.content : marked.parse(a.content || '', {gfm:true,breaks:true});
  template.content.querySelectorAll('script,style,noscript,template,iframe,svg,nav,[hidden]').forEach(el => el.remove());
  return template;
}
function artifactPreview(a) {
  const key = a.id + ':' + a.version;
  if (artifactPreviews.has(key)) return artifactPreviews.get(key);
  const source = a.content ? a : roomData?.artifacts.find(v => v.id === a.id && v.version === a.version && v.content);
  if (!source) return null;
  const doc = artifactMarkup(source).content;
  const description = doc.querySelector('meta[name="description"]')?.content?.trim();
  const text = el => el.textContent.replace(/\s+/g,' ').trim();
  const excerpt = description || [...doc.querySelectorAll('p,blockquote,li,figcaption,h2,h3')].map(text).find(t => t && t !== a.title) || '';
  // 卡面只取作品的静态封面，打开预览时再运行网页。
  const candidate = doc.querySelector('meta[property="og:image"]')?.content || doc.querySelector('img[src]')?.getAttribute('src') || '';
  let cover = '';
  if (/^data:image\/(?:png|jpe?g|webp|gif|avif);base64,/i.test(candidate)) cover = candidate;
  else if (candidate) {
    try {
      const url = new URL(candidate, location.origin);
      if (url.origin === location.origin && (/^\/assets\//.test(url.pathname) || /^\/api\/chat-images\/[^/]+\/\d+$/.test(url.pathname) || /^\/api\/conversations\/[^/]+\/messages\/[^/]+\/images\/\d+$/.test(url.pathname))) cover = url.href;
    } catch { /* 无法呈现的封面留给作品自身的预览处理。 */ }
  }
  const preview = {excerpt,cover};
  artifactPreviews.set(key,preview);
  return preview;
}
function coverImage(preview) {
  return preview?.cover ? `<img data-shared-cover class="artifact-cover" src="${escapeHTML(preview.cover)}" alt="">` : '';
}
function cardContents(a, preview) {
  return `<span class="artifact-card-copy"><span class="artifact-kind">${icon(a.format === 'html' ? 'external-link' : 'notebook')}${a.format === 'html' ? '网页作品' : '文稿'}</span><strong data-shared-title>${escapeHTML(a.title)}</strong>${preview?.excerpt ? `<span class="artifact-excerpt">${escapeHTML(preview.excerpt)}</span>` : ''}<span class="artifact-read">${a.format === 'html' ? '打开作品' : '展开阅读'} ${icon('chevron-right')}</span></span>${coverImage(preview)}`;
}
function artifactCard(a) {
  a = roomData?.artifacts.find(v => v.id === a.id) || a;
  const preview = artifactPreview(a);
  return `<button type="button" class="artifact-card" data-action="artifact" data-id="${escapeHTML(a.id)}" data-version="${a.version}" ${preview ? '' : 'data-needs-preview'}>${cardContents(a,preview)}</button>`;
}
// 仅更新有变化的摘要，保留原按钮、焦点、阅读状态以及聊天滚动位置。
function refreshArtifactCard(button,a) {
  button.dataset.version=a.version;
  button.removeAttribute('data-needs-preview');
  const preview=artifactPreview(a), copy=button.querySelector('.artifact-card-copy');
  const kind=copy.querySelector('.artifact-kind'),html=a.format==='html';
  if(kind.textContent!==(html?'网页作品':'文稿'))kind.innerHTML=icon(html?'external-link':'notebook')+(html?'网页作品':'文稿');
  let excerpt=copy.querySelector('.artifact-excerpt');
  if(!preview?.excerpt)excerpt?.remove();
  else {
    if(!excerpt){
      excerpt=document.createElement('span');excerpt.className='artifact-excerpt';
      copy.querySelector('.artifact-read').before(excerpt);
    }
    if(excerpt.textContent!==preview.excerpt)excerpt.textContent=preview.excerpt;
  }
  const cover=button.querySelector('[data-shared-cover]');
  if(cover?.getAttribute('src')!==(preview?.cover||undefined)){
    cover?.remove();
    if(preview?.cover)button.insertAdjacentHTML('beforeend',coverImage(preview));
  }
}
async function fillArtifactPreview(button) {
  const {id, version} = button.dataset;
  let pending = fetchingPreviews.get(id);
  if (!pending) {
    pending = api('/api/artifacts/' + encodeURIComponent(id)).then(data => {
      const versions = data.versions || [];
      versions.forEach(artifactPreview);
      return versions;
    }).finally(() => fetchingPreviews.delete(id));
    fetchingPreviews.set(id,pending);
  }
  try {
    const a = (await pending).find(v => v.version === Number(version));
    if (!a || !button.isConnected || button.dataset.version!==version) return;
    // 补齐旧版摘录时不替换用户正在触碰的标题、按钮或焦点节点。
    const preview = artifactPreview(a);
    if (preview?.excerpt && !button.querySelector('.artifact-excerpt')) {
      const text = document.createElement('span'); text.className = 'artifact-excerpt'; text.textContent = preview.excerpt;
      button.querySelector('.artifact-read').before(text);
    }
    if (preview?.cover && !button.querySelector('img')) button.insertAdjacentHTML('beforeend',coverImage(preview));
    button.removeAttribute('data-needs-preview');
  } catch { /* 标题仍可打开；用户打开时通过正常的读取路径重试。 */ }
}
const cardVisibility = new IntersectionObserver(entries => {
  for (const entry of entries) if (entry.isIntersecting) {
    cardVisibility.unobserve(entry.target); void fillArtifactPreview(entry.target);
  }
});
function observeArtifactCards() {
  cardVisibility.disconnect();
  document.querySelectorAll('[data-needs-preview]').forEach(el => cardVisibility.observe(el));
}
function findOriginButton(origin, fromList) {
  if (!origin || origin.room !== selected) return null;
  const scope = fromList ? $('panel-content') : $('message-' + origin.message);
  if (!scope) return null;
  if (origin.quoted) return scope.querySelector('[data-action="open-artifact-quote"]');
  const cards = [...scope.querySelectorAll('.artifact-card')].filter(el => el.dataset.id === origin.id);
  return cards.find(el => Number(el.dataset.version) === origin.version) || cards[0];
}
function renderArtifact(index = 0, quote) {
  const a = currentVersions[index]; if (!a) return;
  rememberReading();
  currentArtifactIndex = index; pickedPassage = null; pickingPassage = false;
  const html = a.format === 'html', base = '/api/artifacts/' + encodeURIComponent(a.id);
  // 网页保留同一个 iframe。供选句的正文取自保存时的静态文字，切换标签不重载作品。
  let prose;
  if (html) {
    const template = artifactMarkup(a);
    template.content.querySelectorAll('title,head,button,form').forEach(el => el.remove());
    prose = renderProse(template.innerHTML,['div','section','article','main','figcaption']);
  } else prose = media.markdown(a.content);
  const reading = `<article id="artifact-quote-text" class="artifact-content">${prose}</article>`;
  const content = html ? `<div id="artifact-preview-pane"><iframe class="artifact-preview" title="${escapeHTML(a.title)}" src="${base}/preview?version=${a.version}"></iframe></div><div id="artifact-reading-pane" hidden>${reading}</div>` : reading;
  showPanel(a.title,'',content,'artifact:' + a.id);
  presentArticle(a);
  beginReading(a,quote);
  media.mount($('artifact-quote-text').querySelector('.markdown'));
  $('artifact-reading-actions').hidden = false;
  const readable = !!$('artifact-quote-text').textContent.trim();
  $('artifact-reading-actions').querySelector('[data-action="pick-artifact-quote"]').hidden = !readable;
  if (html) {
    $('read-web').hidden = !readable;
    selectArtifactTab(!readable && artifactMode === 'reading' ? 'preview' : artifactMode);
  }
  updateReadingActions();
  // 先完成正文排版和标签切换，再定位到搜索片段，避免旧阅读进度把视口拉走。
  if (quote?.searchTargets?.length) locateArtifactMatch(quote.searchTargets);
  else if (quote?.text) highlightPassage(quote);
  else resumeReading();
  updateProgress();
}
function selectArtifactTab(mode) {
  if (artifactMode==='reading' && mode!=='reading') rememberReading();
  artifactMode = mode;
  const preview = mode === 'preview';
  $('artifact-reading-pane').hidden = preview;
  $('artifact-preview-pane').hidden = !preview;
  shell.classList.toggle('web-preview',preview);
  $('mark-web').hidden = !preview;
  $('read-web').innerHTML = readerIcon(preview?'notebook':'browser');
  $('read-web').ariaLabel = $('read-web').title = preview?'阅读正文':'返回网页';
  if (mode !== 'reading') clearPickedPassage();
  $('panel-content').scrollTop=0;
  if (mode === 'reading') resumeReading();
  updateProgress();
}
function artifactQuoteButton(message) {
  const q = message.artifact_quote;
  if (!q) return '';
  return `<button class="quote artifact-quote" type="button" data-action="open-artifact-quote" data-id="${escapeHTML(message.id)}"><strong><span data-shared-title>${escapeHTML(q.title)}</span> · 第 ${q.version} 版</strong><span>${q.annotation?'网页标注 · '+q.annotation.marks.length+' 处':escapeHTML(q.text || '查看这篇作品')}</span></button>`;
}
function renderArtifactDraft() {
  const el = $('artifact-quote-draft'), q = artifactQuoteDraft;
  el.hidden = !q;
  el.innerHTML = q ? `${q.snapshot?'<button type="button" class="mark-thumb" aria-label="查看标注"><img alt="" src="'+q.snapshot.url+'"></button>':''}<div><strong>${q.annotation?'网页标注 · '+q.annotation.marks.length+' 处 · ':''}${escapeHTML(q.title)}</strong>${q.text ? `<span>${escapeHTML(q.text)}</span>` : ''}</div><button type="button" class="icon-button" data-action="clear-artifact-quote" aria-label="移除作品引用">${icon('x')}</button>` : '';
}
function updateReadingActions() {
  shell.classList.toggle("picking-quote",pickingPassage);
  const actions = $('artifact-reading-actions');
  actions.querySelector('[data-action="continue-artifact"]').textContent = pickedPassage ? '引用这段' : '聊这篇';
  actions.querySelector('[data-action="pick-artifact-quote"]').setAttribute('aria-pressed',String(pickingPassage));
  actions.querySelector('[data-action="pick-artifact-quote"]').textContent = pickingPassage || pickedPassage ? '取消选句' : '选句聊聊';
  $('reading-selection').textContent = pickedPassage ? '“' + pickedPassage.text + '”' : pickingPassage ? '轻点一段，或拖选想聊的原文。' : '';
}
function clearPickedPassage() {
  $('selection-tools').hidden = true;
  pickedPassage = null; pickingPassage = false;
  const root = $('artifact-quote-text'); if (!root) return;
  updateReadingActions();
  root.classList.remove('picking');
  root.querySelectorAll('[data-pick-block]').forEach(el => { el.removeAttribute('data-pick-block'); el.removeAttribute('tabindex'); el.classList.remove('picked'); });
}
function toggleArtifactPicking() {
  const root = $('artifact-quote-text'); if (!root) return;
  if (pickingPassage || pickedPassage) {
    clearPickedPassage(); window.getSelection()?.removeAllRanges(); updateReadingActions(); return;
  }
  if ($('read-web') && artifactMode !== 'reading') selectArtifactTab('reading');
  pickingPassage = true;
  root.classList.add('picking');
  const blocks = [...root.querySelectorAll(passageBlocks)].filter(el => !el.closest('.story-head,[hidden],.media-ui') && el.textContent.trim() && !el.querySelector(passageBlocks));
  for (const el of blocks) { el.dataset.pickBlock = ''; el.tabIndex = 0; }
  updateReadingActions();
}
function pickRange(range) {
  const root = $('artifact-quote-text')?.querySelector('.markdown');
  if (!root || !root.contains(range.startContainer) || !root.contains(range.endContainer)) return;
  // 播放进度与动态摘要不属于作者原文，不能改变选句或历史定位的字符偏移。
  const raw = media.rangeText(range), text = raw.trim();
  if (!text) return;
  // Range 和 JS 字符串都按 UTF-16 计数。记录前缀长度，让相同句子出现两次时也能回到所选的那一次。
  const prefix = document.createRange(); prefix.selectNodeContents(root); prefix.setEnd(range.startContainer,range.startOffset);
  pickedPassage = {text,start:media.rangeText(prefix).length + raw.length - raw.trimStart().length};
  updateReadingActions();
  showSelection(range);
}
function pickBlock(el) {
  const root = $('artifact-quote-text');
  root.querySelector('.picked')?.classList.remove('picked'); el.classList.add('picked');
  const range = document.createRange(); range.selectNodeContents(el); pickRange(range);
}
document.addEventListener('selectionchange', () => {
  const selection = window.getSelection();
  if (panelView.startsWith('artifact:') && selection?.rangeCount && !selection.isCollapsed) pickRange(selection.getRangeAt(0));
});
$('panel-content').addEventListener('click',event => {
  const el = event.target.closest('[data-pick-block]');
  if (el && window.getSelection()?.isCollapsed) { event.preventDefault(); pickBlock(el); }
});
$('panel-content').addEventListener('keydown',event => {
  if (event.target.matches('[data-pick-block]') && ['Enter',' '].includes(event.key)) { event.preventDefault(); pickBlock(event.target); }
});
function carryArtifactQuote() {
  if (editSession?.dirty || editSession?.saving) {
    const s=editSession;
    flushEdits(s).then(()=>{if(editSession===s&&!s.error&&!s.dirty)carryArtifactQuote()});
    return;
  }
  const a = currentVersions[currentArtifactIndex]; if (!a) return;
  artifactQuoteDraft = {artifact_id:a.id,version:a.version,title:a.title};
  if (pickedPassage) {
    const {text, start} = pickedPassage;
    Object.assign(artifactQuoteDraft, {text, start});
    if (a.format === 'markdown') artifactQuoteDraft.source = manuscript.quoteSource(editSession, pickedPassage);
  }
  quoteInPlace();
}
function highlightPassage(q) {
  const root = $('artifact-quote-text').querySelector('.markdown'), all = media.sourceText(root);
  let start = q.start || 0;
  if (all.slice(start,start + q.text.length) !== q.text) start = all.indexOf(q.text);
  if (start < 0) { $('reading-selection').textContent = '当时引用的原文：“' + q.text + '”'; return; }
  const end = start + q.text.length, walker = document.createTreeWalker(root,NodeFilter.SHOW_TEXT);
  const pieces = []; let offset = 0;
  for (let node = walker.nextNode(); node; node = walker.nextNode()) {
    if(node.parentElement.closest('.media-ui'))continue;
    const next = offset + node.length;
    if (next > start && offset < end) pieces.push([node,Math.max(0,start-offset),Math.min(node.length,end-offset)]);
    offset = next; if (next >= end) break;
  }
  for (const [node,from,to] of pieces) {
    const range = document.createRange(); range.setStart(node,from); range.setEnd(node,to);
    const mark = document.createElement('mark'); mark.className = 'artifact-hit'; range.surroundContents(mark);
  }
  root.querySelector('mark')?.scrollIntoView({block:'center',behavior:'instant'});
}
