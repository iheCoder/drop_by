'use strict';

// 阅读器只载入当前聊天能看到的记录。正文始终指向一篇作品，引用另外固定版次。
const readVersions = (room, id) =>
  api('/api/artifacts/' + encodeURIComponent(id) + '?room=' + encodeURIComponent(room)).then((d) => d.versions);
const editURL = (room, id) =>
  '/api/conversations/' + encodeURIComponent(room) + '/artifacts/' + encodeURIComponent(id);
const readerIcon = (name) =>
  `<svg class="folio-icon" aria-hidden="true"><use href="/reader-icons.svg#${name}"/></svg>`;
const inspector = $('inspector');
let editSession, readerTimer, webMarks;
const readerLibraries = new Map();
function readerLibrary(name) {
  if (!readerLibraries.has(name))
    readerLibraries.set(
      name,
      new Promise((resolve, reject) => {
        const tag = document.createElement('script');
        tag.src = '/vendor/' + name + '.min.js';
        tag.onload = resolve;
        tag.onerror = () => {
          readerLibraries.delete(name);
          reject(new Error('组件加载失败，请重试。'));
        };
        document.head.append(tag);
      })
    );
  return readerLibraries.get(name);
}

function readerToolbar(a) {
  const html = a.format === 'html',
    wide = shell.classList.contains('artifact-expanded');
  const control = (id, label, icon, extra = '', text = '') =>
    `<button id="${id}" aria-label="${label}" title="${label}" ${extra}>${readerIcon(icon)}${text}</button>`;
  const back = readerOrigin?.list ? '返回全部成果' : '返回聊天';
  topBar.insertAdjacentHTML(
    'afterbegin',
    `<div class="reader-controls">${control('leave-reader', back, 'arrow-left', 'data-action="close-panel"')}</div>`
  );
  topBar.insertAdjacentHTML(
    'beforeend',
    `<div class="reader-controls">
    ${html ? control('mark-web', '标注网页', 'scribble-loop', '', '标注') + control('read-web', '阅读正文', 'notebook') : ''}
    ${control('version-trigger', '编辑历史', 'clock-counter-clockwise')}
    <a id="save-copy" href="/api/artifacts/${encodeURIComponent(a.id)}/download?version=${a.version}" download aria-label="下载作品" title="下载作品">${readerIcon('download-simple')}</a>
    ${control('wide-reader', wide ? '返回分栏' : html ? '全屏预览' : '全屏阅读', wide ? 'arrows-in-simple' : 'arrows-out-simple', `class="artifact-expand" data-action="expand-artifact" aria-pressed="${wide}"`)}
    </div><div class="reader-progress"></div>`
  );
  $('version-trigger').onclick = showEditHistory;
  $('save-copy').onclick = async (e) => {
    const s = editSession;
    if (!s?.dirty && !s?.saving) return;
    e.preventDefault();
    await flushEdits(s);
    if (s === editSession && !s.error) $('save-copy').click();
  };
  if (html) {
    $('read-web').onclick = () => selectArtifactTab(artifactMode === 'preview' ? 'reading' : 'preview');
    $('mark-web').onclick = startMarking;
    const frame = pane.querySelector('iframe');
    // 外部播放器可能比网页本身晚很多才加载完，工具栏不能等整个 iframe 的 load 事件。
    let attached;
    function bindPage() {
      if (!frame.isConnected) return;
      const doc = frame.contentDocument;
      if (!doc || doc === attached) return;
      if (doc.URL === 'about:blank') {
        requestAnimationFrame(bindPage);
        return;
      }
      attached = doc;
      doc.addEventListener('pointermove', (e) => readerPointer(e.clientY));
      doc.addEventListener('pointerdown', (e) => {
        if (e.pointerType === 'touch') readerPointer(0);
      });
      doc.addEventListener('keydown', (e) => {
        if (e.key === 'Escape' && !dismissEditing() && shell.classList.contains('artifact-expanded')) toggleWide();
      });
    }
    frame.onload = bindPage;
    bindPage();
  }
}
function readerPointer(y) {
  clearTimeout(readerTimer);
  inspector.classList.toggle('tools-up', y < 85);
  inspector.classList.toggle('tools-down', y > inspector.clientHeight - 80);
  readerTimer = setTimeout(() => inspector.classList.remove('tools-up', 'tools-down'), 2100);
}
inspector.addEventListener('pointermove', (e) => readerPointer(e.clientY - inspector.getBoundingClientRect().top));
inspector.addEventListener('pointerleave', () => readerPointer(inspector.clientHeight / 2));
inspector.addEventListener('pointerdown', (e) => {
  if (e.pointerType === 'touch' && activePage) readerPointer(0);
});
$('revise-quote').onclick = () => {
  const input = $('message-input');
  // 群里沿用现有的 @ 选择器，用户可点选成员或自行改写，最后仍由用户发送。
  if (!input.value.trim()) {
    const group = roomData.conversation.kind === 'group';
    input.value = (group ? '@' : '') + '请直接修改这段原文。';
    if (group) {
      input.setSelectionRange(1, 1);
      showMentions();
    }
  }
  carryArtifactQuote();
};

function beginReading(a, quote) {
  const key = 'dropby-draft:' + selected + ':' + a.id;
  const s = (editSession = {
    key,
    room: selected,
    base: a,
    content: a.content,
    title: a.title,
    pinned: !!quote || currentArtifactIndex > 0,
  });
  inspector.insertAdjacentHTML('beforeend', '<div id="edit-status" role="status" hidden></div>');
  if (currentArtifactIndex > 0) {
    editStatus(
      '历史内容 · 第 ' + a.version + ' 版',
      ['返回当前', () => renderArtifact(0)],
      a.conversation_id === selected && ['恢复此版', () => restoreArtifact(a)]
    );
  } else if (a.conversation_id === selected) {
    const draft = JSON.parse(sessionStorage.getItem(key) || 'null');
    if (draft && (draft.content !== a.content || draft.title !== a.title)) {
      s.recover = draft;
      offerDraft(s, '有尚未保存的本地草稿');
    } else if (a.format === 'markdown') mapMarkdown(s);
  }
  if (matchMedia('(hover:none)').matches) readerPointer(0);
}
function endReading() {
  const s = editSession;
  s?.box?.blur();
  if (s?.dirty && !s.error) flushEdits(s);
  editSession = null;
  webMarks?.stop();
  clearTimeout(readerTimer);
  $('edit-status')?.remove();
  $('edit-history')?.remove();
  shell.classList.remove('web-preview', 'picking-quote', 'marking');
  inspector.classList.remove('tools-up', 'tools-down');
}
function dismissEditing() {
  if ($('edit-history')) {
    $('edit-history').remove();
    syncArtifact();
  } else if (webMarks) webMarks.stop();
  else if (editSession?.box) editSession.box.blur();
  else return false;
  return true;
}
function editStatus(label, ...actions) {
  const bar = $('edit-status');
  bar.replaceChildren(label);
  bar.hidden = !label;
  for (const entry of actions.filter(Boolean)) {
    const button = document.createElement('button');
    button.textContent = entry[0];
    button.onclick = entry[1];
    bar.append(button);
  }
}

// 版本只在主动查看时展开。网页直接打开当时的可交互页面，文稿按段落再逐字比较。
async function showEditHistory() {
  const s = editSession;
  if ($('edit-history')) return $('edit-history').remove();
  await flushEdits(s);
  if (s !== editSession || s.error || s.recover) return;
  try {
    const versions = await readVersions(s.room, s.base.id);
    if (s !== editSession || s.box || s.dirty || webMarks || $('edit-history')) return;
    currentVersions = versions;
    currentArtifactIndex = versions.findIndex((v) => v.version === s.base.version);
    const drawer = document.createElement('section');
    drawer.id = 'edit-history';
    drawer.innerHTML = `<header>编辑历史<button aria-label="关闭历史">${readerIcon('x')}</button></header>`;
    drawer.querySelector('button').onclick = () => {
      drawer.remove();
      syncArtifact();
    };
    inspector.append(drawer);
    for (const [i, v] of versions.entries()) {
      const row = document.createElement('section'),
        prev = versions[i + 1];
      row.innerHTML = `<strong>${escapeHTML(authorName(v.member_id))}</strong> · ${prev ? '修改' : '创建'}${v.format === 'html' ? '网页' : '文稿'}
        <time>${dateLabel(v.created_at)} ${timeLabel(v.created_at)} · 第 ${v.version} 版</time>
        <p>${escapeHTML(v.title)}</p>
        <button data-action="artifact-version" data-index="${i}">${i ? '查看此版' : '打开当前作品'}</button>`;
      if (i && v.conversation_id === s.room) {
        const restore = document.createElement('button');
        restore.textContent = '恢复到此时';
        restore.onclick = () => restoreArtifact(v);
        row.append(restore);
      }
      drawer.append(row);
      if (prev?.format === 'markdown' && v.format === 'markdown' && prev.content !== v.content) {
        const changes = document.createElement('details');
        changes.innerHTML = '<summary>查看改动</summary>';
        changes.ontoggle = async () => {
          if (!changes.open || changes.childElementCount > 1) return;
          try {
            await readerLibrary('diff');
            const lines = Diff.diffLines(prev.content, v.content);
            for (let j = 0; j < lines.length; j++) {
              const l = lines[j];
              if (!l.added && !l.removed) continue;
              const block = document.createElement('div');
              const parts =
                l.removed && lines[j + 1]?.added
                  ? Diff.diffChars(l.value, lines[++j].value, { timeout: 150 }) || [l, lines[j]]
                  : [l];
              for (const part of parts) {
                const node = document.createElement(part.added ? 'ins' : part.removed ? 'del' : 'span');
                node.textContent = part.value;
                block.append(node);
              }
              changes.append(block);
            }
          } catch (e) {
            toast(e.message);
          }
        };
        row.querySelector('button').before(changes);
      }
    }
    drawer.querySelector('button').focus({ preventScroll: true });
  } catch (e) {
    toast(e.message);
  }
}
async function restoreArtifact(v) {
  const s = editSession;
  if (s.restoring || s.dirty || s.box || s.saving) return;
  s.restoring = true;
  try {
    const next = await post(editURL(s.room, v.id), {
      base_version: currentVersions[0].version,
      restore_version: v.version,
    });
    if (s !== editSession) return;
    if (next.version > currentVersions[0].version) currentVersions.unshift(next);
    renderArtifact(0);
    toast('已恢复，之前的修改仍在编辑历史中。');
  } catch (e) {
    toast(e.message);
  } finally {
    s.restoring = false;
  }
}

// 实时推送只在阅读当前作品时跟随。正在写、圈选、看旧引用时不打断当前操作。
async function syncArtifact() {
  const s = editSession;
  const latest = roomData?.artifacts.find((v) => v.id === activePage?.id);
  const busy = () =>
    !s ||
    s !== editSession ||
    s.restoring ||
    s.box ||
    s.dirty ||
    s.saving ||
    s.recover ||
    webMarks ||
    $('edit-history') ||
    pickedPassage ||
    pickingPassage;
  if (busy() || !latest || latest.version <= s.base.version || s.fetching || currentArtifactIndex) return;
  if (s.pinned) {
    editStatus('作品有新修改', [
      '查看最新',
      () => {
        s.pinned = false;
        syncArtifact();
      },
    ]);
    return;
  }
  s.fetching = true;
  try {
    const versions = await readVersions(s.room, s.base.id);
    if (busy() || versions[0]?.version <= s.base.version) return;
    const top = pane.scrollTop,
      web = pane.querySelector('iframe')?.contentDocument?.scrollingElement?.scrollTop;
    const prev = s.base;
    currentVersions = versions;
    renderArtifact(0);
    pane.scrollTop = top;
    if (web)
      pane
        .querySelector('iframe')
        ?.addEventListener('load', (e) => e.target.contentDocument?.scrollingElement?.scrollTo(0, web));
    const updated = editSession;
    editStatus(authorName(activePage.member_id) + ' 已修改作品', ['撤销', () => restoreArtifact(prev)]);
    setTimeout(() => {
      if (editSession === updated && $('edit-status').textContent.endsWith('撤销')) editStatus('');
    }, 6000);
  } catch (e) {
    toast(e.message);
  } finally {
    s.fetching = false;
  }
}

// 使用与预览相同的分词器。原文切片保留块间空行、链接定义和 CRLF，
// 永远不把播放器或浏览器生成的标签反向序列化为 Markdown。
function mapMarkdown(s, root = pane.querySelector('.markdown')) {
  const title = $('story-heading');
  // 记录换行规范化前的下标，避免混合换行的旧稿发生偏移。
  const offsets = [];
  let shift = 0;
  const source = s.content.replace(/\r\n?/g, (match, index) => {
    if (match.length === 2) offsets.push(index - offsets.length);
    return '\n';
  });
  const offset = (n) => {
    while (shift < offsets.length && offsets[shift] < n) shift++;
    return n + shift;
  };
  const tokens = marked
    .lexer(source, { gfm: true, breaks: true })
    .filter((t) => t.type !== 'space' && t.type !== 'def');
  const pieces = [];
  let pos = 0;
  for (const token of tokens) {
    const raw = token.raw.replace(/\n+$/, '');
    const start = source.indexOf(raw, pos);
    if (start < 0) break;
    pos = start + raw.length;
    pieces.push({ start: offset(start), end: offset(pos) });
  }
  for (const node of root.childNodes) node.beforeMount = node.outerHTML ?? node.data;
  const blocks = [...root.children];
  if (!blocks.length) {
    const empty = document.createElement('p');
    empty.textContent = '点击继续写作';
    root.append(empty);
    blocks.push(empty);
  }
  const bind = (el, part) => {
    el.tabIndex = 0;
    el.classList.add('editable-block');
    el.partRange = part;
  };
  const aligned = blocks.length === tokens.length && pieces.length === tokens.length;
  blocks.forEach((el, i) => bind(el, aligned ? pieces[i] : { start: 0, end: s.content.length }));
  bind(title, { title: true, heading: aligned && blocks[0].hidden ? pieces[0] : null });
}
function repaintMarkdown(s) {
  const old = pane.querySelector('.markdown');
  const template = document.createElement('template');
  template.innerHTML = media.markdown(s.content);
  const root = template.content.firstElementChild;
  $('story-heading').textContent = $('panel-title').textContent = displayTitle(s.title);
  const first = root.firstElementChild;
  if (first?.matches('h1,h2') && displayTitle(first.textContent.trim()) === displayTitle(s.title))
    first.hidden = true;
  mapMarkdown(s, root);
  // 失焦发生在下一次点击的按下和松开之间。只更新有变化的中间部分，
  // 保留下个点击目标和未改动的播放器，且更新其在新稿中的字符位置。
  function keep(a, b) {
    if (!a || !b || a.beforeMount === undefined || a.beforeMount !== b.beforeMount) return false;
    if (b.partRange) a.partRange = b.partRange;
    b.remove();
    return true;
  }
  const children = [...old.childNodes];
  let start = 0,
    end = children.length;
  while (start < end && keep(children[start], root.firstChild)) start++;
  while (start < end && keep(children[end - 1], root.lastChild)) end--;
  for (let i = start; i < end; i++) children[i].remove();
  media.mount(root);
  for (const node of [...root.childNodes]) old.insertBefore(node, children[end] || null);
  updateProgress();
}
function openBlock(el, event) {
  const s = editSession;
  if (
    !s ||
    s.box ||
    s.recover ||
    $('edit-history') ||
    pickingPassage ||
    !getSelection().isCollapsed ||
    event.target.closest('a,button,.media-ui,input,video,audio,textarea')
  )
    return;
  const part = el.partRange,
    original = s.content,
    originalTitle = s.title;
  const raw = part.title ? originalTitle : original.slice(part.start, part.end);
  // 以点击处前面的可见字符定位光标，跳过井号、强调等语法。
  let cursor = 0;
  const caret = event.type === 'click' && document.caretPositionFromPoint?.(event.clientX, event.clientY);
  if (caret && el.contains(caret.offsetNode)) {
    const r = document.createRange();
    r.selectNodeContents(el);
    r.setEnd(caret.offsetNode, caret.offset);
    for (const ch of r.toString()) {
      const i = raw.indexOf(ch, cursor);
      if (i >= 0) cursor = i + ch.length;
    }
  }
  const box = (s.box = document.createElement('textarea'));
  box.rows = 1;
  box.spellcheck = false;
  box.className = 'block-editor';
  box.ariaLabel = part.title ? '编辑标题' : '编辑 Markdown';
  box.value = raw;
  const style = getComputedStyle(el);
  box.style.fontFamily = style.fontFamily;
  box.style.fontWeight = style.fontWeight;
  box.style.fontSize = style.fontSize;
  box.style.lineHeight = style.lineHeight;
  box.style.marginBlock = style.marginTop + ' ' + style.marginBottom;
  el.hidden = true;
  el.before(box);
  function fit() {
    box.style.height = 'auto';
    box.style.height = box.scrollHeight + 'px';
  }
  fit();
  box.focus({ preventScroll: true });
  box.setSelectionRange(cursor, cursor);
  let lastWidth = box.clientWidth;
  const resize = new ResizeObserver(() => {
    if (box.isConnected && box.clientWidth !== lastWidth) {
      lastWidth = box.clientWidth;
      fit();
    }
  });
  resize.observe(box);
  box.oninput = (input) => {
    fit();
    const rawText = original.includes('\r\n') ? box.value.replace(/\n/g, '\r\n') : box.value;
    if (part.title) {
      s.title = box.value;
      if (part.heading) {
        const { start, end } = part.heading;
        const heading = original.slice(start, end);
        s.content =
          original.slice(0, start) +
          (heading.includes(originalTitle) ? heading.replace(originalTitle, () => s.title) : '# ' + s.title) +
          original.slice(end);
      }
    } else s.content = original.slice(0, part.start) + rawText + original.slice(part.end);
    s.dirty = true;
    rememberEdit(s);
    clearTimeout(s.timer);
    if (!s.error && !input.isComposing) s.timer = setTimeout(() => flushEdits(s), 950);
  };
  box.onblur = () => {
    resize.disconnect();
    s.box = null;
    if (s !== editSession) return;
    // 先恢复预览再等保存结果，连续点下一段时不必等网络。
    el.hidden = false;
    box.remove();
    if (s.content !== original || s.title !== originalTitle) repaintMarkdown(s);
    if (!s.error) flushEdits(s).then(syncArtifact);
  };
  box.onkeydown = (e) => {
    if (!e.isComposing && e.key === 'Enter' && (part.title || e.metaKey || e.ctrlKey)) {
      e.preventDefault();
      box.blur();
    }
  };
}
pane.addEventListener('click', (e) => {
  const block = e.target.closest('.editable-block');
  if (block) openBlock(block, e);
});
pane.addEventListener('keydown', (e) => {
  if (e.key === 'Enter' && e.target.matches('.editable-block')) {
    e.preventDefault();
    openBlock(e.target, e);
  }
});
function rememberEdit(s) {
  try {
    sessionStorage.setItem(
      s.key,
      JSON.stringify({ content: s.content, title: s.title, base_version: s.base.version })
    );
  } catch {
    toast('浏览器无法暂存草稿，请确认保存成功再离开。');
  }
}
function offerDraft(s, label) {
  editStatus(
    label,
    [
      '查看草稿',
      () => {
        const draft = s.recover || s;
        const copy = document.createElement('textarea');
        copy.readOnly = true;
        copy.value = draft.title + '\n\n' + draft.content;
        copy.ariaLabel = '未保存的草稿';
        copy.className = 'draft-copy';
        $('edit-status').append(copy);
        copy.select();
      },
    ],
    [
      '重试',
      () => {
        if (s.recover) {
          if (s.recover.base_version !== s.base.version) return toast('原稿已更新，请先复制草稿，再核对当前内容。');
          s.title = s.recover.title;
          s.content = s.recover.content;
          s.recover = null;
          s.dirty = true;
          repaintMarkdown(s);
        }
        s.error = null;
        flushEdits(s);
      },
    ],
    [
      '放弃草稿并刷新',
      async () => {
        if (!confirm('放弃本地未保存的内容，打开最新作品？')) return;
        try {
          const versions = await readVersions(s.room, s.base.id);
          if (editSession !== s) return;
          s.dirty = false;
          sessionStorage.removeItem(s.key);
          currentVersions = versions;
          renderArtifact(0);
        } catch (e) {
          toast(e.message);
        }
      },
    ]
  );
}
// 同一篇串行提交。请求飞行中继续键入，回执只推进依据版本，不用旧响应重绘输入框。
async function flushEdits(s) {
  clearTimeout(s.timer);
  if (s.saving) return s.saving;
  if (!s.dirty || s.error) return;
  s.saving = (async () => {
    while (s.dirty) {
      const payload = JSON.stringify({ content: s.content, title: s.title, base_version: s.base.version });
      try {
        const next = await api(editURL(s.room, s.base.id), {
          method: 'POST',
          body: payload,
          keepalive: new Blob([payload]).size < 64000,
        });
        s.base = next;
        s.dirty = s.content !== next.content || s.title !== next.title;
        if (editSession === s) {
          if (next.version > currentVersions[0].version) currentVersions.unshift(next);
          activePage = next;
          localStorage.setItem(readKey(next.id), String(next.version));
          $('save-copy').search = '?version=' + next.version;
          refreshBadges();
          if (s.dirty) rememberEdit(s);
          else {
            sessionStorage.removeItem(s.key);
            editStatus('已保存');
            setTimeout(() => {
              if (editSession === s && $('edit-status').textContent === '已保存') editStatus('');
            }, 1300);
          }
        } else if (!s.dirty && payload === sessionStorage.getItem(s.key)) sessionStorage.removeItem(s.key);
      } catch (e) {
        s.error = e;
        if (editSession === s) offerDraft(s, e.message);
        else toast('文稿未保存，重新打开可查看草稿。');
        break;
      }
    }
    s.saving = null;
  })();
  return s.saving;
}
window.addEventListener('pagehide', () => {
  if (editSession) flushEdits(editSession);
});
