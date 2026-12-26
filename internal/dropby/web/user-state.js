'use strict';

// 每个窗口保留自己的聊天和草稿，只共享已经看过的内容。旧版的整份本地记录
// 留作迁移来源，不再整份写回，避免一个旧标签页抹掉另一个标签页的新进度。
const seen = {};
const readReplyNotices = new Set();
const userReads = (() => {
  const prefix = 'dropby-pending-read:';
  const pending = new Map();
  const opened = {};
  let since = 0;
  let legacy, running = false, again = false, retry = false, ready = false;

  function advance(positions, id, value) {
    if (!Number.isSafeInteger(value) || value <= (positions[id] || 0)) return false;
    positions[id] = value;
    return true;
  }

  function previousReads() {
    const chats = {}, artifacts = {}, notices = [];
    try {
      for (const [id, seq] of Object.entries(JSON.parse(localStorage.getItem('dropby-seen') || '{}'))) {
        advance(chats, id, seq);
      }
    } catch { /* 旧键损坏不应阻止从其他端恢复。 */ }
    try {
      for (const id of JSON.parse(localStorage.getItem('dropby-read-reply-notices') || '[]')) {
        if (typeof id === 'string') notices.push(id);
      }
    } catch { /* 即使旧提示损坏，也继续合并聊天和作品。 */ }
    const readPrefix = 'dropby-artifact-read:';
    for (const key of Object.keys(localStorage)) {
      if (key.startsWith(readPrefix)) advance(artifacts, key.slice(readPrefix.length), Number(localStorage.getItem(key)));
    }
    // 各端只提供首次开始提醒的时间，不能用新设备的安装日覆盖已有起点。
    const original = Number(localStorage.getItem('dropby-artifact-since'));
    const start = Number.isSafeInteger(original) && original > 0 ? original : Date.now();
    if (!original) localStorage.setItem('dropby-artifact-since', String(start));
    return {chats, artifacts, notices, since:start};
  }

  function apply(snapshot) {
    let changed = false;
    for (const [id, seq] of Object.entries(snapshot.chats)) {
      if (advance(seen, id, seq)) changed = true;
    }
    if (changed && state.conversations.length) renderSidebar();

    const earlier = snapshot.since > 0 && (!since || snapshot.since < since);
    if (earlier) since = snapshot.since;
    let refresh = earlier;
    for (const [id, version] of Object.entries(snapshot.artifacts)) {
      if (advance(opened, id, version)) refresh = true;
    }
    if (refresh && roomData) refreshBadges();
    for (const id of snapshot.notices) acknowledge(id);
  }

  // 每次未确认的变化单独落盘。关窗与提交并发时，只清除本次收到回执的记录。
  // 同一会话的较早进度迟到也不会倒退，页面重开可以安全重发。
  function record(change) {
    const key = prefix + JSON.stringify(change);
    pending.set(key, change);
    try { localStorage.setItem(key, '1'); } catch { /* 本页仍会发送并补交。 */ }
    sync();
  }

  async function sync() {
    if (running) { again = true; return; }
    running = true;
    try {
      do {
        again = false;
        const batch = [...pending];
        const delta = {chats:{...legacy?.chats}, artifacts:{...legacy?.artifacts},
          notices:[...(legacy?.notices || [])], since:legacy?.since};
        for (const [,change] of batch) {
          if (change.room) advance(delta.chats, change.room, change.seq);
          if (change.artifact) advance(delta.artifacts, change.artifact, change.version);
          if (change.notice) delta.notices.push(change.notice);
        }
        const options = {signal:AbortSignal.timeout(8_000)};
        if (legacy || batch.length) {
          options.method = 'POST';
          options.body = JSON.stringify(delta);
        }
        const snapshot = await api('/api/user-state', options);
        legacy = null;
        for (const [key] of batch) {
          pending.delete(key);
          try { localStorage.removeItem(key); } catch { /* 下次重发仍是相同的进度。 */ }
        }
        apply(snapshot);
        retry = false;
        // 首次恢复进度时，消息可能已经显示。只处理还在眼前的内容。
        if (!ready) { ready = true; checkVisibleReads(); }
      } while (again);
    } catch (error) {
      if (!retry) console.warn('已读进度暂未同步，将在恢复连接后重试', error);
      retry = true;
    } finally {
      running = false;
    }
  }

  function start() {
    legacy = previousReads();
    for (const key of Object.keys(localStorage)) {
      if (!key.startsWith(prefix)) continue;
      try { pending.set(key, JSON.parse(key.slice(prefix.length))); } catch { /* 保留无法解析的本地记录。 */ }
    }
    return sync();
  }

  function visible(element) {
    // 被搜索弹窗或全屏作品盖住的聊天仍有尺寸。只有前台、实际露出的页面才推进。
    return ready && !document.hidden && document.hasFocus() && !document.querySelector('dialog[open], .sidebar.open') &&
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

  return {start, sync, visible, chat, article, unseen, notice, retry: () => { if (retry) sync(); }};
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
window.addEventListener('focus', () => { checkVisibleReads(); userReads.sync(); });
document.addEventListener('visibilitychange', () => {
  if (!document.hidden) { checkVisibleReads(); userReads.sync(); }
});
window.addEventListener('online', userReads.sync);
