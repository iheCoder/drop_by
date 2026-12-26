'use strict';

// 已读只由服务端持久化。聊天照常加载，第一次拿到进度前暂不显示未经确认的红点。
const seen = {}, readReplyNotices = new Set();
const userReads = (() => {
  const positions = {chats:seen, artifacts:{}}, failed = new Map();
  let since = 0, needsRead = true;
  document.documentElement.classList.add('loading-reads');

  // 回执和推送可能交错到达，较早的值不能让已读倒退。
  function advance(records, id, value) {
    if (value <= (records[id] || 0)) return false;
    records[id] = value;
    return true;
  }

  function acknowledge(id) {
    if (readReplyNotices.has(id)) return;
    readReplyNotices.add(id);
    if (id === roomData?.reply_notice?.work_id) $('messages').querySelector('.work-notice')?.remove();
  }

  function receive(snapshot) {
    let chatsChanged = false, articlesChanged = since !== snapshot.since;
    since = snapshot.since;
    needsRead = false;
    for (const [id, seq] of Object.entries(snapshot.chats)) {
      if (advance(seen, id, seq)) chatsChanged = true;
    }
    for (const [id, version] of Object.entries(snapshot.artifacts)) {
      if (advance(positions.artifacts, id, version)) articlesChanged = true;
    }
    for (const id of snapshot.notices) acknowledge(id);
    if (chatsChanged && state.conversations.length) renderSidebar();
    if (articlesChanged && roomData) refreshBadges();
    document.documentElement.classList.remove('loading-reads');
  }

  // 打开和重连时读取全部进度，平时只提交刚看过的一项。
  async function request(kind, id) {
    const options = {signal:AbortSignal.timeout(8_000)};
    if (kind) {
      const value = kind === 'notices' ? [id] : {[id]:positions[kind][id]};
      options.method = 'POST';
      options.body = JSON.stringify({[kind]:value});
    }
    try {
      receive(await api('/api/user-state', options));
    } catch (error) {
      // 只在本页记住失败的项目。恢复时直接取最新位置，退出或刷新就放弃。
      if (!failed.size) console.warn('已读进度暂未同步', error);
      if (kind) failed.set(kind + ':' + id, [kind, id]);
      else needsRead = true;
      document.documentElement.classList.remove('loading-reads');
    }
  }

  // 每次写入也会返回全部已读，补交时无需另发读取请求。
  function sync() {
    if (!failed.size) return request();
    for (const [kind, id] of failed.values()) request(kind, id);
    failed.clear();
  }

  function visible(element) {
    return !document.hidden && document.hasFocus() && !document.querySelector('dialog[open], .sidebar.open') &&
      !element.closest('[inert]') && element.getClientRects().length && getComputedStyle(element).visibility === 'visible';
  }

  function chat(room, seq) {
    if (advance(seen, room, seq)) request('chats', room);
  }

  // 阅读器可能在后台自动跟到新版。等这一版真正展示出来再推进，读旧版不清新版。
  function article() {
    if (!activePage || !visible(pane) || !advance(positions.artifacts, activePage.id, activePage.version)) return;
    request('artifacts', activePage.id);
    return true;
  }

  function notice(id) {
    acknowledge(id);
    request('notices', id);
  }

  const unseen = a => since > 0 && Date.parse(a.created_at) > since && a.version > (positions.artifacts[a.id] || 0);
  return {sync, receive, visible, chat, article, unseen, notice, retry: () => { if (failed.size || needsRead) sync(); }};
})();

// 关闭遮挡或重新切回前台时，即使没有下一条新消息，也要重新判断。
function checkVisibleReads() {
  updateLatestButton();
  if (userReads.article()) refreshBadges();
}
document.addEventListener('close', checkVisibleReads, true);
window.addEventListener('focus', checkVisibleReads);
document.addEventListener('visibilitychange', checkVisibleReads);
window.addEventListener('online', userReads.retry);

// 窄屏侧栏、详情和技能页可能遮住聊天，开关时主区域的尺寸和焦点都不变。
const chatCover = new MutationObserver(checkVisibleReads);
chatCover.observe($('sidebar'), {attributeFilter:['class']});
chatCover.observe($('inspector'), {attributeFilter:['hidden']});
chatCover.observe($('main'), {attributeFilter:['inert']});
chatCover.observe($('capability-page'), {attributeFilter:['hidden']});
