'use strict';

const artifactPreviews = new Map(), fetchingPreviews = new Map();
let readerOrigin = null, pickedPassage = null, pickingPassage = false;
const narrowReader = matchMedia('(max-width:760px)');
function syncReaderBackground() {
  const app = document.querySelector('.app');
  voiceUI.readingChanged();
  const covered = (panelView.startsWith('artifact') || panelView==='transcript') && (narrowReader.matches || app.classList.contains('artifact-expanded'));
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
// 封面只读已有的站内图片。外部网页、播放器和脚本都留到打开阅读器时再加载。
function artifactImage(doc) {
  const candidate = doc.querySelector('meta[property="og:image"]')?.content || doc.querySelector('img[src]')?.getAttribute('src');
  if (!candidate) return '';
  if (/^data:image\/(?:png|jpe?g|webp|gif|avif);base64,/i.test(candidate)) return candidate;
  try {
    const url = new URL(candidate, location.origin);
    if (url.origin === location.origin && (url.pathname.startsWith('/assets/') || attachmentKind(url.pathname) === 'image')) return url.href;
  } catch { /* 无法呈现的图片留给作品本身处理。 */ }
  return '';
}

// 以图片而非嵌套网页展示静态布局。SVG 图片模式不执行脚本、不会访问外部资源或抢走聊天焦点。
// 应用可提供独立插画；没有封面的普通网页保留首屏的样式和排版，不为预览启动应用或写入状态。
function webThumbnail(doc) {
  const svg = doc.querySelector('svg[data-dropby-cover]');
  if (!svg) {
    const cover = artifactImage(doc);
    if (cover) return cover;
  }
  doc.querySelectorAll('script,noscript,iframe,object,embed,link,base,meta,animate,animateMotion,animateTransform,set').forEach(el => el.remove());
  const xml = new XMLSerializer();
  let image;
  if (svg) {
    svg.removeAttribute('hidden');
    svg.style.removeProperty('display');
    svg.style.removeProperty('visibility');
    image = xml.serializeToString(svg);
  } else {
    doc.querySelectorAll('img:not([src^="data:"]),source,video,audio,template,[hidden]').forEach(el => el.remove());
    if (!doc.body.textContent.trim() && !doc.body.querySelector('svg,img')) return '';
    const style = doc.createElement('style');
    style.textContent = '*{animation:none!important;transition:none!important}body{min-height:100vh}';
    if (!doc.querySelector('style,[style]')) style.textContent += 'body{font:22px/1.65 system-ui;color:#23454b;padding:28px;background:#f4fafa}';
    doc.head.append(style);
    image = '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 760 380"><foreignObject width="760" height="380">' +
      xml.serializeToString(doc.documentElement) + '</foreignObject></svg>';
  }
  return 'data:image/svg+xml;charset=UTF-8,' + encodeURIComponent(image);
}

// 从文稿前几行选取排版片段。卡片仍是一个按钮，行内只保留强调、删除线和代码等非交互格式。
function manuscriptSample(blocks) {
  return blocks.slice(0, 3).map(el => {
    const prefix = el.matches('li') ? '• ' : '';
    const text = DOMPurify.sanitize(el.innerHTML, {
      ALLOWED_TAGS:['strong','b','em','i','code','del','br'], ALLOWED_ATTR:[], ALLOW_DATA_ATTR:false, ALLOW_ARIA_ATTR:false
    });
    if (el.matches('h1,h2,h3')) return '<b>' + text + '</b>';
    return prefix + text;
  }).join('<br>');
}
function artifactPreview(a) {
  const cached = artifactPreviews.get(a.id);
  if (cached?.version === a.version) return cached;
  const source = a.content ? a : roomData?.artifacts.find(v => v.id === a.id && v.version === a.version && v.content);
  if (!source) return null;
  const html = source.format === 'html';
  const doc = html ? document.implementation.createHTMLDocument() : artifactMarkup(source).content;
  if (html) doc.documentElement.innerHTML = source.content;
  const description = doc.querySelector('meta[name="description"]')?.content?.trim();
  const summary = html && doc.querySelector('meta[name="dropby:summary"]')?.content?.trim();
  const text = el => el.textContent.replace(/\s+/g,' ').trim();
  const blocks = [...doc.querySelectorAll('p,li,figcaption,h1,h2,h3,pre')].filter(el =>
    !el.closest('nav,[hidden],svg') && !el.querySelector('p,li') && text(el) && text(el) !== displayTitle(a.title)
  );
  const excerpt = description || (blocks.length && text(blocks[0])) || '';
  const sample = html ? escapeHTML(excerpt) : manuscriptSample(blocks) || escapeHTML(excerpt);
  const cover = html ? webThumbnail(doc) : artifactImage(doc);
  const preview = {version:a.version, excerpt, sample, cover, summary, app:isAppPage(source)};
  // 连续编辑时只缓存这个作品刚用过的预览，不把各版的首屏图全部留在内存里。
  artifactPreviews.set(a.id, preview);
  return preview;
}
// 优先用作品自己的图片。没有配图时按作品编号稳定选一张装帧图，改名和修订都不会换封面。
// 只查对应版次的预览，不借用同名作品或新版正文里的图片。
const jacketArt = ['friend-shore.webp','journal/match.jpg','journal/sequel.jpg','journal/umbrella.jpg','daylight.webp'];
function artifactCover(a, preview = artifactPreview(a)) {
  if (preview?.cover) return preview.cover;
  let seed = 0;
  for (const char of a.id) seed = (seed * 31 + char.codePointAt(0)) >>> 0;
  return '/assets/' + jacketArt[seed % jacketArt.length];
}
function coverImage(a, preview) {
  return `<img loading="lazy" data-shared-cover class="artifact-cover" src="${escapeHTML(artifactCover(a,preview))}" alt="">`;
}
function cardNote(preview) {
  const summary = preview?.summary ? `<span class="artifact-summary" data-summary="${escapeHTML(preview.summary)}"></span>` : '';
  return summary + (preview?.sample ? `<span class="artifact-excerpt">${preview.sample}</span>` : '');
}
function cardKind(html, app) {
  if (app) return icon('external-link') + '互动应用';
  return html ? icon('external-link') + '网页作品' : icon('notebook') + '文稿';
}
function artifactCard(shared) {
  // 展示选择属于这一次发送。原稿和普通卡片一样跟随当前聊天里的作品版本。
  const a = roomData?.artifacts.find(v => v.id === shared.id) || shared;
  if (shared.inline && a.format === 'html') return inlineArtifact(a);
  const preview = artifactPreview(a), html = a.format === 'html';
  return `<button type="button" class="artifact-card ${html ? 'web-card' : 'paper-card'}" data-action="artifact" data-id="${escapeHTML(a.id)}" data-version="${a.version}" ${preview ? '' : 'data-needs-preview'}>
    ${coverImage(a,preview)}
    <span class="artifact-card-copy">
      <span class="artifact-kind">${cardKind(html,preview?.app)}</span>
      <strong data-shared-title>${escapeHTML(a.title)}</strong>
      <span class="artifact-note">${cardNote(preview)}</span>
      <span class="artifact-read">${html ? '打开作品' : '展开阅读'}${icon('chevron-right')}</span>
    </span>
  </button>`;
}
// 保存、异步取回历史内容时均只替换预览区域，保留焦点和“正在阅读”节点。
function refreshArtifactCard(button, a) {
  const preview = artifactPreview(a), html = a.format === 'html';
  button.dataset.version = a.version;
  button.removeAttribute('data-needs-preview');
  button.classList.toggle('web-card', html);
  button.classList.toggle('paper-card', !html);
  button.querySelector('.artifact-kind').innerHTML = cardKind(html,preview?.app);
  button.querySelector('.artifact-note').innerHTML = cardNote(preview);
  const cover = button.querySelector('[data-shared-cover]');
  if (!cover) button.insertAdjacentHTML('afterbegin',coverImage(a,preview));
  else {
    const src = artifactCover(a,preview);
    if (cover.getAttribute('src') !== src) cover.src = src;
  }
  if (preview?.summary) refreshAppSummary(button);
}
async function fillArtifactPreview(button) {
  const {id, version} = button.dataset;
  const key = selected + ':' + id;
  let pending = fetchingPreviews.get(key);
  if (!pending) {
    pending = readVersions(selected, id).finally(() => fetchingPreviews.delete(key));
    fetchingPreviews.set(key,pending);
  }
  try {
    const a = (await pending).find(v => v.version === Number(version));
    if (a && button.isConnected && button.dataset.version === version) refreshArtifactCard(button, a);
  } catch { /* 标题仍可打开；用户打开时通过正常的读取路径重试。 */ }
}
const cardVisibility = new IntersectionObserver(entries => {
  for (const {target, isIntersecting} of entries) if (isIntersecting && target.isConnected) {
    cardVisibility.unobserve(target);
    if (target.hasAttribute('data-needs-preview')) void fillArtifactPreview(target);
    else refreshAppSummary(target);
  }
});
function observeArtifactCards() {
  cardVisibility.disconnect();
  const active = new Set();
  document.querySelectorAll('.message-artifacts .artifact-card').forEach(button => {
    active.add(button.dataset.id);
    if (button.hasAttribute('data-needs-preview') || button.querySelector('[data-summary]')) cardVisibility.observe(button);
  });
  for (const id of artifactPreviews.keys()) if (!active.has(id)) artifactPreviews.delete(id);
}
// 少数网页含有 XML 无法表示的属性。此时让原文摘录和打开入口接替损坏的缩略图。
document.addEventListener('error', event => {
  if (event.target.matches?.('.artifact-card img[data-shared-cover]')) event.target.remove();
}, true);
function findOriginButton(origin, fromList) {
  if (!origin || origin.room !== selected) return null;
  const scope = fromList ? $('panel-content') : $('message-' + origin.message);
  if (!scope) return null;
  if (origin.quoted) return scope.querySelector('[data-action="open-artifact-quote"]');
  const cards = [...scope.querySelectorAll('.artifact-card,.inline-open')].filter(el => el.dataset.id === origin.id);
  return cards.find(el => Number(el.dataset.version) === origin.version) || cards[0];
}
function renderArtifact(index = 0, quote) {
  const a = currentVersions[index]; if (!a) return;
  rememberReading();
  if (typeof quote?.instance === 'string' && isAppPage(a)) selectAppSlot(selected,a.id,quote.instance);
  currentArtifactIndex = index; pickedPassage = null; pickingPassage = false;
  const html = a.format === 'html';
  // 网页保留同一个 iframe。供选句的正文取自保存时的静态文字，切换标签不重载作品。
  let prose;
  if (html) {
    const template = artifactMarkup(a);
    template.content.querySelectorAll('title,head,button,form').forEach(el => el.remove());
    prose = renderProse(template.innerHTML,['div','section','article','main','figcaption']);
  } else prose = media.markdown(a.content);
  const reading = `<article id="artifact-quote-text" class="artifact-content">${prose}</article>`;
  const content = html ? `<div id="artifact-preview-pane"><iframe class="artifact-preview" title="${escapeHTML(a.title)}" src="${escapeHTML(appPreviewURL(a))}"></iframe></div><div id="artifact-reading-pane" hidden>${reading}</div>` : reading;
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
function quoteTitle(q) {
  return escapeHTML(q.title) + (q.instance ? ' · ' + escapeHTML(q.instance) : '');
}
function artifactQuoteButton(message) {
  const q = message.artifact_quote;
  if (!q) return '';
  return `<button class="quote artifact-quote" type="button" data-action="open-artifact-quote" data-id="${escapeHTML(message.id)}"><strong><span data-shared-title>${quoteTitle(q)}</span> · 第 ${q.version} 版</strong><span>${q.annotation?'网页标注 · '+q.annotation.marks.length+' 处':escapeHTML(q.text || '查看这篇作品')}</span></button>`;
}
function renderArtifactDraft() {
  const el = $('artifact-quote-draft'), q = artifactQuoteDraft;
  el.hidden = !q;
  el.innerHTML = q ? `${q.snapshot?'<button type="button" class="mark-thumb" aria-label="查看标注"><img alt="" src="'+q.snapshot.url+'"></button>':''}<div><strong>${q.annotation?'网页标注 · '+q.annotation.marks.length+' 处 · ':''}${quoteTitle(q)}</strong>${q.text ? `<span>${escapeHTML(q.text)}</span>` : ''}</div><button type="button" class="icon-button" data-action="clear-artifact-quote" aria-label="移除作品引用">${icon('x')}</button>` : '';
}
function updateReadingActions() {
  shell.classList.toggle("picking-quote",pickingPassage);
  voiceUI.refreshSelection();
  const actions = $('artifact-reading-actions');
  actions.querySelector('[data-action="continue-artifact"]').textContent = pickedPassage ? '引用这段' : activePage && isAppPage(activePage) ? '聊这个应用' : '聊这篇';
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
  if (isAppPage(a)) artifactQuoteDraft.instance = chosenSlot(selected,a.id);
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
