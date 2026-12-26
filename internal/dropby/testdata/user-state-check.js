// 已读请求暂时都挂起，聊天接口照常工作。浏览器遗留的记录不应再次上传。
const oldRead = 'dropby-pending-read:{"room":"old","seq":999}';
localStorage.setItem(oldRead, '1');
const realFetch = window.fetch, reads = '/api/user-state';
let release;
const blocked = new Promise(resolve => { release = resolve; });
const writes = [];
window.fetch = async (url, options) => {
  if (url !== reads) return realFetch(url, options);
  if (options.body) writes.push(JSON.parse(options.body));
  await blocked;
  throw Error('模拟进度服务不可用');
};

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
    await wait(() => roomData && messages.length && stream.readyState === 1, '进度请求阻塞了聊天');
    const first = selected, other = state.conversations.find(c => c.id !== first);
    const dot = () => document.querySelector('[data-id="'+other.id+'"] .unread');
    const snapshot = () => realFetch(reads).then(r => r.json());
    if (writes.length || seen[first] || seen.old) throw Error('搜索遮挡时误读或导入了旧记录');

    // 发出并回读一条真实消息。同步失败只影响服务端进度，当前页面仍然记录最新位置。
    $('global-search').close();
    const input = $('message-input');
    input.value = '进度库出错时的消息';
    input.dispatchEvent(new Event('input'));
    $('send').click();
    await wait(() => !sending && messages.at(-1)?.body === '进度库出错时的消息', '聊天未能收发');
    const last = latestLoadedSequence();
    release();
    await wait(() => !document.documentElement.classList.contains('loading-reads'), '已读请求未结束');
    if (seen[first] !== last || (await snapshot()).chats[first] || writes.at(-1)?.chats?.[first] !== last)
      throw Error('未隔离本页与服务端的进度');
    if (localStorage.getItem(oldRead) !== '1' || localStorage.getItem('dropby-read-snapshot') ||
        Object.keys(localStorage).some(k => k !== oldRead && k.startsWith('dropby-pending-read:')))
      throw Error('改写了浏览器已读存储');

    // 重连只需要提交这个群最新的序号。另一端读了其他群则直接收到推送。
    const requests = [];
    window.fetch = (url, options) => {
      if (url === reads) requests.push(options.body);
      return realFetch(url, options);
    };
    input.value = '这一段还没有写完'; input.focus();
    window.dispatchEvent(new Event('online'));
    await wait(async () => (await snapshot()).chats[first] === last, '恢复后没有补交最新进度');
    if (requests.length !== 1 || requests[0] !== JSON.stringify({chats:{[first]:last}}) || !dot())
      throw Error('补交了多余记录或丢失未读提醒');

    const node = $('messages').lastElementChild;
    await realFetch(reads, {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({chats:{[other.id]:other.last_seq}})});
    await wait(() => !dot(), '未收到另一端的已读变化');
    if (requests.length !== 1 || selected !== first || input.value !== '这一段还没有写完' ||
        document.activeElement !== input || node !== $('messages').lastElementChild || !$('message-sync-notice').hidden)
      throw Error('推送引起重复请求或打断了聊天');

    // 技能页通过 visibility 遮住聊天，撤掉遮挡时焦点和窗口尺寸都不变。
    $('capability-page').hidden = false;
    await post('/api/conversations/'+first+'/messages',{body:'浏览技能时到达的消息'});
    await wait(() => latestLoadedSequence() > last, '技能页后面的新消息未载入');
    const latest = latestLoadedSequence();
    if (seen[first] !== last) throw Error('技能页下方的消息被误读');
    $('capability-page').hidden = true;
    await wait(async () => (await snapshot()).chats[first] === latest, '关闭技能页未自动推进已读');
  } catch (e) { error = e.message; }
  await realFetch('/result?error='+encodeURIComponent(error), {method:'POST'});
});
