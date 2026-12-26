// 在首屏消息到达前先打开搜索，确认被挡住的消息不会提前清掉另一端的提醒。
window.addEventListener('DOMContentLoaded', async () => {
  const wait = async (test, message) => {
    const start = performance.now();
    while (!await test()) {
      if (performance.now() - start > 5000) throw Error(message);
      await new Promise(requestAnimationFrame);
    }
  };
  let error = '';
  try {
    $('chat-search').click();
    await wait(() => roomData && messages.length && stream.readyState === 1, '聊天未加载');
    const first = selected, other = state.conversations.find(c => c.id !== first);
    const last = latestLoadedSequence(), dot = () => document.querySelector('[data-id="'+other.id+'"] .unread');
    const snapshot = () => api('/api/user-state');
    if (!$('global-search').open || seen[first] || (await snapshot()).chats[first]) throw Error('搜索遮挡时误读');
    // 暂时拒收已读提交。此时本页能记录已读，独立的服务端回读尚未推进。
    const send = window.fetch;
    let attempts = 0;
    window.fetch = (url, options) => {
      if (url === '/api/user-state' && options?.method === 'POST') {
        attempts++;
        return Promise.reject(Error('模拟进度连接断开'));
      }
      return send(url, options);
    };
    $('global-search').close();
    await wait(() => attempts && seen[first] === last, '断线时本页进度丢失');
    if ((await snapshot()).chats[first]) throw Error('进度未隔离');
    window.fetch = send;
    window.dispatchEvent(new Event('online'));
    await wait(async () => (await snapshot()).chats[first] === last, '关闭搜索未推进聊天已读');

    // 另一端提交后只更新红点，不切走当前群，不丢失输入、焦点或消息节点。
    const input = $('message-input'), node = $('messages').lastElementChild;
    input.value = '这一段还没有写完'; input.focus();
    if (!dot()) throw Error('未读群缺少红点');
    await post('/api/user-state', {chats:{[other.id]:other.last_seq}});
    await wait(() => !dot(), '未收到另一端的已读变化');
    if (selected !== first || input.value !== '这一段还没有写完' || document.activeElement !== input ||
        node !== $('messages').lastElementChild || seen[first] !== last) throw Error('共享进度干扰了当前聊天');
  } catch (e) { error = e.message; }
  await fetch('/result?error='+encodeURIComponent(error), {method:'POST'});
});
