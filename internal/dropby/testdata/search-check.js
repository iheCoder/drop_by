window.addEventListener('DOMContentLoaded', async () => {
  const originalFetch = window.fetch;
  let error = '';
  try {
    const check = (ok, message) => { if (!ok) throw new Error(message); };
    const waitFor = async (test, message) => {
      const start = performance.now();
      while (!test()) {
        check(performance.now() - start < 5000, message);
        await new Promise(requestAnimationFrame);
      }
    };
    await waitFor(() => roomData, '未载入聊天');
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

    // 先点历史消息，再定位页面里已有的引用。等旧响应真正处理完再断言落点，
    // 防止只验证了中途滚动、没有发现最后被旧消息带走。
    // 只挂起第一个匹配的请求，后一次即使也在打开同一群，仍能先完成。
    function delayNext(part) {
      let release, waiting = true;
      const gate = new Promise(resolve => { release = resolve; });
      window.fetch = async (path, options) => {
        const response = originalFetch(path, options);
        if (waiting && path.includes(part)) {
          waiting = false;
          await gate;
        }
        return response;
      };
      return release;
    }
    const release = delayNext('around=item1');
    const before = roomData;
    const refresh = loadConversation(room, true);
    const old = openSearchHit({type:'message', room, id:'item1'});
    await jumpToMessage('item60');
    release();
    await Promise.all([old, refresh]);
    check(roomData !== before, '原地跳转不应丢掉同一会话的实时更新');
    check($('message-item60')?.classList.contains('highlight') && !$('message-item1'), '慢请求覆盖了后来选中的引用消息');

    // 两次导航可能来自不同入口。按引用等待原文时，新打开的朋友资料不能被关掉。
    const releaseQuote = delayNext('around=item1');
    const quote = jumpToMessage('item1');
    const friend = state.members[0].id;
    await openSearchHit({type:'friend', id:friend});
    releaseQuote();
    await quote;
    const keptProfile = panelView === 'profile:' + friend;

    // 搜索仍在等响应时，从头像进入资料、编辑朋友或开始建群。旧请求不能
    // 清空表单，也不能在窗口背后换群。收集各入口结果，方便同时定位遗漏。
    const lost = [];
    for (const view of ['朋友资料','编辑朋友','个人资料','新群']) {
      await openRoom(room);
      const profile = view === '朋友资料';
      const resume = delayNext(profile ? 'around=item1' : '/api/conversations/' + other + '?');
      const opening = openSearchHit(profile ? {type:'message',room,id:'item1'} : {type:'chat',id:other});
      let field;
      if (profile) fullProfile(friend);
      else if (view === '新群') {
        startGroup();
        $('member-options').querySelector('input').click();
      } else {
        if (view === '编辑朋友') editProfile(friend);
        else editAccount();
        field = document.querySelector('#profile-form textarea[name=profile], #account-form input[name=name]');
        field.value = '尚未保存';
      }
      resume();
      await opening;
      const intact = profile ? panelView === 'profile:' + friend : $('workspace-page').open &&
        (field ? field.isConnected && field.value === '尚未保存' : groupSelection.includes(friend));
      if (!intact || !current()) lost.push(view);
      closeWorkspace(); closePanel();
    }
    check(!lost.length, '旧跳转覆盖了' + lost.join('、'));

    // 资料的后台重绘不代表用户改变主意，不应取消后来发起的搜索。
    fullProfile(friend);
    const resumeSearch = delayNext('around=item1');
    const pending = openSearchHit({type:'message',room,id:'item1'});
    delete $('panel-content').dataset.profileSignature;
    await loadConversation(room,true);
    resumeSearch();
    await pending;
    check($('message-item1') && !panelView, '后台资料更新取消了搜索');

    // 后来从侧栏选中相同目标群，也不能接着打开先前搜索的作品。
    const releaseRoom = delayNext('/api/conversations/' + other + '?');
    const work = openSearchHit({type:'product', room:other, id:'work', version:1});
    await openRoom(other);
    let requestedWork = false;
    window.fetch = (path, options) => {
      if (path.includes('/api/artifacts/work')) requestedWork = true;
      return originalFetch(path, options);
    };
    releaseRoom();
    await work;
    check(keptProfile && !requestedWork, '旧请求覆盖朋友资料=' + !keptProfile + '，误开作品=' + requestedWork);
    window.fetch = originalFetch;

    // 首屏 60 条。新消息插到前面后，仍须能接上本轮的第 61 条。
    const path = '/api/conversations/' + other + '/messages';
    const input = $('search-query'), list = $('search-results');
    const rows = () => [...list.querySelectorAll('strong')].map(el => el.textContent);
    $('chat-search').click();
    async function search(count) {
      input.value = '半导体';
      input.dispatchEvent(new Event('input'));
      await waitFor(() => !list.inert && $('search-status').textContent === '找到 ' + count + ' 条结果', '未刷新到 ' + count + ' 条');
      check(list.childElementCount === 60, '首屏应按需渲染');
    }
    await search(61);
    await post(path, {body:'半导体 62'});
    list.scrollTop = list.scrollHeight;
    await waitFor(() => list.childElementCount > 60, '未加载下一页');
    check(rows().length === 61 && new Set(rows()).size === 61 && rows().at(-1) === '半导体 1', '插入新消息后翻页重漏 ' + rows().slice(-3));

    // 用接龙作为首条命中。改掉接龙内容后，用方向键跨页仍能逐条选到原有消息。
    const chain = await post(path, {body:'行业接龙', card:{kind:'chain',first_entry:'半导体 63'}});
    await search(63);
    await api(path + '/' + chain.id + '/card-entry', {method:'PUT',body:JSON.stringify({entry:'别的行业'})});
    list.children[59].click();
    for (let i = 60; i < 63; i++) {
      input.dispatchEvent(new KeyboardEvent('keydown', {key:'ArrowDown',bubbles:true}));
      check(list.children[i]?.getAttribute('aria-selected') === 'true', '键盘跨页丢失第 ' + (i+1) + ' 个结果');
    }
    check(new Set(rows()).size === 63 && rows().at(-1) === '半导体 1', '接龙改动后翻页重漏');
    await search(62);
    check(rows()[0] === '半导体 62', '再次搜索没有反映新增消息和接龙修改');
  } catch (e) {
    error = e.stack || String(e);
  }
  await originalFetch('/result?error=' + encodeURIComponent(error), {method:'POST'});
});
