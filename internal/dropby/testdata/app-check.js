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

    // 通过实际抽屉创建一份空白存档，再切回原局。卡片、订阅与应用始终指向同一局。
    $('version-trigger').click();
    await waitFor(() => document.querySelector('.app-log section'), '没有进度时间线');
    document.querySelector('.add-slot').click();
    document.querySelector('.app-archive form input').value = '第二局';
    document.querySelector('.app-archive form').requestSubmit();
    await waitFor(() => check(frame()) && frame().contentWindow.dropby.instance === '第二局', '没有进入新存档');
    carryArtifactQuote();
    if (artifactQuoteDraft?.instance !== '第二局') throw Error('邀请成员时引用没有指向当前局');
    check(frame()).click();
    await waitFor(() => original.querySelector('[data-summary]')?.textContent === '第二局 · 已整理', '新局卡片没有进度');
    $('version-trigger').click();
    await waitFor(() => document.querySelector('.app-archive select')?.options.length === 2, '没有列出两份存档');
    const slots = document.querySelector('.app-archive select');
    slots.value = '';
    slots.dispatchEvent(new Event('change'));
    await waitFor(() => check(frame()) && frame().contentWindow.dropby.instance === '', '未切回默认局');
    if (check(frame()).checked) throw Error('存档间状态串联');
    $('version-trigger').click();
    await waitFor(() => document.querySelectorAll('.app-log section').length === 3, '操作记录被覆盖');
    const yes = window.confirm;
    window.confirm = () => true;
    document.querySelector('.app-log section:nth-child(2) button').click();
    window.confirm = yes;
    await waitFor(() => check(frame()).checked && document.querySelectorAll('.app-log section').length === 4,'恢复后当前页面或历史没有更新');
    document.querySelector('.app-archive .versions').click();
    await waitFor(() => document.querySelector('#edit-history [data-action="artifact-version"]'), '无法从进度历史切换到网页版本');
    $('edit-history').remove();
    await sendMessage('一起来第二局。');
    await waitFor(() => document.querySelector('[data-action="open-artifact-quote"]'), '未找到发出的应用引用');
    document.querySelector('[data-action="open-artifact-quote"]').click();
    await waitFor(() => check(frame()) && frame().contentWindow.dropby.instance === '第二局', '引用没有重新进入第二局');

  } catch (e) { error = e.stack || String(e); }
  await fetch('/result?error=' + encodeURIComponent(error), {method:'POST'});
});
