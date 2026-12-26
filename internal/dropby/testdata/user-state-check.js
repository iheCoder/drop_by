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
    // 模拟另一端写入。当前窗口必须靠事件本身消除红点，不额外读进度接口。
    let pulls = 0;
    window.fetch = (url, options) => {
      if (url === '/api/user-state' && !options?.method) pulls++;
      return send(url, options);
    };
    await post('/api/user-state', {chats:{[other.id]:other.last_seq}});
    await wait(() => !dot(), '未收到另一端的已读变化');
    window.fetch = send;
    if (pulls) throw Error('已读推送触发了重复请求');
    if (selected !== first || input.value !== '这一段还没有写完' || document.activeElement !== input ||
        node !== $('messages').lastElementChild || seen[first] !== last) throw Error('共享进度干扰了当前聊天');

    // 技能页用 visibility 遮挡聊天。保持焦点和窗口尺寸不变，收到新消息后仅撤去遮挡。
    $('capability-page').hidden = false;
    await post('/api/conversations/'+first+'/messages',{body:'浏览技能时到达的消息'});
    await wait(() => latestLoadedSequence() > last, '技能页后面的新消息未载入');
    const latest = latestLoadedSequence();
    if (seen[first] !== last) throw Error('技能页下方的消息被误读');
    $('capability-page').hidden = true;
    await wait(async () => (await snapshot()).chats[first] === latest, '关闭技能页未自动推进已读');
  } catch (e) { error = e.message; }
  await fetch('/result?error='+encodeURIComponent(error), {method:'POST'});
});
