(() => {
  const step = sessionStorage.getItem('step'), first = sessionStorage.getItem('first');
  const text = '第一行\n第二行\n第三行\n第四行\n第五行';
  const request = window.fetch, open = indexedDB.open.bind(indexedDB);
  let release;
  const gate = new Promise(resolve => { release = resolve; });
  const wait = async test => {
    const start = performance.now();
    while (!test()) {
      if (performance.now() - start > 5000) throw Error('等待超时 ' + test);
      await new Promise(requestAnimationFrame);
    }
  };
  function restart(next) {
    sessionStorage.setItem('step', next);
    location.reload();
  }
  async function saved() {
    const db = await new Promise(resolve => { open('dropby-mac').onsuccess = e => resolve(e.target.result); });
    const read = db.transaction('session').objectStore('session').get('drafts');
    db.close();
    return new Promise(resolve => { read.onsuccess = () => resolve(new Map(read.result.rooms)); });
  }

  if (step === 'switch') {
    // 让切群发生在真正读到上次快照之前。只延迟首次打开，保存仍写入同一个库。
    indexedDB.open = name => {
      indexedDB.open = open;
      const db = open(name);
      db.addEventListener('success', event => {
        event.stopImmediatePropagation();
        gate.then(() => db.onsuccess(event));
      });
      return db;
    };
  } else if (step === 'early' || step === 'missing') {
    window.fetch = async (path, options) => {
      if (path === '/api/state') await gate;
      return request(path, options);
    };
  } else if (step === 'blocked') {
    indexedDB.open = () => {
      indexedDB.open = open;
      const req = {};
      queueMicrotask(() => req.onblocked());
      return req;
    };
  }

  window.addEventListener('DOMContentLoaded', async () => {
    let error = '';
    try {
      const input = $('message-input');
      function edit(body) {
        input.value = body;
        input.dispatchEvent(new Event('input'));
      }
      if (step === 'early' || step === 'missing') {
        await wait(() => drafts.has(step === 'missing' ? 'missing-room' : first));
        if (input.value) throw Error('会话未确定就显示了草稿');
        release();
      }
      await wait(() => roomData && !syncingMessages);
      if (!step) {
        await saveDropBySession();
        sessionStorage.setItem('first', selected);
        replyTo = messages.at(-1);
        edit(text);
        await saveDropBySession();
        return restart('switch');
      }
      if (step === 'switch') {
        await openRoom(state.conversations.find(c => c.id !== first).id);
        release();
        await wait(() => drafts.get(first)?.body === text);
        await openRoom(first);
        if (input.value !== text) throw Error('切群时空输入覆盖了旧稿');
        await saveDropBySession();
        localStorage.setItem('dropby-room', 'missing-room');
        return restart('early');
      }
      if (step === 'early') {
        if (selected !== first || input.value !== text || !$('reply-preview').textContent.includes('阿苇') ||
            input.clientHeight < input.scrollHeight - 1) throw Error('回退会话、引用作者或多行输入高度不正确');
        // 再把退出快照中的草稿移到不存在的群。回退到首群后不能把它当成本群的内容。
        drafts.set('missing-room', drafts.get(first));
        replyTo = null;
        edit('');
        await saveDropBySession();
        localStorage.setItem('dropby-room', 'missing-room');
        return restart('missing');
      }
      if (step === 'missing') {
        if (input.value || replyTo) throw Error('旧群草稿串到了其他群');
        await saveDropBySession();
        const old = await saved();
        if (old.size !== 1 || old.get('missing-room')?.body !== text) throw Error('遗失或复制了原群草稿');
        return restart('blocked');
      }
      // 读档失败时无新稿可直接退出，有新稿则重试读取，不能把其他群的原稿覆盖掉。
      await saveDropBySession();
      if (!(await saved()).has('missing-room')) throw Error('读档失败清空了旧稿');
      edit('读档失败后的新内容');
      await saveDropBySession();
      const recovered = await saved();
      if (!recovered.has('missing-room') || recovered.get(selected)?.body !== input.value) throw Error('未能保护新旧草稿');

      // 真实 POST 已落库，延迟将回执交给页面。旧稿应当清除，等待期间另写的新稿应当保留。
      for (const mode of ['success','edited','failed']) {
        let respond;
        window.fetch = async (path, options) => {
          if (!path.endsWith('/messages') || options.method !== 'POST') return request(path, options);
          const result = mode === 'failed' ? new Response('{}',{status:503}) : await request(path, options);
          return new Promise(resolve => { respond = () => resolve(result); });
        };
        edit('提交 ' + mode);
        const sent = sendMessage(input.value).catch(e => { if (mode !== 'failed') throw e; });
        await wait(() => respond);
        const saving = saveDropBySession();
        await new Promise(requestAnimationFrame);
        if (mode === 'edited') edit('下一条');
        respond();
        await Promise.all([sent,saving]);
        const expected = mode === 'edited' ? '下一条' : mode === 'failed' ? '提交 failed' : '';
        if (((await saved()).get(selected)?.body || '') !== expected || input.value !== expected) throw Error('发送回执处理错误 ' + mode);
      }
    } catch (e) { error = step + ' ' + e.message; }
    await request('/result?error='+encodeURIComponent(error), {method:'POST'});
  });
})();
