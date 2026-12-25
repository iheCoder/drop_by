'use strict';

const userMemoryPath = '/api/profile/understanding';
const memoryDeskStorageKey = 'dropby.memory_desk.v1';

// 仍供白板等处格式化日期。
function memoryDate(value) {
  return value ? new Date(value).toLocaleString('zh-CN', { dateStyle: 'medium', timeStyle: 'short' }) : '';
}

function memoryShortDate(value) {
  if (!value) return '';
  const d = new Date(value);
  return d.toLocaleDateString('zh-CN', {
    year: d.getFullYear() === new Date().getFullYear() ? undefined : 'numeric',
    month: 'short',
    day: 'numeric'
  });
}

function memoryLocalTime(value) {
  if (!value) return '';
  const date = new Date(value);
  // datetime-local 使用浏览器所在时区，服务端保存带时区的时刻。
  return new Date(date.getTime() - date.getTimezoneOffset() * 60000).toISOString().slice(0, 16);
}

const memoryDesk = (() => {
  const CARD_W = 244;
  const CARD_H = 278;
  const SPARK_SVG = '<svg viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><path d="M12 2l2.1 6.3L20.4 10.4l-6.3 2.1L12 18.8l-2.1-6.3L3.6 10.4l6.3-2.1L12 2z"/></svg>';
  const JUMP_SVG = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M7 17L17 7M9 7h8v8"/></svg>';
  const NEAT_SVG = '<svg class="icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3" y="4" width="7" height="7" rx="1.5"/><rect x="14" y="4" width="7" height="7" rx="1.5"/><rect x="3" y="13" width="7" height="7" rx="1.5"/><rect x="14" y="13" width="7" height="7" rx="1.5"/></svg>';

  let dialog = null;
  let shell = null;
  let toastBox = null;
  let returnToAccount = false;
  let itemsById = new Map();
  let sourcesCache = new Map(); // id -> { revision, messages, parents, item, loading, error }
  let livePiles = [];
  let pastPiles = [];
  let showPast = false;
  let searchOpen = false;
  let searchQuery = '';
  let flipped = new Set();
  let topZ = 20;
  let forgettingId = null;
  let forgetAnimTimer = 0;
  let popPileId = null;
  let bloomCardId = null;
  let loading = false;
  let loadError = '';
  let sheetMode = null; // null | { kind: 'add' } | { kind: 'edit', id }
  let pendingDelete = null; // { item, pileId, pileIndex, posInPile, pileSnapshot, wasPast, timer }
  let deskToastTimer = null;

  function loadSavedLayout() {
    try {
      const raw = localStorage.getItem(memoryDeskStorageKey);
      const parsed = raw ? JSON.parse(raw) : null;
      if (parsed && typeof parsed === 'object') {
        return {
          live: Array.isArray(parsed.live) ? parsed.live : [],
          past: Array.isArray(parsed.past) ? parsed.past : []
        };
      }
    } catch { /* ignore corrupted local layout */ }
    return { live: [], past: [] };
  }

  function saveLayout() {
    try {
      const strip = list => list.map(p => ({
        id: p.id, cardIds: [...p.cardIds], x: Math.round(p.x), y: Math.round(p.y), r: Number(p.r.toFixed(2)), z: p.z
      }));
      localStorage.setItem(memoryDeskStorageKey, JSON.stringify({ live: strip(livePiles), past: strip(pastPiles) }));
    } catch { /* ignore storage quota */ }
  }

  function deskWidth() {
    return dialog?.querySelector('.md-desk')?.clientWidth || Math.min(1300, Math.max(760, window.innerWidth - 96));
  }

  function findFreeSlot(existing, width, index) {
    const gapX = 28;
    const gapY = 26;
    const cols = Math.max(1, Math.min(4, Math.floor((width - 56 + gapX) / (CARD_W + gapX))));
    const totalW = cols * CARD_W + (cols - 1) * gapX;
    const startX = Math.max(28, Math.round((width - totalW) / 2));
    for (let slot = 0; slot < Math.max(existing.length + 12, 24); slot++) {
      const col = slot % cols;
      const row = Math.floor(slot / cols);
      const cx = startX + col * (CARD_W + gapX);
      const cy = 26 + row * (CARD_H + gapY);
      const occupied = existing.some(p => Math.abs(p.x - cx) < 120 && Math.abs(p.y - cy) < 120);
      if (!occupied) {
        const tilts = [-2.1, 1.5, -1.4, 1.9, -1.7, 2.2, -0.9];
        return { x: cx, y: cy, r: tilts[(slot + index) % tilts.length] };
      }
    }
    return { x: 48 + (index % 3) * 40, y: 40 + (index % 4) * 32, r: 0 };
  }

  function reconcilePiles(saved, partitionItems, width) {
    const validIds = new Set(partitionItems.map(it => it.id));
    const placed = new Set();
    const result = [];
    const maxX = Math.max(320, width - CARD_W - 18);

    for (const raw of saved) {
      if (!raw || !Array.isArray(raw.cardIds)) continue;
      const kept = [];
      for (const id of raw.cardIds) {
        if (validIds.has(id) && !placed.has(id)) {
          kept.push(id);
          placed.add(id);
        }
      }
      if (!kept.length) continue;
      const x = Number.isFinite(raw.x) ? Math.max(12, Math.min(maxX, raw.x)) : 32;
      const y = Number.isFinite(raw.y) ? Math.max(12, raw.y) : 24;
      const r = Number.isFinite(raw.r) ? Math.max(-4, Math.min(4, raw.r)) : 0;
      const z = Number.isFinite(raw.z) ? raw.z : ++topZ;
      if (z > topZ) topZ = z;
      result.push({ id: raw.id || ('pile_' + kept[0]), cardIds: kept, x, y, r, z, fanned: false });
    }

    // 按出现顺序将新记忆放入空闲桌位。
    partitionItems.forEach((it, idx) => {
      if (placed.has(it.id)) return;
      const slot = findFreeSlot(result, width, idx);
      result.push({ id: 'pile_' + it.id, cardIds: [it.id], x: slot.x, y: slot.y, r: slot.r, z: ++topZ, fanned: false });
      placed.add(it.id);
    });
    return result;
  }

  function toneClass(item) {
    if (item.historical) return 'md-tone-past';
    if (item.kind === 'requested') return 'md-tone-requested';
    if (item.kind === 'inferred') return 'md-tone-inferred';
    return 'md-tone-stated';
  }

  function kindLabel(item) {
    if (item.historical) return '往日';
    if (item.kind === 'requested') return '约定';
    if (item.kind === 'inferred') return '推测';
    return '说过';
  }

  function currentPiles() { return showPast ? pastPiles : livePiles; }

  function matchesSearch(item) {
    const q = searchQuery.trim().toLowerCase();
    if (!q) return true;
    if ((item.body || '').toLowerCase().includes(q)) return true;
    if ((item.time_scope || '').toLowerCase().includes(q)) return true;
    const cached = sourcesCache.get(item.id);
    if (cached?.messages?.some(m => (m.body || '').toLowerCase().includes(q))) return true;
    return false;
  }

  function showDeskToast(message, undoLabel = '', onUndo = null) {
    if (!toastBox) return;
    toastBox.innerHTML = `<span>${escapeHTML(message)}</span>${undoLabel ? `<button type="button" data-md-undo>${escapeHTML(undoLabel)}</button>` : ''}`;
    toastBox.hidden = false;
    if (onUndo) {
      toastBox.querySelector('[data-md-undo]').onclick = () => {
        clearTimeout(deskToastTimer);
        toastBox.hidden = true;
        onUndo();
      };
    }
    clearTimeout(deskToastTimer);
    deskToastTimer = setTimeout(() => { toastBox.hidden = true; }, undoLabel ? 4600 : 2600);
  }

  function clearForgetAnim() {
    if (forgetAnimTimer) {
      clearTimeout(forgetAnimTimer);
      forgetAnimTimer = 0;
    }
    forgettingId = null;
  }

  // 待执行的遗忘在关闭或离开页面前立即提交，确保既可短暂撤销也不丢操作。
  async function flushPendingDelete(keepalive = false) {
    clearForgetAnim();
    if (!pendingDelete) return;
    const task = pendingDelete;
    pendingDelete = null;
    clearTimeout(task.timer);
    try {
      const res = await fetch(`${userMemoryPath}/${encodeURIComponent(task.item.id)}`, {
        method: 'DELETE',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ revision: task.item.revision }),
        keepalive
      });
      if (!res.ok && !keepalive) {
        const text = await res.text();
        let msg = text || res.statusText;
        try { msg = JSON.parse(text)?.error || msg; } catch { /* plain text */ }
        restoreDeletedTask(task);
        if (dialog?.open) showDeskToast(msg);
        else toast(msg);
      }
    } catch (err) {
      if (!keepalive) {
        restoreDeletedTask(task);
        const msg = err?.message || '移除失败，已放回桌面';
        if (dialog?.open) showDeskToast(msg);
        else toast(msg);
      }
    }
  }

  function restoreDeletedTask(task) {
    clearForgetAnim();
    itemsById.set(task.item.id, task.item);
    const list = task.wasPast ? pastPiles : livePiles;
    const existing = list.find(p => p.id === task.pileId);
    if (existing) {
      existing.cardIds.splice(Math.min(task.posInPile, existing.cardIds.length), 0, task.item.id);
      existing.z = ++topZ;
    } else {
      const clone = { ...task.pileSnapshot, cardIds: [task.item.id], z: ++topZ, fanned: false };
      list.splice(Math.min(task.pileIndex, list.length), 0, clone);
    }
    saveLayout();
    if (dialog?.open) render();
  }

  async function fetchItems() {
    loading = true;
    loadError = '';
    render();
    try {
      const items = await api(userMemoryPath);
      if (!dialog?.open) return;
      itemsById = new Map(items.map(it => [it.id, it]));
      const live = items.filter(it => !it.historical);
      const past = items.filter(it => it.historical);
      const saved = (livePiles.length || pastPiles.length)
        ? { live: livePiles, past: pastPiles }
        : loadSavedLayout();
      const width = deskWidth();
      livePiles = reconcilePiles(saved.live, live, width);
      pastPiles = reconcilePiles(saved.past, past, width);
      if (showPast && !pastPiles.length) showPast = false;
      saveLayout();
    } catch (err) {
      loadError = err.message || '读取记忆失败';
    } finally {
      loading = false;
      if (dialog?.open) {
        render();
        // 若有卡片在保存或刷新后仍处于背面且出处缓存已失效，自动补拉最新出处。
        for (const fid of [...flipped]) {
          const item = itemsById.get(fid);
          if (!item) flipped.delete(fid);
          else {
            const cached = sourcesCache.get(fid);
            if (!cached || cached.revision !== item.revision) ensureSources(fid);
          }
        }
      }
    }
  }

  function bindBackLinks(root) {
    if (!root) return;
    root.querySelectorAll('[data-md-parent]').forEach(btn => {
      btn.onclick = e => { e.stopPropagation(); focusCardById(btn.dataset.mdParent); };
    });
    root.querySelectorAll('[data-md-jump]').forEach(btn => {
      btn.onclick = async e => {
        e.stopPropagation();
        const roomId = btn.dataset.mdRoom;
        const msgId = btn.dataset.mdJump;
        await closeDesk(false);
        try {
          if (selected !== roomId && !await openRoom(roomId)) return;
          await jumpToMessage(msgId);
        } catch (err) { toast(err.message); }
      };
    });
  }

  function hydrateBackFace(id) {
    const item = itemsById.get(id);
    if (!item || !shell) return;
    shell.querySelectorAll(`[data-md-card="${CSS.escape(id)}"] .md-back-scroll`).forEach(box => {
      box.innerHTML = renderBackContent(item);
      bindBackLinks(box);
    });
  }

  async function ensureSources(id) {
    const item = itemsById.get(id);
    if (!item) return;
    const cached = sourcesCache.get(id);
    if (cached && cached.revision === item.revision && !cached.error) {
      hydrateBackFace(id);
      return;
    }
    sourcesCache.set(id, { revision: item.revision, loading: true, messages: [], parents: [], item });
    hydrateBackFace(id);
    try {
      const data = await api(`${userMemoryPath}/${encodeURIComponent(id)}/sources`);
      if (!dialog?.open) return;
      if (data.item) itemsById.set(id, data.item);
      sourcesCache.set(id, {
        revision: data.item?.revision ?? item.revision,
        loading: false,
        messages: data.messages || [],
        parents: data.parents || [],
        item: data.item || item
      });
    } catch (err) {
      sourcesCache.set(id, { revision: item.revision, loading: false, error: err.message || '读取依据失败', messages: [], parents: [], item });
    }
    if (dialog?.open) {
      hydrateBackFace(id);
      if (searchQuery.trim()) applySearchFilter();
    }
  }

  function flipCard(id) {
    const nowFlipped = !flipped.has(id);
    if (nowFlipped) flipped.add(id);
    else flipped.delete(id);

    const nodes = shell?.querySelectorAll(`[data-md-card="${CSS.escape(id)}"] .md-card-inner`);
    if (nodes?.length) {
      nodes.forEach(inner => inner.classList.toggle('is-flipped', nowFlipped));
      if (nowFlipped) {
        hydrateBackFace(id);
        ensureSources(id);
      }
    } else {
      render();
      if (nowFlipped) ensureSources(id);
    }
  }

  async function confirmCard(id) {
    await flushPendingDelete(false);
    const item = itemsById.get(id);
    if (!item || item.kind === 'requested' || item.historical) return;
    try {
      await api(`${userMemoryPath}/${encodeURIComponent(id)}`, {
        method: 'PATCH',
        body: JSON.stringify({ revision: item.revision, confirm: true })
      });
      flipped.delete(id);
      bloomCardId = id;
      sourcesCache.delete(id);
      await fetchItems();
      setTimeout(() => { bloomCardId = null; }, 700);
      showDeskToast('已认可，转为松青约定');
    } catch (err) {
      showDeskToast(err.message || '操作失败');
      await fetchItems();
    }
  }

  async function triggerForget(id, coords = null) {
    if (forgettingId === id || pendingDelete?.item.id === id) return;
    await flushPendingDelete(false);
    const list = currentPiles();
    const pileIndex = list.findIndex(p => p.cardIds.includes(id));
    const item = itemsById.get(id);
    if (pileIndex < 0 || !item) return;
    const pile = list[pileIndex];
    const posInPile = pile.cardIds.indexOf(id);
    const pileSnapshot = { ...pile, cardIds: [...pile.cardIds] };
    const wasPast = showPast;

    // 先更新内存状态并登记待遗忘任务，确保即使在动画中途关闭弹窗也不会丢删或卡死状态。
    const targetNodes = [
      shell?.querySelector(`[data-md-leaf="${CSS.escape(id)}"]`),
      pile.cardIds.length === 1 ? shell?.querySelector(`[data-md-pile="${CSS.escape(pile.id)}"]`) : null,
      shell?.querySelector(`[data-md-mobile="${CSS.escape(id)}"]`)
    ].filter(Boolean);

    pile.cardIds.splice(posInPile, 1);
    if (pile.cardIds.length === 0) list.splice(pileIndex, 1);
    else if (pile.cardIds.length === 1) pile.fanned = false;
    flipped.delete(id);
    itemsById.delete(id);
    saveLayout();

    const task = { item, pileId: pile.id, pileIndex, posInPile, pileSnapshot, wasPast, timer: 0 };
    task.timer = setTimeout(() => { if (pendingDelete === task) flushPendingDelete(false); }, 4500);
    pendingDelete = task;

    showDeskToast('已拂去这张记忆', '捡回来', () => {
      if (pendingDelete !== task) return;
      clearTimeout(task.timer);
      pendingDelete = null;
      restoreDeletedTask(task);
    });

    const reduceMotion = window.matchMedia('(prefers-reduced-motion: reduce)').matches;
    if (targetNodes.length && !reduceMotion) {
      forgettingId = id;
      targetNodes.forEach(el => {
        if (coords) {
          el.style.setProperty('--fx', `${coords.x}px`);
          el.style.setProperty('--fy', `${coords.y}px`);
          el.style.setProperty('--fr', `${coords.r}deg`);
        }
        el.classList.add('md-anim-forget');
      });
      forgetAnimTimer = setTimeout(() => {
        forgetAnimTimer = 0;
        forgettingId = null;
        if (dialog?.open) render();
      }, 420);
    } else if (dialog?.open) {
      render();
    }
  }

  function neatLayout() {
    const list = currentPiles();
    const width = deskWidth();
    const gapX = 26;
    const gapY = 26;
    const cols = Math.max(1, Math.min(4, Math.floor((width - 56 + gapX) / (CARD_W + gapX))));
    const usedCols = Math.min(cols, Math.max(1, list.length));
    const totalW = usedCols * CARD_W + (usedCols - 1) * gapX;
    const startX = Math.max(24, Math.round((width - totalW) / 2));
    list.forEach((p, idx) => {
      p.fanned = false;
      p.x = startX + (idx % usedCols) * (CARD_W + gapX);
      p.y = 26 + Math.floor(idx / usedCols) * (CARD_H + gapY);
      p.r = 0;
      p.z = ++topZ;
    });
    saveLayout();
    render();
    showDeskToast('牌面已理齐');
  }

  function focusCardById(id) {
    const item = itemsById.get(id);
    if (!item) {
      showDeskToast('这条记忆已不在档案中');
      return;
    }
    showPast = Boolean(item.historical);
    const list = currentPiles();
    list.forEach(p => { p.fanned = false; });
    const pile = list.find(p => p.cardIds.includes(id));
    if (pile) {
      pile.z = ++topZ;
      if (pile.cardIds.length > 1) pile.fanned = true;
    }
    flipped.delete(id);
    bloomCardId = id;
    render();
    shell?.querySelector(`[data-md-card="${CSS.escape(id)}"]`)?.scrollIntoView({ behavior: 'smooth', block: 'nearest', inline: 'nearest' });
    setTimeout(() => { bloomCardId = null; }, 700);
  }

  function applySearchFilter() {
    if (!shell) return;
    const list = currentPiles();
    list.forEach(pile => {
      const matched = pile.cardIds.some(id => {
        const it = itemsById.get(id);
        return it && matchesSearch(it);
      });
      shell.querySelector(`[data-md-pile="${CSS.escape(pile.id)}"]`)?.classList.toggle('is-dimmed', !matched);
    });
    let visibleMobile = 0;
    shell.querySelectorAll('[data-md-mobile]').forEach(el => {
      const it = itemsById.get(el.dataset.mdMobile);
      const ok = Boolean(it && matchesSearch(it));
      el.hidden = !ok;
      if (ok) visibleMobile++;
    });
    const emptyNote = shell.querySelector('.md-mobile-empty');
    if (emptyNote) emptyNote.hidden = visibleMobile > 0;
  }

  function renderBackContent(item) {
    const cached = sourcesCache.get(item.id);
    if (!cached || cached.loading) {
      return '<p class="md-back-meta">正在读取原话出处…</p>';
    }
    if (cached.error) {
      return `<p class="md-back-meta">${escapeHTML(cached.error)}</p>`;
    }
    const parts = [];
    if ((item.body || '').length > 74) {
      parts.push(`<p class="md-back-full">${escapeHTML(item.body)}</p>`);
    }
    if (item.time_scope || item.valid_until) {
      const scope = [item.time_scope, item.valid_until ? '至 ' + memoryDate(item.valid_until) : ''].filter(Boolean).join(' · ');
      parts.push(`<p class="md-back-meta">适用时间：${escapeHTML(scope)}</p>`);
    }
    if (item.reason) {
      parts.push(`<p class="md-back-meta">${escapeHTML(item.reason)}</p>`);
    }
    const msgs = cached.messages || [];
    const parents = cached.parents || [];
    const manual = !item.source_ids?.length && !item.based_on?.length;
    if (manual && !msgs.length && !parents.length) {
      parts.push('<p class="md-back-meta">你在「关于我」亲手写下的说明。</p>');
    }
    for (const msg of msgs) {
      const room = state.conversations.find(c => c.id === msg.conversation_id);
      const person = msg.author_id === 'user' ? '你' : authorName(msg.author_id);
      const content = msg.body || msg.question?.text || '';
      const canJump = Boolean(room);
      parts.push(`<div class="md-quote">
        <p>“${escapeHTML(content)}”</p>
        <div class="md-quote-foot">
          <span>${escapeHTML(room?.name || person)} · ${escapeHTML(memoryShortDate(msg.created_at))}</span>
          ${canJump ? `<button type="button" class="md-link-btn" data-md-jump="${escapeHTML(msg.id)}" data-md-room="${escapeHTML(msg.conversation_id)}">回聊天 ${JUMP_SVG}</button>` : ''}
        </div>
      </div>`);
    }
    if ((item.source_ids?.length || 0) > msgs.length) {
      parts.push('<p class="md-back-meta">部分原话已按你的要求退出记忆依据。</p>');
    }
    for (const parent of parents) {
      parts.push(`<button type="button" class="md-parent-btn" data-md-parent="${escapeHTML(parent.id)}">${escapeHTML(parent.body)}</button>`);
    }
    return parts.join('') || '<p class="md-back-meta">没有更多依据记录。</p>';
  }

  function renderCard(item, stackCount) {
    const cls = toneClass(item);
    const isFlipped = flipped.has(item.id) && stackCount <= 1;
    const isBloom = bloomCardId === item.id;
    const dateLabel = memoryShortDate(item.observed_at || item.corrected_at);
    const timeLabel = item.time_scope || (item.valid_until ? '至 ' + memoryShortDate(item.valid_until) : '');
    const kindMark = item.kind === 'inferred' && !item.historical
      ? `<span class="md-kind-mark">${SPARK_SVG}<span>${kindLabel(item)}</span></span>`
      : `<span class="md-kind-mark"><span>${kindLabel(item)}</span></span>`;
    const sourceCount = (item.source_ids?.length || 0) + (item.based_on?.length || 0);

    return `<div class="md-card-wrap" data-md-card="${escapeHTML(item.id)}" tabindex="0" role="group" aria-label="${escapeHTML(kindLabel(item))}：${escapeHTML(item.body)}">
      <div class="md-card-inner${isFlipped ? ' is-flipped' : ''}">
        <div class="md-face md-front-face ${cls}${isBloom ? ' md-anim-bloom' : ''}">
          <div class="md-grain"></div>
          <div class="md-sheen"></div>
          <div class="md-card-top">
            ${kindMark}
            ${stackCount > 1
              ? `<span class="md-stack-badge">${stackCount} 张</span>`
              : `<span class="md-date">${escapeHTML(dateLabel)}</span>`}
          </div>
          <div class="md-card-body">
            <p class="md-prose">${escapeHTML(item.body)}</p>
            ${timeLabel ? `<p class="md-timing">${escapeHTML(timeLabel)}</p>` : ''}
          </div>
          <div class="md-card-foot">
            ${stackCount > 1 ? '<span>点击扇开这摞牌</span>' : `
              <div class="md-card-actions md-front-actions">
                ${item.kind === 'inferred' && !item.historical ? `<button type="button" class="md-link-btn is-strong" data-md-confirm="${escapeHTML(item.id)}">认可</button>` : ''}
                <button type="button" class="md-link-btn" data-md-edit="${escapeHTML(item.id)}">改写</button>
              </div>
              <span>${sourceCount ? `${sourceCount} 处依据` : '亲手写下'}</span>`}
          </div>
        </div>
        <div class="md-face md-back-face ${cls}">
          <div class="md-grain"></div>
          <div class="md-card-top">
            <span>${escapeHTML(dateLabel ? dateLabel + ' · 原话出处' : '原话出处')}</span>
            <button type="button" class="md-link-btn" data-md-flip="${escapeHTML(item.id)}">翻回正面</button>
          </div>
          <div class="md-back-scroll">${isFlipped ? renderBackContent(item) : ''}</div>
          <div class="md-card-foot">
            <div class="md-card-actions">
              ${item.kind === 'inferred' && !item.historical ? `<button type="button" class="md-link-btn is-strong" data-md-confirm="${escapeHTML(item.id)}">认可</button>` : ''}
              <button type="button" class="md-link-btn" data-md-edit="${escapeHTML(item.id)}">改写</button>
            </div>
            <button type="button" class="md-link-btn is-danger" data-md-forget="${escapeHTML(item.id)}">拂走遗忘</button>
          </div>
        </div>
      </div>
    </div>`;
  }

  function renderSheet() {
    if (!sheetMode) return '';
    const item = sheetMode.kind === 'edit' ? itemsById.get(sheetMode.id) : null;
    const localUntil = memoryLocalTime(item?.valid_until);
    return `<div class="md-sheet-backdrop" data-md-sheet-bg>
      <form class="md-sheet" data-md-form data-edit-id="${escapeHTML(item?.id || '')}" data-local-until="${escapeHTML(localUntil)}">
        <div class="md-sheet-head">
          <h2>${item ? '改写这张卡片' : '写一张新卡片'}</h2>
          <button type="button" class="md-icon-btn" data-md-sheet-close aria-label="关闭">${icon('x')}</button>
        </div>
        <label>
          <span class="sr-only">关于我的事</span>
          <textarea name="body" required placeholder="写下想让所有朋友记得或遵守的事…">${escapeHTML(item?.body || '')}</textarea>
        </label>
        <details ${item?.time_scope || localUntil ? 'open' : ''}>
          <summary>适用时间（可选） ${icon('chevron-down')}</summary>
          <div class="md-sheet-fields">
            <label><span>时间范围</span><input name="time_scope" placeholder="例如，这次出差期间" value="${escapeHTML(item?.time_scope || '')}"></label>
            <label><span>截止时间</span><input name="valid_until" type="datetime-local" value="${escapeHTML(localUntil)}"></label>
          </div>
        </details>
        <div class="form-error" hidden role="alert"></div>
        <div class="md-sheet-foot">
          <button type="button" class="md-pill-btn" data-md-sheet-close>取消</button>
          <button type="submit" class="md-pill-btn md-primary">${item ? '保存' : '放到桌上'}</button>
        </div>
      </form>
    </div>`;
  }

  function render() {
    if (!shell) return;
    clearForgetAnim();
    const list = currentPiles();
    const pastTotal = pastPiles.reduce((sum, p) => sum + p.cardIds.length, 0);
    const width = deskWidth();
    const focusedSearch = document.activeElement?.matches('.md-search input');
    const searchPos = focusedSearch ? document.activeElement.selectionStart : null;

    let stageHTML = '';
    if (loading && !itemsById.size) {
      stageHTML = '<div class="md-empty"><p>正在摊开记忆卡片…</p></div>';
    } else if (loadError && !itemsById.size) {
      stageHTML = `<div class="md-empty"><p>${escapeHTML(loadError)}</p><button type="button" class="md-pill-btn md-primary" data-md-retry>重试</button></div>`;
    } else if (!list.length) {
      stageHTML = `<div class="md-empty">
        <h2>${showPast ? '还没有过去的情况' : '还没有关于你的卡片'}</h2>
        <p>${showPast ? '已经结束或到期的记忆会安静收在这里。' : '继续和朋友们自然聊天，或者现在亲手写下第一张放到桌上。'}</p>
        ${showPast ? '' : `<button type="button" class="md-pill-btn md-primary" data-md-add>${icon('plus')}写下第一张</button>`}
      </div>`;
    } else {
      const canvasHeight = list.reduce((max, p) => Math.max(max, Math.round(p.y + CARD_H + 88)), 560);
      const desktopNodes = list.map(pile => {
        const topItem = itemsById.get(pile.cardIds[0]);
        if (!topItem) return '';
        const pileMatches = pile.cardIds.some(id => {
          const it = itemsById.get(id);
          return it && matchesSearch(it);
        });

        if (!pile.fanned) {
          const under = pile.cardIds.slice(1, 4).map(id => itemsById.get(id)).filter(Boolean);
          const isPop = popPileId === pile.id;
          return `<div class="md-pile${!pileMatches ? ' is-dimmed' : ''}" data-md-pile="${escapeHTML(pile.id)}"
            style="z-index:${pile.z};--fx:${pile.x}px;--fy:${pile.y}px;--fr:${pile.r}deg;transform:translate3d(${pile.x}px,${pile.y}px,0) rotate(${pile.r}deg);">
            <div class="md-pile-shell${isPop ? ' md-anim-pop' : ''}">
              ${under.slice().reverse().map((uc, revIdx) => {
                const depth = under.length - revIdx;
                const shift = depth * 7;
                const rot = depth % 2 === 1 ? 3.1 : -2.7;
                return `<div class="md-under-card ${toneClass(uc)}" style="transform:translate3d(${shift}px,${shift}px,0) rotate(${rot}deg);opacity:${1 - depth * 0.12};"></div>`;
              }).join('')}
              <div style="position:relative;z-index:2">${renderCard(topItem, pile.cardIds.length)}</div>
            </div>
          </div>`;
        }

        const count = pile.cardIds.length;
        const step = Math.min(CARD_W + 18, Math.max(136, Math.floor((width - CARD_W - 48) / Math.max(1, count - 1))));
        const totalW = (count - 1) * step + CARD_W;
        const baseLeft = Math.max(20, Math.min(pile.x - (totalW - CARD_W) / 2, Math.max(20, width - totalW - 20)));
        const baseTop = Math.max(46, Math.min(pile.y, Math.max(260, canvasHeight - CARD_H - 60)));
        return `<div class="md-fan-layer" data-md-fanned="${escapeHTML(pile.id)}" style="z-index:${pile.z + 40};">
          <button type="button" class="md-fan-bar" data-md-fold="${escapeHTML(pile.id)}" style="left:${baseLeft}px;top:${Math.max(8, baseTop - 38)}px;">
            收拢这摞（${count} 张）· 可直接拖出一张拆开
          </button>
          ${pile.cardIds.map((cid, idx) => {
            const c = itemsById.get(cid);
            if (!c) return '';
            const lx = baseLeft + idx * step;
            const ly = baseTop + (idx % 2 === 0 ? 0 : 10);
            const lr = (idx - (count - 1) / 2) * 2.1;
            return `<div class="md-fan-leaf" data-md-leaf="${escapeHTML(cid)}" data-md-from="${escapeHTML(pile.id)}"
              style="z-index:${idx + 1};--fx:${lx}px;--fy:${ly}px;--fr:${lr}deg;transform:translate3d(${lx}px,${ly}px,0) rotate(${lr}deg);">
              ${renderCard(c, 1)}
            </div>`;
          }).join('')}
        </div>`;
      }).join('');

      let mobileMatched = 0;
      const mobileCards = list.flatMap(p => p.cardIds)
        .map(id => itemsById.get(id))
        .filter(Boolean)
        .map(it => {
          const ok = matchesSearch(it);
          if (ok) mobileMatched++;
          return `<div data-md-mobile="${escapeHTML(it.id)}"${ok ? '' : ' hidden'}>${renderCard(it, 1)}</div>`;
        })
        .join('');

      const hasFanned = list.some(p => p.fanned);
      stageHTML = `<div class="md-dismiss-zone" aria-hidden="true">↑ 松手拂去这张记忆</div>
        <div class="md-desk${hasFanned ? ' has-fanned' : ''}"><div class="md-desk-canvas" style="min-height:${canvasHeight}px">${desktopNodes}</div></div>
        <div class="md-mobile-grid">${mobileCards}<div class="md-empty md-mobile-empty"${mobileMatched ? ' hidden' : ''}><p>没有匹配的记忆卡片。</p></div></div>`;
    }

    shell.innerHTML = `
      <header class="md-header">
        <div class="md-header-left">
          <button type="button" class="md-back" data-md-back aria-label="返回个人中心">${icon('arrow-left')}<span>个人中心</span></button>
          <h1 tabindex="-1">关于我</h1>
        </div>
        <div class="md-header-right">
          ${searchOpen
            ? `<label class="md-search">${icon('search')}<input type="search" value="${escapeHTML(searchQuery)}" placeholder="查找卡片…" aria-label="查找关于我的记忆"></label>`
            : `<button type="button" class="md-icon-btn" data-md-search-open aria-label="查找记忆" title="查找记忆">${icon('search')}</button>`}
          ${list.length ? `<button type="button" class="md-pill-btn md-hide-mobile" data-md-neat>${NEAT_SVG}<span>理齐</span></button>` : ''}
          ${pastTotal ? `<button type="button" class="md-pill-btn" data-md-past aria-pressed="${showPast}">${showPast ? '回到当下' : `往日 (${pastTotal})`}</button>` : ''}
          <button type="button" class="md-pill-btn md-primary" data-md-add>${icon('plus')}<span>写一张</span></button>
          <button type="button" class="md-icon-btn" data-md-close aria-label="关闭关于我" title="关闭">${icon('x')}</button>
        </div>
      </header>
      <div class="md-stage">${stageHTML}</div>
      ${renderSheet()}`;

    bindEvents();
    if (focusedSearch) {
      const input = shell.querySelector('.md-search input');
      if (input) {
        input.focus({ preventScroll: true });
        if (searchPos !== null) input.setSelectionRange(searchPos, searchPos);
      }
    }
  }

  function findDropTarget(list, excludePileId, cx, cy) {
    let best = null;
    let bestDist = 116;
    for (const other of list) {
      if (other.id === excludePileId || other.fanned) continue;
      const dist = Math.hypot(cx - (other.x + CARD_W / 2), cy - (other.y + CARD_H / 2));
      if (dist < bestDist) { bestDist = dist; best = other; }
    }
    return best;
  }

  function bindEvents() {
    const list = currentPiles();
    const dismissZone = dialog.querySelector('.md-dismiss-zone');
    const desk = dialog.querySelector('.md-desk');

    // 动态指针高光
    dialog.querySelectorAll('.md-card-wrap').forEach(card => {
      card.addEventListener('pointermove', e => {
        const rect = card.getBoundingClientRect();
        card.style.setProperty('--mx', `${((e.clientX - rect.left) / rect.width) * 100}%`);
        card.style.setProperty('--my', `${((e.clientY - rect.top) / rect.height) * 100}%`);
      });
      card.addEventListener('keydown', e => {
        if (e.target !== card) return;
        if (e.key !== 'Enter' && e.key !== ' ') return;
        e.preventDefault();
        const id = card.dataset.mdCard;
        const parentPileEl = card.closest('[data-md-pile]');
        const pile = parentPileEl ? list.find(p => p.id === parentPileEl.dataset.mdPile) : null;
        if (pile && pile.cardIds.length > 1 && !pile.fanned) {
          list.forEach(p => { p.fanned = false; });
          pile.fanned = true;
          pile.z = ++topZ;
          render();
        } else {
          flipCard(id);
        }
      });
    });

    // 点桌面空白收拢已扇开的牌摞
    desk?.addEventListener('pointerdown', e => {
      if ((e.target === desk || e.target.classList.contains('md-desk-canvas')) && list.some(p => p.fanned)) {
        list.forEach(p => { p.fanned = false; });
        render();
      }
    });

    // 拖拽单卡或整摞牌 + 磁吸叠放 + 上拖遗忘 + 轻点翻面/扇开
    dialog.querySelectorAll('[data-md-pile]').forEach(node => {
      const pile = list.find(p => p.id === node.dataset.mdPile);
      if (!pile) return;
      let drag = null;

      node.addEventListener('pointerdown', e => {
        if (e.button !== 0 || node.classList.contains('md-anim-forget') || e.target.closest('button, a, input, textarea, form')) return;
        // 背面滚动内容区不抢滚动手势，点击空白仍可翻回。
        if (e.target.closest('.md-back-scroll')) return;
        pile.z = ++topZ;
        node.style.zIndex = String(pile.z);
        drag = {
          pid: e.pointerId, x0: e.clientX, y0: e.clientY,
          startX: pile.x, startY: pile.y, lastX: e.clientX, vx: 0,
          moved: false, targetId: null
        };
        node.setPointerCapture(e.pointerId);
        node.classList.add('is-dragging');
      });

      node.addEventListener('pointermove', e => {
        if (!drag || e.pointerId !== drag.pid) return;
        const dx = e.clientX - drag.x0;
        const dy = e.clientY - drag.y0;
        if (Math.hypot(dx, dy) > 6) drag.moved = true;
        if (!drag.moved) return;
        drag.vx = e.clientX - drag.lastX;
        drag.lastX = e.clientX;
        const maxX = Math.max(320, (desk?.clientWidth || 900) - CARD_W + 20);
        const maxY = Math.max(260, (desk?.clientHeight || 560) - CARD_H + 160);
        const nx = Math.max(-16, Math.min(maxX, drag.startX + dx));
        const ny = Math.max(-52, Math.min(maxY, drag.startY + dy));
        pile.x = nx;
        pile.y = ny;

        const tilt = Math.max(-9, Math.min(9, drag.vx * 0.45));
        node.style.transform = `translate3d(${nx}px,${ny}px,0) rotate(${tilt}deg) scale(1.04)`;
        if (dismissZone) dismissZone.classList.toggle('is-hot', pile.cardIds.length === 1 && ny < -10);

        const target = findDropTarget(list, pile.id, nx + CARD_W / 2, ny + CARD_H / 2);
        const nextId = target ? target.id : null;
        if (nextId !== drag.targetId) {
          if (drag.targetId) dialog.querySelector(`[data-md-pile="${CSS.escape(drag.targetId)}"]`)?.classList.remove('is-drop-target');
          if (nextId) dialog.querySelector(`[data-md-pile="${CSS.escape(nextId)}"]`)?.classList.add('is-drop-target');
          drag.targetId = nextId;
        }
      });

      const finish = e => {
        if (!drag || e.pointerId !== drag.pid) return;
        const { moved, targetId } = drag;
        drag = null;
        node.classList.remove('is-dragging');
        if (dismissZone) dismissZone.classList.remove('is-hot');
        if (targetId) dialog.querySelector(`[data-md-pile="${CSS.escape(targetId)}"]`)?.classList.remove('is-drop-target');

        if (!moved) {
          if (pile.cardIds.length > 1) {
            list.forEach(p => { p.fanned = false; });
            pile.fanned = true;
            pile.z = ++topZ;
            render();
          } else {
            flipCard(pile.cardIds[0]);
          }
          return;
        }

        if (pile.cardIds.length === 1 && pile.y < -12) {
          triggerForget(pile.cardIds[0], { x: pile.x, y: pile.y, r: pile.r });
          return;
        }

        if (targetId) {
          const target = list.find(p => p.id === targetId);
          const selfIdx = list.indexOf(pile);
          if (target && selfIdx >= 0) {
            target.cardIds = [...pile.cardIds, ...target.cardIds];
            target.z = ++topZ;
            list.splice(selfIdx, 1);
            popPileId = target.id;
            saveLayout();
            render();
            setTimeout(() => { popPileId = null; }, 380);
            showDeskToast(`已叠成一摞（共 ${target.cardIds.length} 张）`);
            return;
          }
        }

        pile.r = Math.max(-3.2, Math.min(3.2, ((Math.round(pile.x) * 7) % 7) - 3));
        node.style.setProperty('--fx', `${pile.x}px`);
        node.style.setProperty('--fy', `${pile.y}px`);
        node.style.setProperty('--fr', `${pile.r}deg`);
        node.style.transform = `translate3d(${pile.x}px,${pile.y}px,0) rotate(${pile.r}deg) scale(1)`;
        const canvas = desk?.querySelector('.md-desk-canvas');
        if (canvas) {
          const need = Math.max(560, Math.round(pile.y + CARD_H + 88));
          if (need > parseInt(canvas.style.minHeight || '0', 10)) canvas.style.minHeight = `${need}px`;
        }
        saveLayout();
      };
      node.addEventListener('pointerup', finish);
      node.addEventListener('pointercancel', finish);
    });

    // 扇开牌摞内：轻点原地翻面，拖出拆回桌面或并入他摞
    dialog.querySelectorAll('[data-md-leaf]').forEach(leaf => {
      const cid = leaf.dataset.mdLeaf;
      const fromPile = list.find(p => p.id === leaf.dataset.mdFrom);
      if (!fromPile) return;
      let drag = null;

      leaf.addEventListener('pointerdown', e => {
        if (e.button !== 0 || leaf.classList.contains('md-anim-forget') || e.target.closest('button, a, input, textarea, form, .md-back-scroll')) return;
        const fx = parseFloat(leaf.style.getPropertyValue('--fx')) || 0;
        const fy = parseFloat(leaf.style.getPropertyValue('--fy')) || 0;
        leaf.style.zIndex = '99';
        drag = { pid: e.pointerId, x0: e.clientX, y0: e.clientY, startX: fx, startY: fy, nx: fx, ny: fy, lastX: e.clientX, vx: 0, moved: false };
        leaf.setPointerCapture(e.pointerId);
        leaf.classList.add('is-dragging');
      });

      leaf.addEventListener('pointermove', e => {
        if (!drag || e.pointerId !== drag.pid) return;
        const dx = e.clientX - drag.x0;
        const dy = e.clientY - drag.y0;
        if (Math.hypot(dx, dy) > 8) drag.moved = true;
        if (!drag.moved) return;
        drag.vx = e.clientX - drag.lastX;
        drag.lastX = e.clientX;
        const maxX = Math.max(320, (desk?.clientWidth || 900) - CARD_W + 20);
        const maxY = Math.max(260, (desk?.clientHeight || 560) - CARD_H + 160);
        drag.nx = Math.max(-16, Math.min(maxX, drag.startX + dx));
        drag.ny = Math.max(-52, Math.min(maxY, drag.startY + dy));
        const tilt = Math.max(-10, Math.min(10, drag.vx * 0.45));
        leaf.style.transform = `translate3d(${drag.nx}px,${drag.ny}px,0) rotate(${tilt}deg) scale(1.05)`;
        if (dismissZone) dismissZone.classList.toggle('is-hot', drag.ny < -10);
      });

      const finish = e => {
        if (!drag || e.pointerId !== drag.pid) return;
        const { moved, nx, ny, startX, startY } = drag;
        drag = null;
        leaf.classList.remove('is-dragging');
        if (dismissZone) dismissZone.classList.remove('is-hot');

        if (!moved) {
          flipCard(cid);
          return;
        }
        if (ny < -12) {
          triggerForget(cid, { x: nx, y: ny, r: 0 });
          return;
        }
        if (Math.hypot(nx - startX, ny - startY) > 48) {
          const idx = fromPile.cardIds.indexOf(cid);
          if (idx >= 0) fromPile.cardIds.splice(idx, 1);
          if (fromPile.cardIds.length <= 1) fromPile.fanned = false;
          if (fromPile.cardIds.length === 0) {
            const pi = list.indexOf(fromPile);
            if (pi >= 0) list.splice(pi, 1);
          }
          const target = findDropTarget(list, fromPile.id, nx + CARD_W / 2, ny + CARD_H / 2);
          if (target) {
            target.cardIds.unshift(cid);
            target.z = ++topZ;
            popPileId = target.id;
            saveLayout();
            render();
            setTimeout(() => { popPileId = null; }, 380);
            showDeskToast(`已移入另一摞（共 ${target.cardIds.length} 张）`);
          } else {
            list.push({ id: 'pile_' + cid + '_' + Date.now(), cardIds: [cid], x: nx, y: ny, r: Math.max(-3, Math.min(3, (Math.round(nx) % 7) - 3)), z: ++topZ, fanned: false });
            fromPile.fanned = false;
            saveLayout();
            render();
            showDeskToast('已从牌摞中拆出');
          }
          return;
        }
        render();
      };
      leaf.addEventListener('pointerup', finish);
      leaf.addEventListener('pointercancel', finish);
    });

    // 窄屏点卡片翻面
    dialog.querySelectorAll('[data-md-mobile]').forEach(el => {
      el.onclick = e => {
        if (e.target.closest('button, a, .md-back-scroll')) return;
        flipCard(el.dataset.mdMobile);
      };
    });

    // 顶栏与卡片操作
    dialog.querySelector('[data-md-back]')?.addEventListener('click', () => closeDesk(true));
    dialog.querySelector('[data-md-close]')?.addEventListener('click', () => closeDesk(false));
    dialog.querySelector('[data-md-neat]')?.addEventListener('click', neatLayout);
    dialog.querySelector('[data-md-past]')?.addEventListener('click', () => {
      showPast = !showPast;
      render();
    });
    dialog.querySelector('[data-md-add]')?.addEventListener('click', () => {
      sheetMode = { kind: 'add' };
      render();
      dialog.querySelector('.md-sheet textarea')?.focus();
    });
    dialog.querySelector('[data-md-retry]')?.addEventListener('click', fetchItems);
    dialog.querySelector('[data-md-search-open]')?.addEventListener('click', () => {
      searchOpen = true;
      render();
      dialog.querySelector('.md-search input')?.focus();
    });
    shell.querySelector('.md-search input')?.addEventListener('input', e => {
      searchQuery = e.target.value;
      applySearchFilter();
    });
    dialog.querySelectorAll('[data-md-fold]').forEach(btn => {
      btn.onclick = () => {
        const pile = list.find(p => p.id === btn.dataset.mdFold);
        if (pile) { pile.fanned = false; render(); }
      };
    });
    dialog.querySelectorAll('[data-md-flip]').forEach(btn => {
      btn.onclick = e => { e.stopPropagation(); flipCard(btn.dataset.mdFlip); };
    });
    dialog.querySelectorAll('[data-md-confirm]').forEach(btn => {
      btn.onclick = e => { e.stopPropagation(); confirmCard(btn.dataset.mdConfirm); };
    });
    dialog.querySelectorAll('[data-md-edit]').forEach(btn => {
      btn.onclick = e => {
        e.stopPropagation();
        sheetMode = { kind: 'edit', id: btn.dataset.mdEdit };
        render();
        dialog.querySelector('.md-sheet textarea')?.focus();
      };
    });
    dialog.querySelectorAll('[data-md-forget]').forEach(btn => {
      btn.onclick = e => { e.stopPropagation(); triggerForget(btn.dataset.mdForget); };
    });
    bindBackLinks(shell);

    // 新增 / 改写浮层表单
    dialog.querySelectorAll('[data-md-sheet-close]').forEach(btn => {
      btn.onclick = () => { sheetMode = null; render(); };
    });
    dialog.querySelector('[data-md-sheet-bg]')?.addEventListener('click', e => {
      if (e.target.hasAttribute('data-md-sheet-bg')) { sheetMode = null; render(); }
    });
    const form = dialog.querySelector('[data-md-form]');
    if (form) {
      form.onsubmit = async e => {
        e.preventDefault();
        await flushPendingDelete(false);
        const editId = form.dataset.editId;
        const item = editId ? itemsById.get(editId) : null;
        const localUntil = form.dataset.localUntil || '';
        const data = new FormData(form);
        // 编辑其他字段时，逐字保留原时刻，避免分钟精度的控件把它当成一次人工修正。
        const until = data.get('valid_until');
        const validUntil = until === localUntil ? item?.valid_until || '' : until ? new Date(until).toISOString() : '';
        const values = {
          body: String(data.get('body') || '').trim(),
          revision: item?.revision || 0,
          time_scope: String(data.get('time_scope') || '').trim(),
          valid_until: validUntil
        };
        const reset = pending(form, '正在保存…');
        try {
          if (item) {
            await api(`${userMemoryPath}/${encodeURIComponent(item.id)}`, { method: 'PATCH', body: JSON.stringify(values) });
            sourcesCache.delete(item.id);
            bloomCardId = item.id;
          } else {
            const created = await post(userMemoryPath, values);
            bloomCardId = created?.id || null;
            showPast = false;
          }
          sheetMode = null;
          await fetchItems();
          setTimeout(() => { bloomCardId = null; }, 700);
          showDeskToast(item ? '已保存修改' : '新卡片已放到桌上');
        } catch (err) {
          if (form.isConnected) { formError(form, err); reset(); }
        }
      };
    }
  }

  async function closeDesk(backToAccount) {
    await flushPendingDelete(false);
    if (!dialog) return;
    returnToAccount = Boolean(backToAccount);
    if (dialog.open) dialog.close();
  }

  function open() {
    closeWorkspace(false);
    closeTransient();
    rememberDraft();
    if (!dialog) {
      dialog = document.createElement('dialog');
      dialog.id = 'memory-desk';
      dialog.className = 'memory-desk';
      dialog.setAttribute('aria-label', '关于我');
      shell = document.createElement('div');
      shell.className = 'md-shell';
      toastBox = document.createElement('div');
      toastBox.className = 'md-toast';
      toastBox.setAttribute('role', 'status');
      toastBox.setAttribute('aria-live', 'polite');
      toastBox.hidden = true;
      dialog.append(shell, toastBox);
      dialog.addEventListener('cancel', e => {
        if (sheetMode) {
          e.preventDefault();
          sheetMode = null;
          render();
          return;
        }
        const list = currentPiles();
        if (list.some(p => p.fanned)) {
          e.preventDefault();
          list.forEach(p => { p.fanned = false; });
          render();
          return;
        }
        flushPendingDelete(false);
      });
      dialog.addEventListener('close', () => {
        clearForgetAnim();
        flushPendingDelete(false);
        const goAccount = returnToAccount;
        returnToAccount = false;
        sheetMode = null;
        searchOpen = false;
        searchQuery = '';
        clearTimeout(deskToastTimer);
        if (toastBox) toastBox.hidden = true;
        if (shell) shell.replaceChildren();
        if (goAccount) {
          account();
          document.querySelector('[data-action="memory-open"]')?.focus({ preventScroll: true });
        }
      });
      document.body.append(dialog);
      window.addEventListener('pagehide', () => flushPendingDelete(true));
    }
    sheetMode = null;
    searchOpen = false;
    searchQuery = '';
    flipped.clear();
    if (!dialog.open) dialog.showModal();
    render();
    dialog.querySelector('h1')?.focus({ preventScroll: true });
    fetchItems();
  }

  return { open, close: () => closeDesk(false) };
})();

function openUserMemory() {
  memoryDesk.open();
}

document.addEventListener('click', event => {
  if (event.target.closest('[data-action="memory-open"]')) openUserMemory();
});
