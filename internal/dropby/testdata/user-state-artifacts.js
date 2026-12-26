// 老浏览器留下了不存在的版次和未经服务器确认的已读提示，都不能盖住真实提醒。
localStorage.setItem('dropby-artifact-read:paper', '999');
localStorage.setItem('dropby-read-snapshot', JSON.stringify({artifacts:{paper:999}, notices:['work_failed']}));
localStorage.setItem('dropby-artifact-place:old@1', '{"index":8,"scrolled":true}');

window.addEventListener('DOMContentLoaded', async () => {
  const wait = async (test, stage) => {
    const start = performance.now();
    while (!await test()) {
      if (performance.now() - start > 5000) throw Error(stage);
      await new Promise(requestAnimationFrame);
    }
  };
  const snapshot = () => api('/api/user-state');
  const count = () => Number($('artifact-count').textContent);
  let error = '';
  try {
    await wait(() => roomData && !syncingMessages && !refreshTimer && count() === 1, '会话未打开或旧记录盖住未读');
    const initial = await snapshot();
    if (count() !== 1 || initial.artifacts.paper !== 1 || initial.artifacts.old || initial.notices.length ||
        JSON.stringify(initial).includes('scrolled')) throw Error('未沿用服务端记录或传输了阅读位置');
    $('show-artifacts').click();
    await wait(() => panelView === 'artifacts' && !move, '作品列表未打开');
    if (count() !== 1 || document.querySelectorAll('.shelf-aside em').length !== 1) throw Error('列表清除了新版提醒');
    await openArtifact('paper', 1, $('show-artifacts'), {});
    await wait(() => activePage?.version === 1 && !move, '未打开旧版');
    if (count() !== 1) throw Error('回看旧版清除了新版提醒');
    renderArtifact(0);
    await wait(async () => (await snapshot()).artifacts.paper === 2 && !count(), '最新版未记为已读');

    // 自动跟随到第 3 版时，搜索还在前面。只有关掉搜索并露出作品才推进。
    $('chat-search').click();
    await post('/api/conversations/'+selected+'/artifacts/paper', {base_version:2,title:'新版手稿'});
    await wait(() => activePage?.version === 3, '新版本未刷新');
    if (!$('global-search').open || count() !== 1 || (await snapshot()).artifacts.paper !== 2) throw Error('搜索遮挡时误读作品');
    $('global-search').close();
    await wait(async () => !count() && (await snapshot()).artifacts.paper === 3, '关闭搜索后未同步新版');
    closePanel();

    const button = document.querySelector('.work-notice');
    if (!button) throw Error('没有实际失败提示');
    button.click();
    await wait(async () => (await snapshot()).notices.includes('work_failed'), '点击未确认失败提示');
    await refresh();
    if (document.querySelector('.work-notice') || !roomData.reply_notice) throw Error('已看提示重现或失败记录丢失');
    if (JSON.parse(localStorage.getItem('dropby-artifact-place:old@1')).index !== 8) throw Error('阅读位置被覆盖');
  } catch (e) { error = e.message; }
  await fetch('/result?error='+encodeURIComponent(error), {method:'POST'});
});
