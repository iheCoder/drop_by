'use strict';

function sourceLink(id) {
  return id ? `<button class="quiet activity-source" data-action="jump-message" data-id="${escapeHTML(id)}">${icon('message-circle')}在聊天中查看</button>` : '';
}
function activityPanelName() {
  return roomData?.conversation.kind === 'group' ? '成员动态' : '朋友动态';
}
function activityMember(id) {
  if (roomData?.conversation.kind !== 'group') return '';
  return id ? `<span class="activity-byline">${avatar(member(id),true)}<span>${escapeHTML(authorName(id))}</span></span>`
    : '<span class="activity-byline">群聊</span>';
}

// Acknowledging a notice only changes its visibility on this device. Every
// diagnostic keeps its original work ID across recovery and refresh.
const readReplyNotices = new Set();
try {
  for (const id of JSON.parse(localStorage.getItem('dropby-read-reply-notices') || '[]')) readReplyNotices.add(id);
} catch { /* The next notice can still be acknowledged in this page. */ }
function renderActivity() {
  renderMemberPresence();
  $('work-count').textContent = roomData.plans?.length || '';
  const title = activityPanelName();
  $('show-activity').title = title;
  $('show-activity').setAttribute('aria-label', '查看' + title);
}
function replyNoticeFor(message) {
  const notice = roomData?.reply_notice;
  if (!notice || notice.source_id !== message.id || readReplyNotices.has(notice.work_id)) return '';
  return `<button class="work-notice" data-action="activity-notice">${activityMember(notice.member_id)}<span>这次回复未发出 · 查看详情</span></button>`;
}
function openReplyNotice() {
  const notice = roomData?.reply_notice;
  if (!notice) return;
  readReplyNotices.add(notice.work_id);
  try { localStorage.setItem('dropby-read-reply-notices', JSON.stringify([...readReplyNotices])); }
  catch { /* In-memory acknowledgement is enough until the next reload. */ }
  showActivity();
  renderMessages(false);
  openActivityRecord(notice.work_id, notice.member_id);
}

function activityTime(at) { return `${dateLabel(at)} ${timeLabel(at)}`; }
function activityPlanTitle(w) {
  const body = w.display?.detail || '';
  const first = body.split(/[。！!\n；;]/, 1)[0].trim();
  return first || w.display?.title || '后续安排';
}
function activityPlans() {
  const plans = roomData.plans || [];
  return plans.length ? plans.map(w=>{
    const d = w.display || {};
    const title = activityPlanTitle(w);
    return `<details class="activity-work" data-plan="${escapeHTML(w.id)}"><summary><span>${activityMember(w.member_id)}<strong>${escapeHTML(title)}</strong><small>${escapeHTML(d.status || '')}${w.status === 'pending' && w.due_at ? ' · '+escapeHTML(activityTime(w.due_at)) : ''}</small></span>${icon('chevron-down')}</summary><p>${escapeHTML(d.detail || title)}</p>${technicalRecord({kind:w.kind,status:w.status,instruction:w.instruction,result:w.result})}</details>`;
  }).join('') : '<p class="activity-empty">暂时没有安排。</p>';
}
function wakeSection() {
  const rhythms = roomData.wake_rhythms || {};
  const blocks = roomData.conversation.member_ids.map(id=>{
    const r = rhythms[id];
    if (!r) return '';
    const lines = (r.summary || []).map(escapeHTML).join('<br>');
    const next = r.next_label ? `<br>下一次大约在 ${escapeHTML(r.next_label)}。` : '';
    const note = r.enabled ? '<br>实际时间会前后浮动，醒来也不一定发消息。' : '';
    return `<div class="activity-person">${avatar(member(id),true)}<div>${roomData.conversation.kind === 'group' ? `<strong>${escapeHTML(authorName(id))}</strong>` : ''}<div class="wake-lines">${lines}${next}${note}</div></div></div>`;
  }).join('');
  return blocks ? `<h3 class="section-label">自主活动</h3>${blocks}` : '';
}
function activityPeople() {
  const group = roomData.conversation.kind === 'group';
  return roomData.conversation.member_ids.map(id=>{
    const focus = state.personal_focus?.[id];
    const written = focus?.updated_at ? `<small>上次写于 ${escapeHTML(activityTime(focus.updated_at))}</small>` : '';
    return `<div class="activity-person">${avatar(member(id),true)}<div>${group ? `<strong>${escapeHTML(authorName(id))}</strong>` : ''}<p>${escapeHTML(focus?.body || '暂无近期关注')}</p>${written}</div></div>`;
  }).join('');
}
function activityIcon(name) {
  return `<img class="journal-icon icon-${name}" src="/assets/journal/${name}.png" alt="">`;
}
function activityPlainText(value) {
  const el = document.createElement('div');
  el.innerHTML = richText(value);
  return el.textContent.trim();
}
function factIcon(label) {
  switch (label) {
    case '保存': return 'book';
    case '搜索': case '复用搜索': return 'search';
    case '查看缓存': case '阅读': return 'read';
    case '网页': case '浏览': case '点击': return 'link';
    case '提问': case '回复': case '消息': return 'arrow';
    case '失败': case '未完成': case '结果未确认': return 'warning';
    default: return 'note';
  }
}
function activityFactLine(f) {
  let title = f.label, detail = f.text, more = f.more;
  if (f.count) {
    if (f.label === '搜索') title = `搜索了 ${f.count} 组关键词`;
    if (f.label === '阅读') title = `阅读了 ${f.count} 个网页`;
    if (f.label === '查看缓存') title = `查看了 ${f.count} 个缓存网页`;
    if (f.label === '复用搜索') title = `复用了 ${f.count} 组搜索结果`;
    more = '';
  }
  const note = [detail,more].filter(Boolean).join(' · ');
  return `<span class="journal-fact">${activityIcon(factIcon(f.label))}<span><strong>${escapeHTML(title)}</strong>
    ${note ? `<small title="${escapeHTML(note)}">${escapeHTML(note)}</small>` : ''}</span></span>`;
}
function activityExcerpt(f) {
  if (!f) return '';
  const text = activityPlainText(f.text);
  return `<span class="journal-quote">${activityIcon('arrow')}<span><span class="sr-only">${escapeHTML(f.label)}</span>
    <span class="journal-words" title="${escapeHTML(text)}">“${escapeHTML(text)}”</span>${f.more ? `<small>${escapeHTML(f.more)}</small>` : ''}</span></span>`;
}
// 列表只用分页摘要，不为图标和封面逐行请求详情。失败发生得较晚时沿用自己的时间。
function activityFacts(entry) {
  const facts = entry.facts || [];
  const excerpt = facts.find(f => f.message_excerpt);
  const save = entry.saves?.[0];
  let html = '';
  for (const f of facts) {
    if (f.message_excerpt || f.label === '失败') continue;
    if (f.label === '保存' && save) {
      html += `<span class="journal-fact">${activityIcon('book')}<strong>保存${escapeHTML(f.text)}${f.more ? ' · '+escapeHTML(f.more) : ''}</strong></span>
        <span class="journal-book">${coverImage(save)}${activityExcerpt(excerpt)}</span>`;
    } else html += activityFactLine(f);
  }
  if (excerpt && !save) html += activityExcerpt(excerpt);
  if (!html && !entry.failed) html = activityFactLine({label:entry.title});
  if (entry.status === '保存了笔记') html += `<span class="journal-fact journal-note">${activityIcon('note')}<strong>保存了笔记</strong></span>`;
  else if (entry.status && entry.status !== '已回复') html += `<small>${escapeHTML(entry.status)}</small>`;
  const failure = facts.find(f => f.label === '失败');
  if (failure || entry.failed) {
    const at = failure?.at;
    const time = at && chatTimestamp(at, new Date(entry.at), true);
    html += `<span class="journal-fact journal-fault${html ? ' after-step' : ''}">${activityIcon('warning')}
      <span>${time ? escapeHTML(time)+' · ' : ''}${escapeHTML(failure?.text || entry.title)}</span></span>`;
  }
  return html;
}
function activityEntryKey(entry) { return entry.work_id + ':' + entry.member_id; }
function activityRow(entry) {
  const day = chatDateLabel(new Date(entry.at), new Date());
  const hint = [entry.trigger, entry.title].filter(Boolean).join(' · ');
  return `<button type="button" class="activity-entry" data-action="activity-record" data-day="${escapeHTML(day)}"
      data-id="${escapeHTML(entry.work_id)}" data-member="${escapeHTML(entry.member_id)}" title="${escapeHTML(hint)}">
    <time datetime="${escapeHTML(entry.at)}">${escapeHTML(timeLabel(entry.at))}</time>
    <span class="journal-copy">${activityMember(entry.member_id)}${activityFacts(entry)}</span></button>`;
}
function activityDay(row, previous) {
  const day = row.dataset.day;
  if (day !== previous) row.insertAdjacentHTML('beforebegin', `<h3 class="journal-date">${escapeHTML(day)}</h3>`);
  return day;
}

let activityFeed = null;
function disposeActivity() {
  activityFeed?.observer?.disconnect();
  activityFeed = null;
  $('inspector').classList.remove('journal','drill');
}
function refreshActivityOverview() {
  const parts = [['activity-people',activityPeople()], ['activity-plans',activityPlans()], ['activity-wake',wakeSection()]];
  for (const [id,html] of parts) {
    const el = activityFeed?.overview.querySelector('#'+id);
    if (!el || el.dataset.rendered === html) continue;
    // Only update sections whose values changed. Keep expanded plans and the
    // already paginated action list in place during unrelated SSE updates.
    const expanded = new Set([...el.querySelectorAll('details[data-plan][open]')].map(d=>d.dataset.plan));
    el.innerHTML = html;
    el.dataset.rendered = html;
    for (const d of el.querySelectorAll('details[data-plan]')) d.open = expanded.has(d.dataset.plan);
  }
}
function showActivity() {
  if (!roomData) return;
  showPanel(activityPanelName(), '', `<div class="activity-view" id="activity-overview">
    <div class="journal-tabs" role="tablist" aria-label="动态视图">
      <button role="tab" id="activity-latest" aria-controls="activity-recent" aria-selected="true">最近行动</button>
      <button role="tab" id="activity-context-toggle" aria-controls="activity-context" aria-selected="false" tabindex="-1">状态与安排</button>
    </div>
    <div id="activity-recent" role="tabpanel" aria-labelledby="activity-latest">
      <div id="activity-rows"></div><p id="activity-page-status" class="activity-empty" role="status"></p><div id="activity-end" aria-hidden="true"></div>
    </div>
    <div id="activity-context" role="tabpanel" aria-labelledby="activity-context-toggle" hidden>
      <h3 class="section-label">当前状态</h3><div id="activity-people"></div>
      <h3 class="section-label">后续安排</h3><div id="activity-plans"></div><div id="activity-wake"></div>
    </div></div>`, 'activity');
  $('inspector').classList.add('journal');
  const overview = $('activity-overview'), recent = $('activity-recent');
  const feed = activityFeed = {room:selected, overview, recent, rows:$('activity-rows'), status:$('activity-page-status'),
    end:$('activity-end'), next:'', loaded:false, loading:false, seen:new Set(), top:0};
  // 两页有独立的滚动容器。切到状态页不销毁已读到的历史页，也不触发隐藏列表的加载。
  const tabs = [...overview.querySelectorAll('[role=tab]')];
  for (const tab of tabs) {
    tab.onclick = () => {
      for (const item of tabs) {
        item.ariaSelected = String(item === tab);
        item.tabIndex = item === tab ? 0 : -1;
        $(item.getAttribute('aria-controls')).hidden = item !== tab;
      }
    };
    tab.onkeydown = event => {
      if (!['ArrowLeft','ArrowRight','Home','End'].includes(event.key)) return;
      event.preventDefault();
      const next = event.key === 'Home' ? tabs[0] : event.key === 'End' ? tabs[1] : tabs.find(t => t !== tab);
      next.click();
      next.focus({preventScroll:true});
    };
  }
  feed.observer = new IntersectionObserver(entries=>{
    if (entries.some(e=>e.isIntersecting)) void loadActivityPage(feed);
  }, {root:recent, rootMargin:'0px 0px 120px 0px'});
  recent.addEventListener('scroll',activityScrolled,{passive:true});
  refreshActivityOverview();
  void loadActivityPage(feed);
}
async function loadActivityPage(feed) {
  if (feed !== activityFeed || panelView !== 'activity' || feed.room !== selected || feed.recent.hidden || feed.loading || feed.refreshing || (feed.loaded && !feed.next)) return;
  feed.loading = true;
  feed.observer.unobserve(feed.end);
  feed.status.textContent = '正在读取行动…';
  try {
    const page = await api(`/api/conversations/${encodeURIComponent(feed.room)}/activity${feed.next ? '?before='+encodeURIComponent(feed.next) : ''}`);
    if (feed !== activityFeed || feed.room !== selected) return;
    let day = feed.rows.lastElementChild?.dataset.day;
    for (const entry of page.entries) {
      const key = activityEntryKey(entry);
      if (feed.seen.has(key)) continue;
      feed.seen.add(key);
      feed.rows.insertAdjacentHTML('beforeend', activityRow(entry));
      day = activityDay(feed.rows.lastElementChild, day);
    }
    feed.loaded = true;
    feed.next = page.next;
    feed.status.textContent = feed.seen.size ? '' : '还没有行动记录。';
    if (feed.next && panelView === 'activity') feed.observer.observe(feed.end);
  } catch {
    if (feed !== activityFeed) return;
    feed.status.textContent = '暂时无法读取行动。向下滚动可再试一次。';
  } finally {
    feed.loading = false;
  }
}
// Refresh the visible head after a chat update without throwing away pages
// already loaded below it or replacing a row the user is about to open.
async function refreshActivityHead() {
  const feed = activityFeed;
  if (!feed?.loaded || feed.loading || feed.refreshing || panelView !== 'activity') return;
  feed.refreshing = true;
  try {
    const path = `/api/conversations/${encodeURIComponent(feed.room)}/activity`;
    let page = await api(path);
    const incoming = [...page.entries];
    // A burst of new actions can span pages. Read through to a known row so a
    // refresh cannot leave a gap between the new head and the retained pages.
    while (feed.seen.size && page.next && !page.entries.some(e=>feed.seen.has(activityEntryKey(e)))) {
      if (activityFeed !== feed || panelView !== 'activity') return;
      page = await api(path+'?before='+encodeURIComponent(page.next));
      incoming.push(...page.entries);
    }
    if (activityFeed !== feed || panelView !== 'activity') return;
    const rows = new Map([...feed.rows.querySelectorAll('.activity-entry')].map(row=>[row.dataset.id+':'+row.dataset.member, row]));
    const content = feed.recent;
    const anchor = content.scrollTop > 0 && [...rows.values()].find(row=>row.getBoundingClientRect().bottom > content.getBoundingClientRect().top);
    const anchorTop = anchor?.getBoundingClientRect().top;
    // 新行动可能跨午夜，先保留按钮和锚点，按合并后的实际顺序重新插入日期。
    feed.rows.querySelectorAll('.journal-date').forEach(el => el.remove());
    let next = feed.rows.firstElementChild;
    const temp = document.createElement('template');
    for (const entry of incoming) {
      const key = activityEntryKey(entry);
      temp.innerHTML = activityRow(entry);
      let row = rows.get(key);
      if (!row) {
        row = temp.content.firstElementChild;
        feed.seen.add(key);
      } else if (row.innerHTML !== temp.content.firstElementChild.innerHTML) {
        row.innerHTML = temp.content.firstElementChild.innerHTML;
      }
      row.dataset.day = temp.content.firstElementChild.dataset.day;
      row.title = temp.content.firstElementChild.title;
      if (row === next) next = next.nextElementSibling;
      else feed.rows.insertBefore(row, next);
    }
    let day;
    for (const row of feed.rows.querySelectorAll('.activity-entry')) day = activityDay(row,day);
    if (anchor) content.scrollTop += anchor.getBoundingClientRect().top - anchorTop;
    if (!rows.size && page.next) {
      feed.next = page.next;
      feed.observer.observe(feed.end);
    }
    feed.status.textContent = feed.seen.size ? '' : '还没有行动记录。';
  } catch { /* A refresh error leaves the currently readable list in place. */ }
  finally {
    feed.refreshing = false;
    if (feed === activityFeed && panelView === 'activity') activityScrolled();
  }
}
function activityScrolled() {
  const feed = activityFeed, content = feed?.recent;
  if (panelView === 'activity' && feed && !content.hidden && content.scrollHeight - content.scrollTop - content.clientHeight < 120) void loadActivityPage(feed);
}

// Keep the list mounted behind its detail. A back action restores the same
// rows and scroll position, while closing the panel discards this session.
async function openActivityRecord(work, actor, invoker) {
  if (!activityFeed || panelView !== 'activity') return;
  const feed = activityFeed, content = $('panel-content');
  feed.top = feed.recent.scrollTop;
  $('inspector').classList.add('drill');
  feed.invoker = invoker;
  feed.overview.hidden = true;
  feed.observer.unobserve(feed.end);
  const detail = document.createElement('article');
  detail.className = 'activity-detail';
  detail.innerHTML = '<p class="activity-empty" role="status">正在读取…</p>';
  content.append(detail);
  panelView = 'activity-detail';
  $('panel-title').textContent = '行动详情';
  $('panel-back').hidden = false;
  $('panel-title').focus({preventScroll:true});
  content.scrollTop = 0;
  try {
    const d = await api(`/api/conversations/${encodeURIComponent(feed.room)}/activity/${encodeURIComponent(work)}?member=${encodeURIComponent(actor || '')}`);
    if (activityFeed !== feed || panelView !== 'activity-detail' || !detail.isConnected) return;
    detail.innerHTML = activityDetailBody(d);
  } catch (error) {
    if (activityFeed === feed && detail.isConnected) detail.textContent = error.message || '无法读取行动详情。';
  }
}
function backToActivity() {
  const feed = activityFeed;
  if (!feed || panelView !== 'activity-detail') return;
  const content = $('panel-content');
  content.querySelector('.activity-detail')?.remove();
  panelView = 'activity';
  $('panel-title').textContent = activityPanelName();
  $('inspector').classList.remove('drill');
  panelRequest++;
  $('panel-back').hidden = true;
  feed.overview.hidden = false;
  refreshActivityOverview();
  feed.recent.scrollTop = feed.top;
  (feed.invoker?.isConnected ? feed.invoker : $('panel-title')).focus({preventScroll:true});
  if (!feed.loaded || feed.next) feed.observer.observe(feed.end);
}
// 从行动进入阅读器时暂存两个已有页面，原生折叠项、加载过的历史和阅读位置都随之保留。
// 正常关闭详情或切换会话仍由 showPanel / closePanel 丢弃这次浏览状态。
function activityReaderOrigin(trigger) {
  return {feed:activityFeed, detail:trigger.closest('.activity-detail'), trigger, top:$('panel-content').scrollTop};
}
function restoreActivity(origin) {
  showPanel('行动详情','','','activity-detail');
  activityFeed = origin.feed;
  $('inspector').classList.add('journal','drill');
  setPanelReturn('activity-back');
  const content = $('panel-content');
  content.append(activityFeed.overview,origin.detail);
  content.scrollTop = origin.top;
  origin.trigger.focus({preventScroll:true});
}

// 只为实际记录的网页地址提供跳转，页面标题和成员说明都按普通文本显示。
function browserPageLink(raw, title) {
  const text = escapeHTML(title || raw || '');
  try {
    const url = new URL(raw);
    if (url.protocol === 'http:' || url.protocol === 'https:') {
      const site = title && title !== raw ? ` <small>${escapeHTML(url.host)}</small>` : '';
      return `<a href="${escapeHTML(url.href)}" title="${escapeHTML(url.href)}" target="_blank" rel="noopener noreferrer">${text}</a>${site}`;
    }
  } catch { /* 旧回执可能没有地址。 */ }
  return text;
}

function browserTimeline(steps) {
  if (!steps?.length) return '';
  const states = {failed:'操作失败', cancelled:'已停止', running:'进行中', unconfirmed:'结果未确认'};
  const rows = steps.map(step=>{
    const time = new Date(step.at).toLocaleTimeString('zh-CN', {hour12:false});
    const status = [states[step.status], step.outcome].filter(Boolean).join(' · ');
    const target = step.target && step.target !== step.label ? ' · '+escapeHTML(step.target) : '';
    return `<li>
      <time title="${escapeHTML(activityTime(step.at))}">${escapeHTML(time)}</time>
      <div><strong>${escapeHTML(step.label)}</strong>${target}
        ${status ? `<small class="${step.status==='failed' ? 'activity-failure' : ''}">${escapeHTML(status)}</small>` : ''}
        ${step.page ? `<div>${browserPageLink(step.url, step.page)}</div>` : ''}
        ${step.destination ? `<div>进入 ${browserPageLink(step.destination)}</div>` : ''}
        ${step.description ? `<div>成员说明 · ${escapeHTML(step.description)}</div>` : ''}
      </div>
    </li>`;
  }).join('');
  return `<section class="detail-part"><h4>浏览器操作</h4><ol class="browser-timeline">${rows}</ol></section>`;
}
async function showEvidence(id) {
  const room=selected;
  showPanel('行动详情','', '<p class="panel-description" role="status">正在读取…</p>',`evidence:${id}`);
  const request=panelRequest;
  const run=await api(`/api/tool-runs/${encodeURIComponent(id)}`);
  // 迟到的读取不能把用户刚打开的另一张浮层覆盖，也不能串到另一个聊天。
  if(request!==panelRequest || selected!==room)return;
  renderEvidence(run);
}
function renderEvidence(run) {
  const d=run.display || {};
  let result=run.result;
  try { result=JSON.parse(result); } catch { /* 历史原文仍可诊断。 */ }
  showPanel(d.title || '行动详情','',`<div class="activity-detail"><div class="activity-owner">${avatar(member(run.member_id),true)}<span><strong>${escapeHTML(authorName(run.member_id))}</strong><small>${dateLabel(run.created_at)} · ${timeLabel(run.created_at)}</small></span></div><p class="activity-outcome">${escapeHTML(d.status)}</p><p class="activity-description">${escapeHTML(d.detail)}</p><div class="activity-links">${sourceLink(d.source_id)}</div>${technicalRecord({status:run.status,arguments:run.arguments,result})}</div>`,`evidence:${run.id}`);
  $('panel-content').dataset.actionSignature=JSON.stringify(run.display);
}

// 工具执行中打开的详情会随 SSE 补上最终结果；保持展开项、滚动和焦点原位。
async function refreshEvidence(summary) {
  // 首次详情仍在读取时由 showEvidence 接管；SSE 不写入尚未形成的内容节点。
  if(!$('panel-content').querySelector('.activity-detail'))return;
  if($('panel-content').dataset.actionSignature===JSON.stringify(summary.display))return;
  const request=panelRequest, room=selected;
  const run=await api(`/api/tool-runs/${encodeURIComponent(summary.id)}`);
  if(request!==panelRequest || selected!==room || panelView!==`evidence:${run.id}`)return;
  const d=run.display || {};
  $('panel-content').querySelector('.activity-description').textContent=d.detail || '';
  $('panel-content').querySelector('.activity-outcome').textContent=d.status || '';
  let result=run.result;
  try { result=JSON.parse(result); } catch { /* 原文保留。 */ }
  const record=$('panel-content').querySelector('.technical-record');
  const box=record.querySelector('.activity-code');
  box.querySelector('code').textContent=JSON.stringify({status:run.status,arguments:run.arguments,result},null,2);
  if (record.open) highlightRecord(box);
  $('panel-content').dataset.actionSignature=JSON.stringify(d);
}
