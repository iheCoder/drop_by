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
  } catch (e) { error = e.stack || String(e); }
  await fetch('/result?error=' + encodeURIComponent(error), {method:'POST'});
});
