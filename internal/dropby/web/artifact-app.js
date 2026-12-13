'use strict';

// 本机只记住上一次选中的名称。每个已打开的页签保持自己的局，不会被另一个窗口强制切换。
const currentSlots = new Map();
const slotKey = (room,id) => 'dropby-app-slot:' + room + ':' + id;
function chosenSlot(room,id) {
  const key = slotKey(room,id);
  if (!currentSlots.has(key)) currentSlots.set(key,localStorage.getItem(key) || '');
  return currentSlots.get(key);
}
function isAppPage(a) {
  return a.format === 'html' && a.content?.includes('/assets/dropby.js');
}
function appPreviewURL(a) {
  const params = new URLSearchParams({version:a.version, room:selected});
  const instance = chosenSlot(selected,a.id);
  if (instance) params.set('instance',instance);
  return '/api/artifacts/' + encodeURIComponent(a.id) + '/preview?' + params;
}
const appEndpoint = id => '/api/artifacts/' + encodeURIComponent(id) + '/app';

// 卡片仅读取作品自己声明的摘要字段。刷新不执行网页脚本，不替换卡片，也不影响阅读标记。
async function refreshAppSummary(button) {
  const label = button.querySelector('[data-summary]');
  if (!label || !button.isConnected) return;
  const {id,version} = button.dataset, room = selected, instance = chosenSlot(room,id);
  try {
    const info = await post(appEndpoint(id), {room,instance,version:Number(version),op:'read',path:[label.dataset.summary]});
    if (!label.isConnected || button.dataset.version !== version || room !== selected ||
        instance !== chosenSlot(room,id) || (label.dataset.instance === instance && Number(label.dataset.revision) > info.revision)) return;
    label.dataset.instance = instance;
    label.dataset.revision = info.revision;
    const summary = info.found && typeof info.value === 'string' ? info.value : '';
    const text = [instance,summary].filter(Boolean).join(' · ');
    if (label.textContent !== text) label.textContent = text;
    button.ariaDescription = text;
  } catch { /* 连接恢复后重新读取，离线时保留用户最后见到的进度。 */ }
}
function syncApps(key) {
  if (key?.room && key.room !== selected) return;
  const frame = document.querySelector('#artifact-preview-pane .artifact-preview');
  if (frame?.contentDocument) frame.contentWindow.dispatchEvent(new CustomEvent('dropby-sync',{detail:key}));
  syncInlineApps(key);
  for (const label of document.querySelectorAll('.artifact-card [data-summary]')) {
    const button = label.closest('.artifact-card');
    if (!key?.id || key.id === button.dataset.id && key.instance === chosenSlot(selected,key.id)) refreshAppSummary(button);
  }
  const drawer = $('edit-history');
  if (drawer?.updateSlots && (!key?.id || key.id === editSession?.base.id)) drawer.updateSlots();
}
stream.addEventListener('ready', () => syncApps());
stream.addEventListener('app-state', event => syncApps(JSON.parse(event.data)));

// 网页版本和应用进度各走自己的历史。选择存档只切换这份网页，聊天、全屏和引用保持不动。
function selectAppSlot(room,id,instance) {
  const key = slotKey(room,id);
  currentSlots.set(key,instance);
  localStorage.setItem(key,instance);
  refreshInlineApps();
  for (const button of document.querySelectorAll('.message-artifacts .artifact-card')) {
    if (button.dataset.id === id) refreshAppSummary(button);
  }
}
function enterSlot(s,instance) {
  if (s !== editSession) return;
  selectAppSlot(s.room,s.base.id,instance);
  $('edit-history')?.remove();
  renderArtifact(0);
  toast('已打开“' + (instance || '默认存档') + '”');
}

function showAppHistory() {
  const s = editSession;
  if ($('edit-history')) return $('edit-history').remove();
  const room = s.room, instance = chosenSlot(room,s.base.id), version = s.base.version;
  const call = payload => post(appEndpoint(s.base.id), {room,instance,version,...payload});
  const drawer = document.createElement('section');
  drawer.id = 'edit-history';
  drawer.className = 'app-archive';
  drawer.ariaLabel = '存档与历史';
  drawer.innerHTML = `<header><span>应用存档</span><button class="versions">网页版本</button>
    <button aria-label="关闭存档">${readerIcon('x')}</button></header>
    <div class="slot-line"><select aria-label="切换存档"></select><button class="add-slot">新建</button></div>
    <form hidden><input aria-label="新存档名称" placeholder="给存档取个名字" required>
      <label><input type="checkbox"> 复制当前进度</label><button type="submit">创建并打开</button></form>
    <button class="upgrade" hidden>按新版规则迁移进度</button>
    <p role="status">正在读取进度…</p>
    <div class="app-log"></div>`;
  inspector.append(drawer);
  const find = selector => drawer.querySelector(selector);
  const slots = find('select'), form = find('form'), status = find('[role="status"]');
  const timeline = find('.app-log'), migrate = find('.upgrade');
  const close = find('[aria-label="关闭存档"]');
  close.onclick = () => { drawer.remove(); syncArtifact(); };
  close.focus({preventScroll:true});
  find('.versions').onclick = () => { drawer.remove(); showEditHistory(); };
  slots.onchange = () => enterSlot(s,slots.value);
  const create = find('.add-slot');
  create.onclick = () => {
    form.hidden = !form.hidden;
    create.textContent = form.hidden ? '新建' : '取消';
    if (!form.hidden) form.querySelector('input').focus();
  };
  let revision, refreshNo = 0;
  async function save(payload) {
    if (drawer.ariaBusy === 'true') return;
    drawer.ariaBusy = 'true';
    try {
      await call({...payload,request_id:crypto.randomUUID()});
      if (!drawer.isConnected) return;
      if (payload.op === 'create') enterSlot(s,payload.instance);
      else {
        await drawer.updateSlots();
        toast(payload.op === 'restore' ? '进度已恢复，原有记录仍保留' : '进度已迁移');
      }
    } catch (error) {
      if (drawer.isConnected) { await drawer.updateSlots(); status.textContent = error.message; }
    } finally { drawer.ariaBusy = 'false'; }
  }
  form.onsubmit = e => {
    e.preventDefault();
    const name = form.querySelector('input').value.trim();
    if (!name) return;
    const copy = form.querySelector('[type="checkbox"]').checked;
    save({op:'create',instance:name,...(copy ? {from:instance,base:revision} : {})});
  };

  // 每次恢复都是一次新的写入。依据绑定用户实际看到的那一版，期间的其他操作不能被覆盖。
  function showLog(events,base) {
    const summary = artifactPreview(s.base)?.summary;
    const list = document.createDocumentFragment();
    for (const item of [...events].reverse().concat({revision:0})) {
      const entry = document.createElement('section');
      const progress = item.changes?.find(change => change.path.length === 1 && change.path[0] === summary)?.value;
      const title = !item.revision ? '初始状态' : item.caption ||
        (typeof progress === 'string' ? progress : item.action || '更新了 ' + item.changes.length + ' 处内容');
      const byline = item.actor ? item.actor.name + ' · ' + dateLabel(item.created_at) + ' ' + timeLabel(item.created_at) : '从空白进度开始';
      entry.innerHTML = `<div><strong>${escapeHTML(title)}</strong><time>${escapeHTML(byline)}</time></div>`;
      if (item.revision === base) entry.insertAdjacentHTML('beforeend','<span>当前</span>');
      else {
        const button = document.createElement('button');
        button.textContent = '恢复';
        button.onclick = () => {
          if (confirm('恢复到“' + title + '”？当前进度仍会保留在记录中。'))
            save({op:'restore',base,target:item.revision});
        };
        entry.append(button);
      }
      list.append(entry);
    }
    timeline.replaceChildren(list);
  }
  drawer.updateSlots = async () => {
    const seq = ++refreshNo;
    try {
      const [all,log] = await Promise.all([call({op:'instances'}),call({op:'history'})]);
      if (!drawer.isConnected || seq !== refreshNo) return;

      slots.replaceChildren(...all.value.map(slot => new Option(slot.instance || '默认存档',slot.instance)));
      slots.value = instance;
      revision = log.revision;
      status.textContent = revision ? '进度记录 · ' + revision + ' 次修改' : '还没有操作，第一次修改后会自动保存。';
      showLog(log.value,revision);
      migrate.hidden = true;
      if (log.data_version && log.data_version !== version && log.version === version) {
        const actions = await call({op:'describe'});
        if (!drawer.isConnected || seq !== refreshNo || !actions.value.migrate) return;
        migrate.hidden = false;
        migrate.onclick = () => save({op:'invoke',action:'migrate',base:log.revision,
          args:{fromVersion:log.data_version,toVersion:version}});
      }
    } catch (error) { if (seq === refreshNo) status.textContent = error.message; }
  };
  drawer.updateSlots();
}
