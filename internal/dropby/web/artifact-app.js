'use strict';

// 卡片仅读取作品自己声明的摘要字段。刷新不执行网页脚本，不替换卡片，也不影响阅读标记。
async function refreshAppSummary(button) {
  const label = button.querySelector('[data-summary]');
  if (!label || !button.isConnected) return;
  const {id,version} = button.dataset, room = selected;
  try {
    const info = await post('/api/artifacts/' + encodeURIComponent(id) + '/app', {
      room, version:Number(version), op:'read', path:[label.dataset.summary]
    });
    if (!label.isConnected || button.dataset.version !== version || room !== selected ||
      Number(label.dataset.revision) > info.revision) return;
    label.dataset.revision = info.revision;
    const text = info.found && typeof info.value === 'string' ? info.value : '';
    if (label.textContent !== text) label.textContent = text;
    button.ariaDescription = text;
  } catch { /* 连接恢复后重新读取，离线时保留用户最后见到的进度。 */ }
}
function syncApps(key) {
  if (key?.room && key.room !== selected) return;
  const frame = document.querySelector('#artifact-preview-pane .artifact-preview');
  if (frame?.contentDocument) frame.contentWindow.dispatchEvent(new CustomEvent('dropby-sync',{detail:key}));
  for (const label of document.querySelectorAll('.artifact-card [data-summary]')) {
    const button = label.closest('.artifact-card');
    if (!key?.id || key.id === button.dataset.id && !key.instance) refreshAppSummary(button);
  }
}
stream.addEventListener('ready', () => syncApps());
stream.addEventListener('app-state', event => syncApps(JSON.parse(event.data)));
