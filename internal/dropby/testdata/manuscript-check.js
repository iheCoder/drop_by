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
