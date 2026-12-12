window.addEventListener('DOMContentLoaded', async () => {
  const originalFetch = window.fetch;
  let error = '';
  try {
    const check = (ok, message) => { if (!ok) throw new Error(message); };
    while (!roomData) await new Promise(requestAnimationFrame);
    const room = state.conversations.find(c => c.name === '测试群').id;
    const other = state.conversations.find(c => c.id !== room).id;
    await openRoom(room);
    $('message-input').value = '本群草稿';
    const current = () => selected === room && roomData.conversation.id === room &&
      localStorage.getItem('dropby-room') === room && $('room-title').textContent === '测试群' &&
      $('message-item61') && $('message-input').value === '本群草稿';

    // 目标群的请求先挂起再失败。在等待和失败后分别检查页面、草稿和实际 POST 地址。
    for (const hit of [{type:'chat', id:other}, {type:'product', id:'work', version:1}, {type:'message', id:'old'}]) {
      let fail, sent;
      window.fetch = (path, options) => {
        if (options?.method === 'POST') {
          sent = path;
          return Promise.reject(new Error('拦截测试发送'));
        }
        if (path.startsWith('/api/conversations/' + other + '?')) {
          return new Promise((_, reject) => { fail = () => reject(new Error('模拟断网')); });
        }
        return originalFetch(path, options);
      };
      const opening = openSearchHit({...hit, room:other}).catch(e => e.message);
      check(current(), hit.type + ' 请求完成前提前切换会话');
      fail();
      check(await opening === '模拟断网', '没有触发预期的网络错误');
      await sendMessage('继续发言').catch(e => { if (e.message !== '拦截测试发送') throw e; });
      check(current() && sent === '/api/conversations/' + room + '/messages', hit.type + ' 打开失败后错群或丢草稿 ' + sent);
    }
    window.fetch = originalFetch;
    await openRoom(other);
    check(selected === other && !$('message-input').value, '切换成功后仍保留上一群的草稿');
    await openRoom(room);
    check(current(), '回到原群时没有恢复草稿');
  } catch (e) {
    error = e.stack || String(e);
  }
  await originalFetch('/result?error=' + encodeURIComponent(error), {method:'POST'});
});
