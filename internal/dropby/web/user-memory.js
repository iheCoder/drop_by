'use strict';

const userMemoryPath = '/api/profile/understanding';
const memoryBack = '<button class="quiet memory-back" type="button"></button>';

function memoryDate(value) {
  return value ? new Date(value).toLocaleString('zh-CN', { dateStyle: 'medium', timeStyle: 'short' }) : '';
}

function memoryHeading(item) {
  if (item.historical) return '过去的情况';
  if (item.kind === 'requested') return '你明确要求记住或遵守';
  if (item.kind === 'inferred') return '从交流中推测';
  return '你说过';
}

function memoryWorkspace(title, html, backLabel, back) {
  showWorkspace(title, '', `<div class="user-memory">${memoryBack}${html}</div>`, 'user-memory');
  const view = $('workspace-content').querySelector('.user-memory');
  const button = view.querySelector('.memory-back');
  button.textContent = backLabel;
  button.onclick = back;
  return view;
}

async function openUserMemory() {
  const view = memoryWorkspace('关于我', `<div class="memory-actions">
    <button type="button" class="secondary" data-new>告诉系统一件事</button></div>
    <div data-list aria-live="polite">正在读取…</div>`, '返回个人中心', account);
  view.querySelector('[data-new]').onclick = () => editUserMemory();
  const list = view.querySelector('[data-list]');
  try {
    const items = await api(userMemoryPath);
    if (!view.isConnected) return;
    list.innerHTML = items.length ? items.map(item => `<button type="button" class="memory-row" data-item="${escapeHTML(item.id)}">
      <small>${memoryHeading(item)}${item.observed_at ? ' · '+escapeHTML(memoryDate(item.observed_at)) : ''}</small>
      <span class="memory-row-body">${escapeHTML(item.body)}</span>${icon('chevron-right')}</button>`).join('') :
      '<p class="empty-note">还没有记录。你可以在这里主动告知，也可以继续和朋友聊天。</p>';
    list.onclick = event => {
      const button = event.target.closest('[data-item]');
      if (button) showUserMemory(button.dataset.item);
    };
  } catch (error) {
    if (view.isConnected) list.textContent = error.message;
  }
}

function memorySources(messages) {
  return messages.map(msg => {
    const room = state.conversations.find(c => c.id === msg.conversation_id);
    const person = msg.author_id === 'user' ? '你' : authorName(msg.author_id);
    const content = msg.body || msg.question?.text || '';
    return `<blockquote><small>${escapeHTML(room?.name || msg.conversation_id)} · ${escapeHTML(person)} · ${escapeHTML(memoryDate(msg.created_at))}</small>
      <div>${escapeHTML(content)}</div></blockquote>`;
  }).join('');
}

async function showUserMemory(id) {
  // 原文从详情接口按需取得。用户离开再返回或后台刚更新时，以最新版本作为下一次编辑的基准。
  const view = memoryWorkspace('这条理解', '<div data-detail aria-live="polite">正在读取…</div>', '返回关于我', openUserMemory);
  const detail = view.querySelector('[data-detail]');
  try {
    const {item, messages, parents} = await api(`${userMemoryPath}/${encodeURIComponent(id)}/sources`);
    if (!view.isConnected) return;
    const manual = !item.source_ids?.length && !item.based_on?.length;
    const visible = item.shared ? '所有朋友都能读到这段理解。' : item.owner_only || manual ? '仅自己可见。' : '了解相关来源的朋友可以读到这段理解。';
    detail.innerHTML = `<small>${memoryHeading(item)}</small><p class="memory-body">${escapeHTML(item.body)}</p>
      <dl class="memory-facts">
      ${item.observed_at ? `<dt>依据时间</dt><dd>${escapeHTML(memoryDate(item.observed_at))}</dd>` : ''}
      ${item.time_scope ? `<dt>适用时间</dt><dd>${escapeHTML(item.time_scope)}</dd>` : ''}
      ${item.valid_until ? `<dt>到期时间</dt><dd>${escapeHTML(memoryDate(item.valid_until))}</dd>` : ''}
      ${item.reason ? `<dt>最近修改的原因</dt><dd>${escapeHTML(item.reason)}</dd>` : ''}
      <dt>谁能读到</dt><dd>${visible}</dd></dl>
      <h2>依据</h2>${manual ? '<p>你在个人中心写下的说明。</p>' : ''}
      ${memorySources(messages)}
      ${(item.source_ids?.length || 0) > messages.length ? '<p>部分原话已按你的要求退出记忆依据。</p>' : ''}
      ${parents.map(parent => `<button class="memory-row" type="button" data-parent="${escapeHTML(parent.id)}">
          <span class="memory-row-body">${escapeHTML(parent.body)}</span>${icon('chevron-right')}</button>`).join('')}
      <div class="workspace-footer"><button class="quiet" type="button" data-forget>遗忘这条</button>
        <button class="secondary" type="button" data-edit>编辑</button></div>`;
    detail.querySelector('[data-forget]').onclick = () => forgetUserMemory(item);
    detail.querySelector('[data-edit]').onclick = () => editUserMemory(item);
    for (const parent of detail.querySelectorAll('[data-parent]')) {
      parent.onclick = () => showUserMemory(parent.dataset.parent);
    }
  } catch (error) {
    if (view.isConnected) detail.textContent = error.message;
  }
}

function memoryLocalTime(value) {
  if (!value) return '';
  const date = new Date(value);
  // datetime-local 使用浏览器所在时区，服务端保存带时区的时刻。
  return new Date(date.getTime() - date.getTimezoneOffset() * 60000).toISOString().slice(0, 16);
}

function editUserMemory(item) {
  const localUntil = memoryLocalTime(item?.valid_until);
  const view = memoryWorkspace(item ? '编辑这条理解' : '告诉系统一件事', `<form>
    <label class="field"><span>关于我的事</span><textarea name="body" rows="4" required>${escapeHTML(item?.body)}</textarea></label>
    <details class="group-settings" ${item?.time_scope || localUntil ? 'open' : ''}><summary>适用时间（可选） ${icon('chevron-down')}</summary>
      <label class="field"><span>时间范围</span><input name="time_scope" placeholder="例如，这次出差期间" value="${escapeHTML(item?.time_scope)}"></label>
      <label class="field"><span>已知的截止时间</span><input name="valid_until" type="datetime-local" value="${escapeHTML(localUntil)}"></label>
    </details>
    <label class="memory-share"><input type="checkbox" name="shared" ${item?.shared ? 'checked' : ''}>让所有朋友都能读到这段理解</label>
    <div class="form-error" hidden role="alert"></div>
    <div class="workspace-footer"><button class="secondary" type="button" data-cancel>取消</button><button class="primary" type="submit">保存</button></div>
  </form>`, '返回关于我', openUserMemory);
  const form = view.querySelector('form');
  form.querySelector('[data-cancel]').onclick = openUserMemory;
  form.onsubmit = async event => {
    event.preventDefault();
    const data = new FormData(form);
    // 只切换分享或编辑其他字段时，逐字保留原时刻，避免分钟精度的控件把它当成一次人工修正。
    const until = data.get('valid_until');
    const validUntil = until === localUntil ? item?.valid_until || '' : until ? new Date(until).toISOString() : '';
    const values = {body: data.get('body').trim(), revision: item?.revision || 0, shared: data.has('shared'),
      time_scope: data.get('time_scope').trim(), valid_until: validUntil};
    const reset = pending(form, '正在保存…');
    try {
      if (item) await api(`${userMemoryPath}/${encodeURIComponent(item.id)}`, {method:'PATCH', body: JSON.stringify(values)});
      else await post(userMemoryPath, values);
      if (view.isConnected) await openUserMemory();
      toast('已保存。');
    } catch (error) {
      if (view.isConnected) { formError(form, error); reset(); }
    }
  };
  form.elements.body.focus();
}

function forgetUserMemory(item) {
  const view = memoryWorkspace('遗忘这条理解？', `<p class="memory-body">${escapeHTML(item.body)}</p>
    <p>只移除上面这条理解。其他记忆可以继续引用原来的聊天。</p>
    <form><div class="form-error" hidden role="alert"></div><div class="workspace-footer">
      <button type="button" class="secondary" data-cancel>取消</button><button type="submit" class="primary">确认遗忘</button></div></form>`, '返回关于我', openUserMemory);
  const form = view.querySelector('form');
  form.querySelector('[data-cancel]').onclick = openUserMemory;
  form.onsubmit = async event => {
    event.preventDefault();
    const reset = pending(form, '正在移除…');
    try {
      await api(`${userMemoryPath}/${encodeURIComponent(item.id)}`, {method:'DELETE', body: JSON.stringify({revision:item.revision})});
      if (view.isConnected) await openUserMemory();
      toast('这条理解已移除。');
    } catch (error) {
      if (view.isConnected) { formError(form, error); reset(); }
    }
  };
}

document.addEventListener('click', event => {
  if (event.target.closest('[data-action="memory-open"]')) openUserMemory();
});
