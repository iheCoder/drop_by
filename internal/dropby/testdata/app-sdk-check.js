window.addEventListener('DOMContentLoaded', async () => {
  function assert(ok, message) {
    if (!ok) throw Error(message);
  }
  async function fails(promise, status, message) {
    try { await promise; } catch (e) {
      if (e.status === status) return;
      throw e;
    }
    throw Error(message);
  }
  async function openPage() {
    const frame = document.createElement('iframe');
    const loaded = new Promise(resolve => frame.onload = resolve);
    frame.src = appPreviewURL(roomData.artifacts[0]);
    document.body.append(frame);
    await loaded;
    return frame.contentWindow;
  }
  let error = '';
  try {
    while (!roomData?.artifacts.length) await new Promise(requestAnimationFrame);
    const page = await openPage(), other = await openPage();
    const sdk = page.dropby, mine = sdk.state, theirs = other.dropby.state;
    await theirs.set('meeting', {time:'10:00', place:'北京'});
    const original = await mine.read([]);
    await theirs.set('meeting.time','11:00');
    await mine.set('meeting.place','上海');
    await fails(mine.set('meeting.time','10:30'),409,'保存地点掩盖了时间冲突');
    const meeting = await theirs.get('meeting');
    assert(meeting.time === '11:00' && meeting.place === '上海','独立修改未合并');

    // 一次提交包含刚读到的时间和较早读取的地点。较早的地点仍有效，不能误拒时间。
    await theirs.set('meeting.time','12:00');
    await mine.get(['meeting','time']);
    await mine.patch([{path:'meeting.time',value:'12:30'}, {path:'meeting.place',value:'苏州'}]);
    await fails(mine.remove('meeting.time',{base:original.revision}),409,'显式依据被替换');

    // 本次只把地点读到最新，不能让同批次过期的时间也通过检查。
    await theirs.get('meeting');
    await theirs.set('meeting.time','13:00');
    await mine.get('meeting.place');
    await fails(mine.set('meeting.time','过期'),409,'局部读取推进了另一个字段');
    await sdk.describe();
    await sdk.invoke('ping');
    await fails(mine.patch([{path:'meeting.place',value:'杭州'}, {path:'meeting.time',remove:true}]),409,'批量修改漏掉冲突');
    assert((await theirs.get('meeting.place')) === '苏州','冲突时写入了部分数据');
    await fails(mine.remove('meeting'),409,'局部读取授权了整个父对象的覆盖');

    // 真实订阅只更新所订阅的子树。父级被整体替换后，旧子项依旧不能写入。
    await mine.get('meeting');
    await theirs.get('meeting');
    await theirs.set('meeting',{time:'14:00',place:'广州'});
    await new Promise((resolve,reject) => {
      const off = mine.subscribe('meeting.place', () => { off(); resolve(); },reject);
    });
    await fails(mine.set('meeting.time','14:30'),409,'地点订阅掩盖父对象变化');
    await mine.set('meeting.place','深圳');
    await mine.get('meeting');
    await mine.set('meeting.time','15:00');
    assert((await theirs.get('meeting.time')) === '15:00','重新读取后仍不能保存');

    // 键按段区分。数组中的含点键和空键不能与点分路径相互推进。
    await theirs.set(['meeting.time',''],1);
    await mine.get('meeting.time');
    await fails(mine.set(['meeting.time',''],2),409,'带点键被当成了子路径');

    // 让一次 HTTP 请求真正提交，再丢掉响应。订阅看到新版本后，重试仍应
    // 取回最初的回执。重开网页后也不能重复执行或覆盖期间的其他操作。
    const originalFetch = page.fetch.bind(page);
    function disconnect(afterCommit) {
      page.fetch = async (url,options) => {
        if (JSON.parse(options.body).op !== 'patch') return originalFetch(url,options);
        page.fetch = originalFetch;
        if (afterCommit) {
          const response = await originalFetch(url,options);
          assert(response.ok,'首次提交未成功');
          await response.json();
        }
        throw Object.assign(Error('断开连接'),{status:0});
      };
    }
    const retry = state => state.set('done',true,{requestId:'lost'});
    const before = (await mine.read([])).revision;
    disconnect(true);
    await fails(retry(mine),0,'应当丢失第一次响应');
    await new Promise((resolve,reject) => {
      const off = mine.subscribe('done', value => { off(); value ? resolve() : reject(Error('没有读到已保存的勾选')); },reject);
    });
    assert((await retry(mine)).revision === before+1,'订阅后没有取回首次回执');
    await theirs.get('done');
    await theirs.set('done',false);
    const reopened = (await openPage()).dropby.state;
    assert((await retry(reopened)).revision === before+1,'重开网页后没有取回首次回执');
    await fails(reopened.set('done',false,{requestId:'lost'}),400,'操作号允许更改内容');
    await fails(reopened.set('done',true,{requestId:'lost',base:before}),400,'自动依据被替换为显式依据');
    const check = await theirs.read('done');
    assert(!check.value && check.revision === before+2,'重试实际写入了数据');

    // 如果首次请求没有送达，回执表是空的。重试必须沿用断网前的依据，
    // 否则重新读取之后会把其他页面刚写入的内容覆盖掉。
    const resend = () => mine.set('note','原来的草稿',{requestId:'offline'});
    disconnect(false);
    await fails(resend(),0,'断网请求本应失败');
    await fails(mine.set('note','改过的草稿',{requestId:'offline'}),400,'未确认的操作允许复用编号变更内容');
    await theirs.set('note','另一页的修改');
    await mine.get('note');
    await fails(resend(),409,'未送达的请求在重试时更换了依据');
    assert(await theirs.get('note') === '另一页的修改','重试覆盖了新内容');

    // 等服务器真的返回快照后，扣住第一次响应。另一页写入、较新的读取
    // 交付后再放行，复现网络乱序，不依赖 sleep 或某次请求恰好比较慢。
    function delayRead() {
      const ready = Promise.withResolvers(), resume = Promise.withResolvers();
      page.fetch = async (url,options) => {
        if (JSON.parse(options.body).op !== 'read') return originalFetch(url,options);
        page.fetch = originalFetch;
        const response = await originalFetch(url,options);
        ready.resolve();
        await resume.promise;
        return response;
      };
      return {ready:ready.promise, resume:resume.resolve};
    }
    function subscribedTime() {
      return new Promise((resolve,reject) => {
        const off = mine.subscribe('meeting.time', value => { off(); resolve(value); },reject);
      });
    }
    const readTime = async () => (await mine.read('meeting.time')).value;
    const readMeeting = async () => (await mine.get('meeting')).time;
    const stale = [];
    for (const [label,slow,fast] of [
      ['同一字段', readTime, readTime],
      ['先读父对象', readMeeting, readTime],
      ['先读子字段', readTime, readMeeting],
      ['订阅晚到', subscribedTime, readTime],
      ['主动读取晚到', readTime, subscribedTime],
    ]) {
      await theirs.get('meeting');
      await theirs.set('meeting.time','10:00');
      const held = delayRead();
      const first = slow();
      await held.ready;
      await theirs.set('meeting.time','11:00');
      assert(await fast() === '11:00',label+'没有读到新值');
      held.resume();
      const shown = await first;
      if (shown !== '11:00') stale.push(label);
      await mine.set('meeting.time',shown === '11:00' ? '11:30' : '10:30');
    }
    assert(!stale.length,'晚到的旧响应导致覆盖，'+stale.join('、'));

    // 读写交错时也不能让旧值回到页面。删除后补读必须保留 found=false。
    const held = delayRead();
    const delayed = mine.read('meeting.time');
    await held.ready;
    await mine.remove('meeting.time');
    held.resume();
    assert(!(await delayed).found,'删除后仍然交付了旧值');

    // 不相关的返回不应让请求重发，或把其他人后来修改的地点当成已经看过。
    const place = delayRead();
    const oldPlace = mine.read('meeting.place');
    await place.ready;
    await theirs.get('meeting');
    await theirs.set('meeting.place','南京');
    const time = await mine.read('meeting.time');
    place.resume();
    const location = await oldPlace;
    assert(location.revision < time.revision && location.value === '深圳','无关的字段触发了补读');
    await fails(mine.set('meeting.place','苏州'),409,'时间读取覆盖了地点的旧依据');
  } catch (e) { error = e.stack || String(e); }
  await fetch('/result?error=' + encodeURIComponent(error), {method:'POST'});
});
