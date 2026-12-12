window.addEventListener('DOMContentLoaded', async () => {
  async function waitFor(test, label) {
    const start = performance.now();
    while (!test()) {
      if (performance.now() - start > 5000) throw Error(label);
      await new Promise(requestAnimationFrame);
    }
  }
  let error = '';
  try {
    const card = () => document.querySelector('.message-artifacts .artifact-card');
    await waitFor(card, '缺少网页卡片');
    const original = card();
    await waitFor(() => original.querySelector('.artifact-cover')?.naturalWidth, '静态首屏预览未显示');
    original.click();
    const frame = () => document.querySelector('#artifact-preview-pane iframe');
    const check = f => f?.contentDocument?.querySelector('input[data-loaded]');
    await waitFor(() => check(frame()), '网页未完成订阅');
    const other = document.createElement('iframe');
    other.src = frame().src;
    document.body.append(other);
    await waitFor(() => check(other), '独立网页未完成订阅');
    const sdk = frame().contentWindow.dropby;
    if ((await sdk.identity()).id !== 'user' || (await sdk.state.history()).length) throw Error('打开页面时已经产生操作记录');
    check(other).click();
    await waitFor(() => check(frame()).checked, '独立网页点击未同步到阅读器');
    await waitFor(() => original.querySelector('[data-summary]')?.textContent === '已整理', '卡片进度未更新');
    check(frame()).click();
    await waitFor(() => !check(other).checked, '阅读器点击未同步到另一页');
    if (card() !== original || (await sdk.state.history()).length !== 2) throw Error('重复记录或聊天重绘');
    other.remove();
  } catch (e) { error = e.stack || String(e); }
  await fetch('/result?error=' + encodeURIComponent(error), {method:'POST'});
});
