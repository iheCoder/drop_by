(() => {
  const send = window.fetch, prefix = 'dropby-pending-read:';
  const offline = sessionStorage.getItem('offline');
  const batches = [], sent = new Set();
  let interrupted = false, duplicate = false;
  if (!offline) {
    // 按正常作品编号长度构造超过 100 KiB 的旧记录。这里的旧 ID 在测试库里都无法匹配。
    localStorage.setItem('dropby-artifact-since','-1');
    for (let i=0; i<3500; i++) localStorage.setItem('dropby-artifact-read:artifact_'+String(i).padStart(16,'0'), '1');
  }
  window.fetch = async (path,options) => {
    if (path !== '/api/user-state') return send(path,options);
    if (offline) return new Response('{}',{status:503});
    const ids = options.body ? Object.keys(JSON.parse(options.body).artifacts || {}) : [];
    if (ids.length) {
      batches.push(new Blob([options.body]).size);
      if (batches.length === 2) {
        interrupted = true;
        return new Response('{}',{status:503});
      }
    }
    const response = await send(path,options);
    if (response.ok) for (const id of ids) {
      if (sent.has(id)) duplicate = true;
      sent.add(id);
    }
    return response;
  };
  window.addEventListener('DOMContentLoaded', async () => {
    const wait = async test => {
      const start = performance.now();
      while (!test()) {
        if (performance.now()-start > 5000) throw Error('等待超时 '+test);
        await new Promise(requestAnimationFrame);
      }
    };
    let error = '';
    try {
      await wait(() => roomData && !syncingMessages);
      if (!offline) {
        await wait(() => interrupted);
        window.dispatchEvent(new Event('online'));
        await wait(() => sent.size === 3500);
        if (duplicate || Math.max(...batches)>100*1024 || !(Number(localStorage.getItem('dropby-artifact-since'))>0)) {
          throw Error('分批提交、断点重试或提醒起点异常');
        }
        // 另一端推进已读。刷新前确认已经收到了缓存，之后进度接口始终返回 503。
        const other = state.conversations.find(c=>c.id!==selected);
        await post('/api/user-state',{chats:{[other.id]:other.last_seq},since:1704067200000});
        await wait(() => JSON.parse(localStorage.getItem('dropby-read-snapshot') || '{}').chats?.[other.id] === other.last_seq);
        localStorage.setItem('dropby-read-reply-notices','["old"]');
        localStorage.setItem(prefix+JSON.stringify({notice:'recent'}),'1');
        localStorage.setItem(prefix+JSON.stringify({artifact:'read',version:2}),'1');
        sessionStorage.setItem('offline',other.id);
        location.reload();
        return;
      }
      const article = {id:'read', version:2, created_at:new Date(Date.now()+1000).toISOString()};
      if (!seen[offline] || document.querySelector('[data-id="'+offline+'"] .unread') ||
          !readReplyNotices.has('old') || !readReplyNotices.has('recent') ||
          userReads.unseen(article) || !userReads.unseen({...article,version:3})) throw Error('刷新后没有恢复已知进度');
      // 先扣住第 1 条的回执，再连续推进到第 100 条。旧回执只能清理已确认的位置，
      // 接下来第 100 条提交失败时必须仍有一个可重发的本机键。
      let acknowledgeFirst, retried = false;
      window.fetch = async (path,options) => {
        if (path === '/api/user-state' && options.body) {
          const position = JSON.parse(options.body).chats['test-room'];
          if (position === 1) {
            await new Promise(resolve => { acknowledgeFirst = resolve; });
            return new Response(JSON.stringify({chats:{'test-room':1},artifacts:{},notices:[],since:1704067200000}));
          }
          if (position === 100) {
            retried = true;
            return new Response('{}',{status:503});
          }
        }
        // 重连后允许前面的历史批次先成功，才能到达新位置所在的批次。
        return send(path,options);
      };
      userReads.chat('test-room',1);
      await wait(() => acknowledgeFirst);
      for (let seq=2; seq<=100; seq++) userReads.chat('test-room',seq);
      acknowledgeFirst();
      await wait(() => retried);
      const keys = Object.keys(localStorage).filter(k=>k.startsWith(prefix)&&k.includes('test-room'));
      if (keys.length!==1 || JSON.parse(keys[0].slice(prefix.length)).seq!==100) throw Error('补交位置未合并');
    } catch (e) { error = e.message; }
    await send('/result?error='+encodeURIComponent(error),{method:'POST'});
  });
})();
