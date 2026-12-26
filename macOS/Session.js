// 仅在聊天主页执行。先还原外部导入的浏览器进度，再让网页读取自己的已读标记。
// 同一个站点一旦在客户端使用过，就不再用旧快照覆盖用户后来看到的位置。
if (location.href.split('#')[0] !== home) return;
if (!localStorage.getItem('dropby-artifact-since')) {
  for (const [key, value] of Object.entries(seed)) {
    const store = key.startsWith('dropby-draft:') ? sessionStorage : localStorage;
    if (store.getItem(key) === null) store.setItem(key, value);
  }
}

// 普通关窗、切换大小都保留原页面。只有退出客户端时，才需要把网页的会话内草稿带到下次。
// IndexedDB 原生支持 File，不把附件拷成大串文本，也不会在用户发送前上传给服务端。
const opened = new Promise((resolve, reject) => {
  const request = indexedDB.open('dropby-mac');
  request.onupgradeneeded = () => request.result.createObjectStore('session');
  request.onsuccess = () => resolve(request.result);
  request.onerror = () => reject(request.error);
});

async function session(value) {
  const db = await opened;
  return new Promise((resolve, reject) => {
    const tx = db.transaction('session', value ? 'readwrite' : 'readonly');
    const store = tx.objectStore('session');
    const request = value ? store.put(value, 'drafts') : store.get('drafts');
    tx.oncomplete = () => resolve(request.result);
    tx.onabort = () => reject(tx.error);
  });
}

// 只在焦点空闲时接管输入。搜索、作品编辑、弹窗和正在选择的文本都保留原来的焦点。
window.focusDropByComposer = () => {
  const input = document.getElementById('message-input');
  if (document.activeElement === document.body && input?.getClientRects().length &&
      !document.querySelector('dialog[open], .sidebar.open, .panel-open') && getSelection().isCollapsed) {
    input.focus({preventScroll:true});
  }
};

const restored = new Promise(resolve => document.addEventListener('DOMContentLoaded', resolve, {once:true}))
  .then(async () => {
    const saved = await session();
    if (!saved) return;
    for (const [key, value] of saved.edits) sessionStorage.setItem(key, value);
    for (const [room, draft, snapshot] of saved.rooms) {
      if (drafts.has(room)) continue;
      // 标注是不可枚举的附件，正文序列化时不能把图片和临时画笔一起发给模型。
      if (snapshot) Object.defineProperty(draft.artifact, 'snapshot', {value:snapshot});
      drafts.set(room, draft);
      if (room !== selected || $('message-input').value) continue;
      replyTo = draft.reply;
      artifactQuoteDraft = draft.artifact;
      boardDraft = draft.boards;
      skillPicker.restore(draft.skills);
      $('message-input').value = draft.body;
      setImageDraft(draft.images);
      renderReply();
      sizeComposer();
    }
    // 会话已经接管草稿。避免上次的退出快照在本次发送成功、页面意外重新加载后再次出现。
    if (saved.rooms.length || saved.edits.length) await session({rooms:[], edits:[]});
  });
restored.then(() => {
  // 首页还要请求会话，输入框在数据返回前是隐藏的。只等第一次显示，后续刷新不打断阅读。
  const bar = document.getElementById('composer-wrap');
  if (!bar?.hidden) return window.focusDropByComposer();
  const visible = new MutationObserver(() => {
    if (bar.hidden) return;
    visible.disconnect();
    window.focusDropByComposer();
  });
  visible.observe(bar, {attributeFilter:['hidden']});
}).catch(error => toast('本机草稿未能读取，' + error.message));

window.saveDropBySession = async () => {
  await restored;
  rememberReading();
  rememberDraft();
  const rooms = [];
  for (const [room, draft] of drafts) {
    if (draft.body || draft.reply || draft.artifact || draft.images.length || draft.boards.length || draft.skills.length) {
      rooms.push([room, draft, draft.artifact?.snapshot]);
    }
  }
  if (selected) localStorage.setItem('dropby-room', selected);
  const edits = Object.entries(sessionStorage).filter(([key]) => key.startsWith('dropby-draft:'));
  await session({rooms, edits});
  $('hang-up').click();
};
