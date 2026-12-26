// 首次同步迟迟不返回。保留真正的聊天请求，等消息发出后再让进度请求失败。
const originalFetch = window.fetch;
let failProgress;
window.fetch = (url, options) => url === '/api/user-state'
  ? new Promise((resolve, reject) => { failProgress = () => reject(Error('模拟进度库不可用')); })
  : originalFetch(url, options);

window.addEventListener('DOMContentLoaded', async () => {
  const wait = async (test, reason) => {
    const start = performance.now();
    while (!await test()) {
      if (performance.now() - start > 5000) throw Error(reason);
      await new Promise(requestAnimationFrame);
    }
  };
  let error = '';
  try {
    await wait(() => failProgress && roomData && messages.length, '首屏聊天被进度请求阻塞');
    const input = $('message-input');
    input.value = '进度库出错时的消息';
    input.dispatchEvent(new Event('input'));
    $('send').click();
    await wait(() => messages.at(-1)?.body === '进度库出错时的消息' && !sending, '聊天未能发出或回读');
    const last = latestLoadedSequence();
    failProgress();
    await wait(() => seen[selected] === last && Object.keys(localStorage).some(k => k.startsWith('dropby-pending-read:')),
      '同步失败时未在本机保留已读');
    input.value = '保留这段草稿';
    window.fetch = originalFetch;
    window.dispatchEvent(new Event('online'));
    await wait(async () => (await api('/api/user-state')).chats[selected] === last, '进度恢复后未能补交');
    if (input.value !== '保留这段草稿' || !$('message-sync-notice').hidden) throw Error('进度故障打断聊天');
  } catch (e) { error = e.message; }
  await originalFetch('/result?error='+encodeURIComponent(error), {method:'POST'});
});
