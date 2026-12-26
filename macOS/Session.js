if (location.href.split('#')[0] !== home) return;

// 只有退出客户端时才把草稿带到下次。IndexedDB 可直接存 File，附件在发送前留在本机。
// 读写结束即释放连接，失败后下次可以重试，不能永远等待一个已失败的打开请求。
async function session(value) {
  const db = await new Promise((resolve, reject) => {
    const request = indexedDB.open('dropby-mac');
    request.onupgradeneeded = () => request.result.createObjectStore('session');
    request.onsuccess = () => resolve(request.result);
    request.onerror = () => reject(request.error);
    request.onblocked = () => {
      request.onsuccess = () => request.result.close();
      reject(Error('本机草稿库正被占用'));
    };
  });
  try {
    return await new Promise((resolve, reject) => {
      const tx = db.transaction('session', value ? 'readwrite' : 'readonly');
      const store = tx.objectStore('session');
      const request = value ? store.put(value, 'drafts') : store.get('drafts');
      tx.oncomplete = () => resolve(request.result);
      tx.onabort = () => reject(tx.error);
    });
  } finally { db.close(); }
}

// 只在焦点空闲时接管输入。搜索、作品编辑、弹窗和正在选择的文本都保留原来的焦点。
window.focusDropByComposer = () => {
  const input = document.getElementById('message-input');
  if (document.activeElement === document.body && input?.getClientRects().length &&
      getComputedStyle(input).visibility === 'visible' &&
      !document.querySelector('dialog[open], .sidebar.open, .panel-open') && getSelection().isCollapsed) {
    input.focus({preventScroll:true});
  }
};

async function restore() {
  const saved = await session();
  if (!saved || (!saved.rooms.length && !saved.edits.length)) return;
  // 等读档期间也可以输入和切群。当前引用等可能尚未触发 input，先收好用户的新内容。
  rememberDraft();
  for (const [key, value] of saved.edits) {
    if (sessionStorage.getItem(key) === null) sessionStorage.setItem(key, value);
  }
  for (const [room, draft, snapshot] of saved.rooms) {
    if (drafts.has(room)) continue;
    // 标注是不可枚举的附件，正文序列化时不能把图片和临时画笔一起发给模型。
    if (snapshot) Object.defineProperty(draft.artifact, 'snapshot', {value:snapshot});
    drafts.set(room, draft);
    // 聊天先到就立即回填，草稿先到则由 displayConversation 确认所属会话后回填。
    if (room === selected && room === roomData?.conversation.id) restoreDraft(room);
  }
  // 全部交给对应会话后再清理，避免已成功发送的快照在页面重载时重新出现。
  await session({rooms:[], edits:[]});
}

let readFailed = false;
const restored = new Promise(resolve => document.addEventListener('DOMContentLoaded', resolve, {once:true}))
  .then(async () => {
    if (typeof rememberDraft !== 'function' || typeof restoreDraft !== 'function') return;
    try { await restore(); }
    catch (error) {
      readFailed = true;
      toast('本机草稿未能读取，' + error.message);
    }
    const bar = $('composer-wrap');
    if (!bar.hidden) return window.focusDropByComposer();
    const visible = new MutationObserver(() => {
      if (bar.hidden) return;
      visible.disconnect();
      window.focusDropByComposer();
    });
    visible.observe(bar, {attributeFilter:['hidden']});
  });

window.saveDropBySession = async () => {
  await restored;
  delete window.finishDropBySubmission;
  if (typeof rememberDraft !== 'function' || typeof restoreDraft !== 'function') return;

  // 不等聊天刷新和成员回复。提交失败时网页保留原稿，回执迟迟不到也先保留内容，交给用户决定。
  if (pendingSubmission) {
    let timer;
    try {
      await Promise.race([pendingSubmission.catch(() => {}), new Promise(resolve => { timer = setTimeout(resolve, 3000); })]);
    } finally { clearTimeout(timer); }
  }
  rememberDraft();
  const edits = () => Object.entries(sessionStorage).filter(([key]) => key.startsWith('dropby-draft:'));
  if (readFailed) {
    // 没有新内容时原快照保持不动。有新内容则先尝试取回旧稿，不能直接覆盖未读出的数据。
    if (!drafts.size && !edits().length) return;
    await restore();
    readFailed = false;
  }
  try {
    rememberReading();
    if (selected) localStorage.setItem('dropby-room', selected);
  } catch (error) { console.warn('未能记录本机阅读位置', error); }
  // 用户考虑是否退出时，迟到的成功回执仍会清空原稿。确认退出前再核对一次，
  // 不能让已经确认发送的内容留在快照里。
  const persist = () => session({
    rooms:Array.from(drafts, ([room, draft]) => [room, draft, draft.artifact?.snapshot]),
    edits:edits()
  });
  const uncertain = pendingSubmission;
  await persist();
  if (!uncertain) return;
  window.finishDropBySubmission = async () => {
    if (pendingSubmission === uncertain) return;
    rememberDraft();
    await persist();
  };
  if (!pendingSubmission) return window.finishDropBySubmission();
  return '消息发送结果尚未确认。已保留草稿，再次发送前请先核对聊天记录。';
};
