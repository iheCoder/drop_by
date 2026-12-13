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
    // 从同一聊天检查三个入口与内联 SVG 真正加载后的尺寸，避免图标缺失或状态混入行动。
    const actions = $('show-activity'), status = $('show-status'), works = $('show-artifacts');
    const controls = [actions, status, works];
    await waitFor(() => controls.every(el => el.querySelector('.glyph').getBBox().width > 0), '顶栏图标未加载');
    if (controls.some((el,i) => i && el.getBoundingClientRect().left < controls[i-1].getBoundingClientRect().right - 1))
      throw Error('顶栏三个入口重叠或顺序错误');
    actions.click();
    await waitFor(() => document.querySelector('#activity-rows .icon-download use')?.getBBox().width > 0, '没有保存行动图标');
    if ($('activity-context') || $('panel-title').textContent !== '行动') throw Error('行动和状态没有分开');
    status.click();
    if ($('activity-rows') || !document.querySelector('#activity-context article') || !document.querySelector('.agenda') || actions.ariaExpanded !== 'false' ||
        status.ariaExpanded !== 'true' || !status.contains($('work-count'))) throw Error('近况入口不完整');
    // 正式聊天数据应生成声纹。悬停才展示时段，移开恢复无刻度的状态。
    const wave = document.querySelector('wake-wave');
    if (!wave || $('panel-title').textContent !== '近况') throw Error('近况缺少声纹');
    const hint = wave.querySelector('span');
    const rect = wave.getBoundingClientRect();
    wave.dispatchEvent(new PointerEvent('pointermove',{clientX:rect.left+rect.width*.6}));
    if (!hint.classList.contains('visible') || hint.textContent !== '午后') throw Error('悬停时段错误');
    wave.dispatchEvent(new PointerEvent('pointerleave'));
    if (hint.classList.contains('visible')) throw Error('离开后仍显示时段');

    // 上海周一凌晨承接周日晚间的跨夜规则。周一的禁用窗口优先于每日默认。
    const config = {timezone:'Asia/Shanghai',windows:[
      {start:'00:00',end:'24:00',mean_minutes:360},
      {start:'22:00',end:'02:00',weekdays:[7],mean_minutes:30},
      {start:'06:00',end:'12:00',weekdays:[1],mean_minutes:0}
    ]};
    const monday = wakeDay(config,new Date('2026-12-13T16:15:00Z'));
    if (monday.date!=='2026-12-14' || monday.levels[0]<=monday.levels[60] ||
        monday.levels[20]!==0 || !monday.levels[60]) throw Error('跨夜或星期优先级错误');
    const bars = wakeBars('member',monday);
    if (bars[20].height!==0 || bars[0].height<=bars[60].height ||
        JSON.stringify(bars)!==JSON.stringify(wakeBars('member',monday))) throw Error('声纹强度或稳定性错误');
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
    // 编辑器换行已归一化，反向拖选两段时仍应还原原稿里的混合换行和链接。
    const passage = '她把**旧信**放回[抽屉](https://example.org/抽屉)。';
    const doc = view.state.doc.toString();
    view.dispatch({ selection: { anchor: doc.lastIndexOf(passage) + passage.length, head: doc.indexOf(passage) } });
    await waitFor(() => pickedPassage?.range, '编辑器没有选区');
    $('take-quote').click();
    if (artifactQuoteDraft?.source?.old_text !== passage + '\r\n\n' + passage)
      throw new Error('编辑态跨段引用偏移 ' + JSON.stringify(artifactQuoteDraft));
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
    // 静态阅读选句使用页面文字坐标。重复的第二句前还有 emoji 与隐藏标题。
    editSession.editor?.contentDOM.blur();
    const blocks = [...pane.querySelectorAll('.markdown > p')];
    const line = blocks.find((p) => p.textContent === '她把旧信放回抽屉。');
    // 选择从加粗开头至链接结尾的部分，不应漏掉两侧标记或额外带入句号。
    const range = document.createRange();
    range.setStart(line.querySelector('strong').firstChild, 0);
    range.setEnd(line.querySelector('a').firstChild, 2);
    pickRange(range);
    carryArtifactQuote();
    if (artifactQuoteDraft?.source?.old_text !== passage.slice(2, -1))
      throw new Error('格式边界丢失 ' + JSON.stringify(artifactQuoteDraft));
    // URL 中也包含“抽屉”时，位置必须落在链接后面可见的第二个词上。
    const repeated = { content: '[抽屉](https://example.org/抽屉)抽屉' };
    const second = manuscript.quoteSource(repeated, { text: '抽屉', start: 2 });
    if (second?.offset !== repeated.content.lastIndexOf('抽屉') || second.old_text !== '抽屉')
      throw new Error('误选了链接地址里的同名文字');
    pickBlock(line);
    carryArtifactQuote();
    if (artifactQuoteDraft?.source?.old_text !== passage)
      throw new Error('阅读态原文不匹配 ' + JSON.stringify(artifactQuoteDraft));
    await sendMessage('请只改这里。');
  } catch (e) {
    error = e.stack || String(e);
  }
  await fetch('/result?error=' + encodeURIComponent(error), { method: 'POST' });
});
