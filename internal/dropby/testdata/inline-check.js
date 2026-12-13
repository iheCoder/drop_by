window.addEventListener('DOMContentLoaded', async () => {
  let frame, report, error = '';
  window.addEventListener('message', e => {
    if (e.data?.probe && document.querySelector('.inline-artifact iframe')?.contentWindow === e.source) report = e.data;
  });
  async function wait(test,label) {
    const start = performance.now();
    while (!test()) {
      if (performance.now() - start > 5000) throw Error(label + ' ' + JSON.stringify(report));
      await new Promise(requestAnimationFrame);
    }
  }
  try {
    const inside = () => document.querySelector('.message-artifacts .inline-artifact iframe');
    await wait(() => frame = inside(), '消息没有加载网页');
    const ping = action => frame.contentWindow.postMessage(action,'*');
    if (frame.contentDocument || document.querySelectorAll('.message-artifacts iframe').length !== 1) throw Error('沙箱或普通预览错误');
    await wait(() => frame.offsetHeight === 108 && report?.checked === false,'没有收到首屏');
    ping('grow');
    await wait(() => frame.offsetHeight === 208,'增加内容被裁掉');
    ping('shrink');
    await wait(() => frame.offsetHeight === 88,'删除后仍留空');
    ping('check');
    const summary = () => document.querySelector('.message-artifacts [data-summary]')?.textContent;
    await wait(() => summary() === '已整理','点击没有更新同一份作品的预览');
    await sendMessage('我打包好了');
    await wait(() => $('messages').textContent.includes('我打包好了'),'新消息未出现');
    report = null;
    ping('probe');
    await wait(() => report?.draft === '半句话' && report.checked && inside() === frame,'新消息打断了原网页');
    document.querySelector('.inline-open').click();
    const full = () => document.querySelector('#artifact-preview-pane iframe')?.contentDocument?.querySelector('input');
    await wait(() => full()?.checked,'展开后未读取到同一份进度');
    full().click();
    await wait(() => report?.checked === false && summary() === '', '完整网页操作没有同步回来');

    $('version-trigger').click();
    await wait(() => document.querySelector('.app-log section'),'未发现操作记录');
    document.querySelector('.add-slot').click();
    document.querySelector('.app-archive form input').value = '独立清单';
    document.querySelector('.app-archive form').requestSubmit();
    await wait(() => inside() && inside() !== frame,'切换存档后仍显示旧页');
    await wait(() => report?.slot === '独立清单' && report.checked === false,'没有切换到对应的存档');
  } catch(e) { error = e.stack || String(e); }
  await fetch('/result?error=' + encodeURIComponent(error), {method:'POST'});
});
