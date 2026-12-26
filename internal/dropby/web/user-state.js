'use strict';

// 每个窗口保留自己的聊天和草稿，只共享已经看过的内容。旧版的整份本地记录
// 留作迁移来源，不再整份写回，避免一个旧标签页抹掉另一个标签页的新进度。
const seen = {};
const userReads = (() => {
  const prefix = 'dropby-pending-read:';
  const pending = new Map();
  let legacy, running = false, again = false, retry = false, ready = false;

  function advance(chats, id, seq) {
    if (!Number.isSafeInteger(seq) || seq <= (chats[id] || 0)) return false;
    chats[id] = seq;
    return true;
  }

  function previousReads() {
    const chats = {};
    try {
      for (const [id, seq] of Object.entries(JSON.parse(localStorage.getItem('dropby-seen') || '{}'))) {
        advance(chats, id, seq);
      }
    } catch { /* 旧键损坏不应阻止从其他端恢复。 */ }
    return {chats};
  }

  function apply(snapshot) {
    let changed = false;
    for (const [id, seq] of Object.entries(snapshot.chats)) {
      if (advance(seen, id, seq)) changed = true;
    }
    if (changed && state.conversations.length) renderSidebar();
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
        const delta = {chats:{...legacy?.chats}};
        for (const [,change] of batch) advance(delta.chats, change.room, change.seq);
        const options = {signal:AbortSignal.timeout(8_000)};
        if (Object.keys(delta.chats).length) {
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
        if (!ready) { ready = true; updateLatestButton(); }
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

  return {start, sync, visible, chat, retry: () => { if (retry) sync(); }};
})();

// 关闭遮挡或重新切回前台时，即使没有下一条新消息，也要重新判断。
document.addEventListener('close', updateLatestButton, true);
// 窄屏的侧栏和详情是覆盖层，开关时聊天容器的尺寸可能完全不变。
const chatCover = new MutationObserver(updateLatestButton);
chatCover.observe($('sidebar'), {attributeFilter:['class']});
chatCover.observe($('inspector'), {attributeFilter:['hidden']});
chatCover.observe($('main'), {attributeFilter:['inert']});
window.addEventListener('focus', () => { updateLatestButton(); userReads.sync(); });
document.addEventListener('visibilitychange', () => {
  if (!document.hidden) { updateLatestButton(); userReads.sync(); }
});
window.addEventListener('online', userReads.sync);
