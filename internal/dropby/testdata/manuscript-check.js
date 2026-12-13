window.addEventListener('DOMContentLoaded', async () => {
  const waitFor = async (test, label) => {
    const start = performance.now();
    while (!test()) {
      if (performance.now() - start > 5000) throw new Error(label);
      await new Promise(requestAnimationFrame);
    }
  };
  const card = () => document.querySelector('.message-artifacts .artifact-card');
  const key = (key, options = {}) =>
    document.activeElement.dispatchEvent(
      new KeyboardEvent('keydown', { key, bubbles: true, cancelable: true, ...options })
    );
  let error = '';
  try {
    await waitFor(card, '没有作品卡片');
    // 从同一聊天检查三个入口与外部 SVG 真正加载后的尺寸，避免图标缺失或状态混入行动。
    const actions = $('show-activity'), status = $('show-status'), works = $('show-artifacts');
    const controls = [actions, status, works];
    await waitFor(() => controls.every(el => el.querySelector('use').getBBox().width > 0), '顶栏图标未加载');
    if (controls.some((el,i) => i && el.getBoundingClientRect().left < controls[i-1].getBoundingClientRect().right - 1))
      throw Error('顶栏三个入口重叠或顺序错误');
    actions.click();
    await waitFor(() => document.querySelector('#activity-rows .icon-download use')?.getBBox().width > 0, '没有保存行动图标');
    if ($('activity-context') || $('panel-title').textContent !== '最近行动') throw Error('行动和状态没有分开');
    status.click();
    if ($('activity-rows') || !$('activity-people') || !$('activity-plans') || actions.ariaExpanded !== 'false' ||
        status.ariaExpanded !== 'true' || !status.contains($('work-count'))) throw Error('状态与安排入口不完整');
    status.click();
    if (!$('inspector').hidden) throw Error('再次点击状态应收起面板');

    card().click();
    await waitFor(() => document.querySelector('.markdown > p.editable-block'), '文稿未打开');
    const original = card(),
      label = original.querySelector('.artifact-read');
    let changed = false;
    const observer = new MutationObserver(() => {
      changed = true;
    });
    observer.observe(label, { childList: true, characterData: true, subtree: true });
    document.querySelector('.markdown > p.editable-block').click();
    const view = editSession.editor;
    const end = view.state.doc.line(3).to;
    view.dispatch({ selection: { anchor: 0, head: end } });
    view.dispatch(view.state.replaceSelection('合并'));
    key('s', { ctrlKey: true });
    await waitFor(() => card().dataset.version === '2', '未收到保存后的会话更新');
    if (changed || card() !== original || !label.isConnected || label.textContent !== '正在阅读')
      throw new Error('保存导致正在阅读状态闪动');
    observer.disconnect();
    view.contentDOM.blur();
    $('wide-reader').click();
    await waitFor(() => shell.classList.contains('artifact-expanded'), '全屏失败');
    $('wide-reader').focus();
    key('ArrowDown');
    await waitFor(() => pane.scrollTop > 0, '全屏方向键未滚动正文');
    document.querySelector('.markdown > p.editable-block').click();
    if (!editSession.editor?.hasFocus) throw new Error('未能重新编辑');
    key('Escape');
    await waitFor(() => !shell.classList.contains('artifact-expanded') && activePage, '一次 Esc 未返回分栏');
  } catch (e) {
    error = e.stack || String(e);
  }
  await fetch('/result?error=' + encodeURIComponent(error), { method: 'POST' });
});
