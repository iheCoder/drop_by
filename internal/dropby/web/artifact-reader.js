'use strict';

const artifactPreviews = new Map(), fetchingPreviews = new Map();
let readerOrigin = null, pickedPassage = null, pickingPassage = false;
const narrowReader = matchMedia('(max-width:960px)');
function syncReaderBackground() {
  const app = document.querySelector('.app');
  const covered = panelView.startsWith('artifact:') && (narrowReader.matches || app.classList.contains('artifact-expanded'));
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
  // 卡面只复用作品自己提供、宿主页已有权展示的静态图片。网页其余内容仍在原沙箱里。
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
  return `<span class="artifact-card-copy"><span class="artifact-kind">${icon(a.format === 'html' ? 'external-link' : 'notebook')}${a.format === 'html' ? '网页作品' : '文稿'}<i></i>第 ${a.version} 版</span><strong data-shared-title>${escapeHTML(a.title)}</strong>${preview?.excerpt ? `<span class="artifact-excerpt">${escapeHTML(preview.excerpt)}</span>` : ''}<span class="artifact-read">${a.format === 'html' ? '打开作品' : '展开阅读'} ${icon('chevron-right')}</span></span>${coverImage(preview)}`;
}
function artifactCard(a) {
  const preview = artifactPreview(a);
  return `<button type="button" class="artifact-card" data-action="artifact" data-id="${escapeHTML(a.id)}" data-version="${a.version}" ${preview ? '' : 'data-needs-preview'}>${cardContents(a,preview)}</button>`;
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
    if (!a || !button.isConnected) return;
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
function showArtifacts() {
  if (!roomData) return;
  const entries = roomData.artifacts.map(a => `<div class="artifact-list-entry">${artifactCard(a)}<p>${escapeHTML(authorName(a.member_id))} · ${dateLabel(a.created_at)} ${timeLabel(a.created_at)}</p></div>`);
  showPanel('一起留下的东西', '', entries.join('') || '<p class="empty-note">这段聊天里还没有保存的成果。</p>', 'artifacts');
  $('panel-content').dataset.artifactListSignature = JSON.stringify(roomData.artifacts.map(a => [a.id,a.version,a.title]));
  observeArtifactCards();
}
function findOriginButton(origin, fromList) {
  if (!origin || origin.room !== selected) return null;
  const scope = fromList ? $('panel-content') : $('message-' + origin.message);
  if (!scope) return null;
  if (origin.quoted) return scope.querySelector('[data-action="open-artifact-quote"]');
  const cards = [...scope.querySelectorAll('.artifact-card')].filter(el => el.dataset.id === origin.id);
  return cards.find(el => Number(el.dataset.version) === origin.version) || cards[0];
}
async function openArtifact(id, version, trigger, quote) {
  const room = selected, switching = panelView === 'artifact:' + id && trigger.id === 'artifact-new-version';
  if (!switching) {
    readerOrigin = {room,id,version,quoted:!!quote,message:trigger.closest('.message')?.dataset.messageId,
      list:!!trigger.closest('#panel-content'), listTop:$('panel-content').scrollTop, chatTop:$('chat-body').scrollTop,
      viewportTop:trigger.getBoundingClientRect().top};
  }
  const summary = roomData?.artifacts.find(a => a.id === id && (!version || a.version === version))
    || messages.flatMap(m => m.artifacts || []).find(a => a.id === id && a.version === version);
  const title = summary?.title || quote?.title || trigger.querySelector('[data-shared-title]')?.textContent || '打开成果';
  currentVersions = []; artifactMode = quote?.text && summary?.format === 'html' ? 'reading' : 'preview';
  transitionCard(trigger, () => {
    showPanel(title,'', `${summary ? coverImage(artifactPreview(summary)) : ''}<p class="empty-note" role="status">正在读取这一版…</p>`,'artifact:' + id);
    $('panel-content').scrollTop = 0;
    $('panel-title').focus({preventScroll:true});
  }, () => $('inspector'));
  const request = panelRequest;
  try {
    const data = await (fetchingPreviews.get(id) || api('/api/artifacts/' + encodeURIComponent(id)).then(d => d.versions));
    if (request !== panelRequest || room !== selected) return;
    currentVersions = data || [];
    const index = version ? currentVersions.findIndex(a => a.version === version) : 0;
    if (!currentVersions[index]) throw new Error('这条消息分享的版本暂时无法读取。');
    if (quote?.text && currentVersions[index].format === 'html') artifactMode = 'reading';
    renderArtifact(index,quote);
  } catch (error) {
    if (request === panelRequest && room === selected) $('panel-content').innerHTML = `<p class="empty-note" role="status">${escapeHTML(error.message)}</p>`;
  }
}
function leaveArtifact(toDraft, restoreFocus = true) {
  const origin = readerOrigin;
  const fromList = origin?.list && !toDraft;
  let target;
  transitionCard($('inspector'), () => {
    if (fromList) { showArtifacts(); $('panel-content').scrollTop = origin.listTop; }
    else closePanel();
    if (origin?.room === selected) {
      const body = $('chat-body');
      body.scrollTop = origin.chatTop;
      target = findOriginButton(origin,fromList);
      if (target && !fromList) body.scrollTop += target.getBoundingClientRect().top - origin.viewportTop;
    }
    if (restoreFocus || toDraft) (toDraft ? $('message-input') : target || (fromList ? $('panel-title') : $('message-input'))).focus({preventScroll:true});
  }, () => target);
}

function renderArtifact(index = 0, quote) {
  const a = currentVersions[index]; if (!a) return;
  currentArtifactIndex = index; pickedPassage = null; pickingPassage = false;
  const html = a.format === 'html', base = '/api/artifacts/' + encodeURIComponent(a.id);
  const tabs = html ? `<div class="artifact-tabs" role="tablist" aria-label="成果查看方式">${[['preview','预览'],['reading','正文'],['source','源代码']].map(([name,label]) => `<button id="artifact-${name}-tab" role="tab" data-action="artifact-tab" data-mode="${name}" aria-controls="artifact-${name}-pane">${label}</button>`).join('')}</div>` : '';
  // 网页保留单个运行中的沙箱。供选句的正文取自保存时的静态文字，切换标签不重载作品。
  let prose;
  if (html) {
    const template = artifactMarkup(a);
    template.content.querySelectorAll('title,head,button,form').forEach(el => el.remove());
    prose = renderProse(template.innerHTML,['div','section','article','main','figcaption']);
  } else prose = richText(a.content);
  const reading = `<article id="artifact-quote-text" class="artifact-content">${prose}</article>`;
  const content = html ? `<div id="artifact-preview-pane" role="tabpanel" aria-labelledby="artifact-preview-tab"><iframe class="artifact-preview" title="${escapeHTML(a.title)} · 第 ${a.version} 版预览" src="${base}/preview?version=${a.version}" sandbox="allow-scripts" referrerpolicy="no-referrer"></iframe><p class="artifact-preview-note">预览中的修改不会自动保存。</p></div><div id="artifact-reading-pane" role="tabpanel" aria-labelledby="artifact-reading-tab" hidden>${reading}</div><div id="artifact-source-pane" role="tabpanel" aria-labelledby="artifact-source-tab" hidden><button class="quiet" data-action="copy-artifact">复制源代码</button><pre class="artifact-source"><code>${escapeHTML(a.content)}</code></pre></div>` : reading;
  const versions = currentVersions.length > 1 ? `<details class="version-menu"><summary id="version-trigger" aria-label="选择成果版本">第 ${a.version} 版 ${icon('chevron-down')}</summary><div class="version-options" role="group" aria-label="已保存的版本">${currentVersions.map((v,i) => `<button data-action="artifact-version" data-index="${i}" aria-pressed="${i===index}"><span>${icon(i === index ? 'check' : 'notebook')}<strong>第 ${v.version} 版${i === 0 ? ' · 最新' : ''}</strong></span><time>${dateLabel(v.created_at)} ${timeLabel(v.created_at)}</time></button>`).join('')}</div></details>` : `<span class="single-version">第 ${a.version} 版</span>`;
  showPanel(a.title,'',`${coverImage(artifactPreview(a))}<div class="artifact-meta"><button class="quiet" data-action="artifacts">${icon('arrow-left')}成果</button><span>${escapeHTML(authorName(a.member_id))} · ${dateLabel(a.created_at)}</span></div><div class="artifact-toolbar">${versions}${tabs}<span class="toolbar-spacer"></span><a class="artifact-download" href="${base}/download?version=${a.version}" download aria-label="下载第 ${a.version} 版">${icon('arrow-down')}<span>下载</span></a><button class="icon-button artifact-expand" data-action="expand-artifact" aria-label="展开预览" aria-pressed="${document.querySelector('.app').classList.contains('artifact-expanded')}">${icon('expand')}</button></div><button id="artifact-new-version" class="artifact-update" data-action="artifact" data-id="${escapeHTML(a.id)}" hidden></button>${content}`,'artifact:' + a.id);
  $('panel-content').scrollTop = 0;
  $('artifact-reading-actions').hidden = false;
  const readable = !!$('artifact-quote-text').textContent.trim();
  $('artifact-reading-actions').querySelector('[data-action="pick-artifact-quote"]').hidden = !readable;
  if (html) {
    $('artifact-reading-tab').hidden = !readable;
    selectArtifactTab(!readable && artifactMode === 'reading' ? 'preview' : artifactMode);
  }
  updateReadingActions();
  if (quote?.text) highlightPassage(quote);
}
function selectArtifactTab(mode) {
  artifactMode = mode;
  for (const name of ['preview','reading','source']) {
    const tab = $('artifact-' + name + '-tab'), pane = $('artifact-' + name + '-pane');
    if (!tab || !pane) return;
    const active = name === mode;
    tab.setAttribute('aria-selected',String(active)); tab.tabIndex = active ? 0 : -1; pane.hidden = !active;
  }
  if (mode !== 'reading') { clearPickedPassage(); updateReadingActions(); }
}
function artifactQuoteButton(message) {
  const q = message.artifact_quote;
  if (!q) return '';
  return `<button class="quote artifact-quote" type="button" data-action="open-artifact-quote" data-id="${escapeHTML(message.id)}"><strong><span data-shared-title>${escapeHTML(q.title)}</span> · 第 ${q.version} 版</strong><span>${escapeHTML(q.text || '查看这篇作品')}</span></button>`;
}
function renderArtifactDraft() {
  const el = $('artifact-quote-draft'), q = artifactQuoteDraft;
  el.hidden = !q;
  el.innerHTML = q ? `<div><strong>${escapeHTML(q.title)} · 第 ${q.version} 版</strong>${q.text ? `<span>${escapeHTML(q.text)}</span>` : ''}</div><button type="button" class="icon-button" data-action="clear-artifact-quote" aria-label="移除作品引用">${icon('x')}</button>` : '';
}
function updateReadingActions() {
  const actions = $('artifact-reading-actions');
  actions.querySelector('[data-action="continue-artifact"]').textContent = pickedPassage ? '聊这句' : '聊这篇';
  actions.querySelector('[data-action="pick-artifact-quote"]').setAttribute('aria-pressed',String(pickingPassage));
  actions.querySelector('[data-action="pick-artifact-quote"]').textContent = pickingPassage || pickedPassage ? '取消选句' : '选句聊聊';
  $('reading-selection').textContent = pickedPassage ? '“' + pickedPassage.text + '”' : pickingPassage ? '轻点一段，或拖选想聊的原文。' : '';
}
function clearPickedPassage() {
  pickedPassage = null; pickingPassage = false;
  const root = $('artifact-quote-text'); if (!root) return;
  root.classList.remove('picking');
  root.querySelectorAll('[data-pick-block]').forEach(el => { el.removeAttribute('data-pick-block'); el.removeAttribute('tabindex'); el.classList.remove('picked'); });
}
function toggleArtifactPicking() {
  const root = $('artifact-quote-text'); if (!root) return;
  if (pickingPassage || pickedPassage) {
    clearPickedPassage(); window.getSelection()?.removeAllRanges(); updateReadingActions(); return;
  }
  if ($('artifact-reading-tab')) selectArtifactTab('reading');
  pickingPassage = true;
  root.classList.add('picking');
  const blocks = [...root.querySelectorAll(passageBlocks)].filter(el => el.textContent.trim() && !el.querySelector(passageBlocks));
  for (const el of blocks) { el.dataset.pickBlock = ''; el.tabIndex = 0; }
  updateReadingActions();
}
function pickRange(range) {
  const root = $('artifact-quote-text');
  if (!root || !root.contains(range.startContainer) || !root.contains(range.endContainer)) return;
  const raw = range.toString(), text = raw.trim();
  if (!text) return;
  // Range 和 JS 字符串都按 UTF-16 计数。记录前缀长度，让相同句子出现两次时也能回到所选的那一次。
  const prefix = document.createRange(); prefix.selectNodeContents(root); prefix.setEnd(range.startContainer,range.startOffset);
  pickedPassage = {text,start:prefix.toString().length + raw.length - raw.trimStart().length};
  updateReadingActions();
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
  const a = currentVersions[currentArtifactIndex]; if (!a) return;
  artifactQuoteDraft = {artifact_id:a.id,version:a.version,title:a.title,...(pickedPassage || {})};
  leaveArtifact(true); renderReply(); sizeComposer(); rememberDraft();
}
function highlightPassage(q) {
  const root = $('artifact-quote-text'), all = root.textContent;
  let start = q.start || 0;
  if (all.slice(start,start + q.text.length) !== q.text) start = all.indexOf(q.text);
  if (start < 0) { $('reading-selection').textContent = '当时引用的原文：“' + q.text + '”'; return; }
  const end = start + q.text.length, walker = document.createTreeWalker(root,NodeFilter.SHOW_TEXT);
  const pieces = []; let offset = 0;
  for (let node = walker.nextNode(); node; node = walker.nextNode()) {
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
