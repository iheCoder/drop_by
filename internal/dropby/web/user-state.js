'use strict';

// 每个窗口保留自己的聊天和草稿，只共享已经看过的内容。旧版的整份本地记录
// 留作迁移来源，不再整份写回，避免一个旧标签页抹掉另一个标签页的新进度。
const seen = {};
const readReplyNotices = new Set();
const userReads = (() => {
  const prefix = 'dropby-pending-read:', cacheKey = 'dropby-read-snapshot';
  const pending = new Map();
  const opened = {};
  let since = 0;
  let running = false, again = false, retry = false;

  function advance(positions, id, value) {
    if (!Number.isSafeInteger(value) || value <= (positions[id] || 0)) return false;
    positions[id] = value;
    return true;
  }

  function stored(key, fallback) {
    try { return JSON.parse(localStorage.getItem(key)) ?? fallback; }
    catch { return fallback; }
  }

  // 缓存只用于下次启动，不随旧版数据一起上传。跨页的响应可能乱序，写入前合并
  // 同一站点上其他窗口已经确认的进度，不能让晚到的旧快照把新位置抹掉。
  async function cache(snapshot) {
    function save() {
      const last = stored(cacheKey, {});
      for (const kind of ['chats','artifacts']) {
        for (const [id, value] of Object.entries(last[kind] || {})) advance(snapshot[kind], id, value);
      }
      if (Array.isArray(last.notices)) snapshot.notices = [...new Set([...snapshot.notices, ...last.notices])];
      if (Number.isSafeInteger(last.since) && last.since > 0 && (!snapshot.since || last.since < snapshot.since)) snapshot.since = last.since;
      localStorage.setItem(cacheKey, JSON.stringify(snapshot));
    }
    try {
      if (navigator.locks) await navigator.locks.request(cacheKey, save);
      else save();
    } catch { /* 本机没有可用空间时仍使用本次服务端快照。 */ }
  }

  function remove(key) {
    try { localStorage.removeItem(key); } catch { /* 下次重发相同的进度也不会倒退。 */ }
  }

  // 每群、每篇只补交最高位置。仍以具体序号作为落盘键，防止其他窗口的旧回执
  // 删除正在写入的新位置。先写新键再清旧键，故障期间不会随消息数增长。
  function queue(change, key) {
    let id, value;
    if (change.room) { id = 'chat:' + change.room; value = change.seq; }
    else if (change.artifact) { id = 'artifact:' + change.artifact; value = change.version; }
    else if (change.notice) { id = 'notice:' + change.notice; value = 1; }
    else if (change.since) { id = 'since'; value = change.since; }
    if (!Number.isSafeInteger(value) || value <= 0) return;
    const old = pending.get(id);
    if (old && value <= old.value) {
      if (key && old.key && key !== old.key) remove(key);
      else if (key) old.key = key;
      return;
    }
    pending.set(id, {id, value, change, key:key || old?.key});
    if (key && old?.key) remove(old.key);
  }

  function delta(batch) {
    const result = {chats:{}, artifacts:{}, notices:[]};
    for (const {change} of batch) {
      if (change.room) result.chats[change.room] = change.seq;
      if (change.artifact) result.artifacts[change.artifact] = change.version;
      if (change.notice) result.notices.push(change.notice);
      if (change.since) result.since = change.since;
    }
    return result;
  }

  function apply(snapshot) {
    let changed = false;
    for (const [id, seq] of Object.entries(snapshot.chats || {})) {
      if (advance(seen, id, seq)) changed = true;
    }
    if (changed && state.conversations.length) renderSidebar();

    const earlier = Number.isSafeInteger(snapshot.since) && snapshot.since > 0 && (!since || snapshot.since < since);
    if (earlier) since = snapshot.since;
    let refresh = earlier;
    for (const [id, version] of Object.entries(snapshot.artifacts || {})) {
      if (advance(opened, id, version)) refresh = true;
    }
    if (refresh && roomData) refreshBadges();
    if (Array.isArray(snapshot.notices)) for (const id of snapshot.notices) acknowledge(id);
  }

  function record(change) {
    const key = prefix + JSON.stringify(change);
    try {
      localStorage.setItem(key, '1');
      queue(change, key);
    } catch { queue(change); }
    sync();
  }

  function receive(snapshot) {
    apply(snapshot);
    return cache(snapshot);
  }

  async function submit(batch) {
    const options = {signal:AbortSignal.timeout(8_000)};
    if (batch.length) {
      const body = JSON.stringify(delta(batch));
      // 与 Go readBody 的 100 KiB 上限一致，按实际 UTF-8 字节拆分，不能按作品数量估算。
      if (batch.length > 1 && new TextEncoder().encode(body).length > 100 * 1024) {
        const mid = Math.floor(batch.length / 2);
        await submit(batch.slice(0,mid));
        await submit(batch.slice(mid));
        return;
      }
      options.method = 'POST';
      options.body = body;
    }
    await receive(await api('/api/user-state', options));
    // 前几批成功后若断线，只重试余下部分。请求期间新产生的更高序号仍需另行提交。
    for (const item of batch) {
      if (pending.get(item.id) === item) pending.delete(item.id);
      if (item.key) remove(item.key);
    }
  }

  async function sync() {
    if (running) { again = true; return; }
    running = true;
    again = false;
    try {
      await submit([...pending.values()]);
      retry = false;
    } catch (error) {
      if (!retry) console.warn('已读进度暂未同步，将在恢复连接后重试', error);
      retry = true;
    } finally {
      document.documentElement.classList.remove('loading-reads');
      running = false;
      // 失败回调与网络恢复可能同时到达，不能丢掉等待中的 online 或新进度。
      if (again) sync();
    }
  }

  function start() {
    // 全新设备尚不清楚其他端看过什么。只暂缓展示未确认的提示，聊天和交互不等进度。
    const cached = stored(cacheKey, null);
    if (cached) apply(cached);
    else document.documentElement.classList.add('loading-reads');
    for (const [room, seq] of Object.entries(stored('dropby-seen', {}))) queue({room, seq});
    const notices = stored('dropby-read-reply-notices', []);
    if (Array.isArray(notices)) for (const notice of notices) {
      if (typeof notice === 'string') queue({notice});
    }
    const readPrefix = 'dropby-artifact-read:';
    let start = since || Date.now();
    try {
      const original = Number(localStorage.getItem('dropby-artifact-since'));
      if (Number.isSafeInteger(original) && original > 0) start = original;
      for (const key of Object.keys(localStorage)) {
        if (key.startsWith(readPrefix)) queue({artifact:key.slice(readPrefix.length), version:Number(localStorage.getItem(key))});
        if (key.startsWith(prefix)) {
          try { queue(JSON.parse(key.slice(prefix.length)), key); } catch { /* 忽略损坏的单条记录。 */ }
        }
      }
      if (original !== start) localStorage.setItem('dropby-artifact-since', String(start));
    } catch { /* 本机存储不可用仍继续恢复服务端进度。 */ }
    queue({since:start});
    // 首屏直接使用本机已知的进度。服务端较慢或离线时不影响红点、作品及失败提示。
    apply(delta(pending.values()));
    sync();
  }

  function visible(element) {
    // 只看内容是否实际露在前台。同步未就绪时也照常记录，由 pending 留到恢复后补交。
    return !document.hidden && document.hasFocus() && !document.querySelector('dialog[open], .sidebar.open') &&
      !element.closest('[inert]') && element.getClientRects().length && getComputedStyle(element).visibility === 'visible';
  }

  function chat(room, seq) {
    if (advance(seen, room, seq)) record({room, seq});
  }

  function unseen(a) {
    return since > 0 && Date.parse(a.created_at) > since && a.version > (opened[a.id] || 0);
  }

  // 阅读器可能在后台自动跟到新版。等这一版真正展示出来再推进，读旧版不清新版。
  function article() {
    if (!activePage || !visible(pane) || !advance(opened, activePage.id, activePage.version)) return;
    record({artifact:activePage.id, version:activePage.version});
    return true;
  }

  function acknowledge(id) {
    if (readReplyNotices.has(id)) return;
    readReplyNotices.add(id);
    if (id === roomData?.reply_notice?.work_id) $('messages').querySelector('.work-notice')?.remove();
  }

  function notice(id) {
    acknowledge(id);
    record({notice:id});
  }

  return {start, sync, receive, visible, chat, article, unseen, notice, retry: () => { if (retry) sync(); }};
})();

// 关闭遮挡或重新切回前台时，即使没有下一条新消息，也要重新判断。
function checkVisibleReads() {
  updateLatestButton();
  if (userReads.article()) refreshBadges();
}
document.addEventListener('close', checkVisibleReads, true);
// 窄屏的侧栏和详情是覆盖层，开关时聊天容器的尺寸可能完全不变。
const chatCover = new MutationObserver(updateLatestButton);
chatCover.observe($('sidebar'), {attributeFilter:['class']});
chatCover.observe($('inspector'), {attributeFilter:['hidden']});
chatCover.observe($('main'), {attributeFilter:['inert']});
// 技能目录通过 visibility 遮住聊天，关掉时主区域尺寸和焦点都可能没变化。
chatCover.observe($('capability-page'), {attributeFilter:['hidden']});
window.addEventListener('focus', () => { checkVisibleReads(); userReads.sync(); });
document.addEventListener('visibilitychange', () => {
  if (!document.hidden) { checkVisibleReads(); userReads.sync(); }
});
window.addEventListener('online', userReads.sync);
