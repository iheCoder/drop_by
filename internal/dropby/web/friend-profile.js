// 资料内容的图标与聊天工具分开。符号使用外置的本地精简图集，不依赖字体或网络服务。
function friendGlyph(name) {
  return `<svg class="friend-glyph" aria-hidden="true" focusable="false"><use href="/friend-profile-icons.svg#${name}"/></svg>`;
}

function friendHeading(label, glyph) {
  return `<h3 class="friend-heading">${friendGlyph(glyph)}<span>${escapeHTML(label)}</span></h3>`;
}

function friendIdentity(m) {
  const id = escapeHTML(m.id);
  return `<header class="friend-identity">
    <div class="friend-portrait-line">
      ${avatar(m)}
      <div class="friend-name"><h3>${escapeHTML(m.name)}</h3><p>AI 朋友 · ${escapeHTML(chatDateLabel(new Date(m.created_at), new Date()))} 相识</p></div>
    </div>
    <div class="friend-actions">
      <button type="button" class="primary" data-action="direct" data-id="${id}">${friendGlyph('hand-waving')}单独聊聊</button>
      <button type="button" class="secondary" data-action="edit-profile" data-id="${id}">${friendGlyph('identification-badge')}编辑资料</button>
    </div>
  </header>`;
}

// 近期关注属于成员，现场判断属于这段聊天。两者有实际正文时才占位置。
function focusBlock(id) {
  const personal = state.personal_focus?.[id];
  const here = roomData?.member_states?.find(s => s.member_id === id);
  if (!personal?.body && !here?.body) return '';
  const links = (here?.source_ids || []).map((source,i,sources) => {
    const tool = source.startsWith('tool_');
    return `<button type="button" class="quiet" data-action="${tool ? 'evidence' : 'jump-message'}" data-id="${escapeHTML(source)}">${tool ? '查看相关行动' : '回到相关交流'}${sources.length > 1 ? ' '+(i+1) : ''} ↗</button>`;
  }).join('');
  return `<div class="friend-focus">
    ${personal?.body ? `<section>${friendHeading('最近在意','binoculars')}<p class="friend-prose">${escapeHTML(personal.body)}</p></section>` : ''}
    ${here?.body ? `<section>${friendHeading('在这段聊天里','push-pin-simple')}<p class="friend-prose">${escapeHTML(here.body)}</p>${links ? `<div class="friend-focus-links">${links}</div>` : ''}</section>` : ''}
  </div>`;
}

// 接入点和成员工具共同决定网页能力；群内职责也只在当前群显示。
function capabilities(m) {
  const entries = [['list-checks','对话选择题'], ['pen-nib','文字与网页创作']];
  const search=state.search_ready && m.tools?.some(name=>name==='web' || name==='search');
  const fetchPage=state.fetch_ready && m.tools?.some(name=>name==='web' || name==='read_page');
  if (search || fetchPage) entries.push(['globe-hemisphere-west',search && fetchPage ? '搜索与阅读' : search ? '网页搜索' : '阅读网页']);
  entries.push(['brain','检索与记住经历'], ['calendar-check','定时跟进']);
  if (roomData?.conversation.kind === 'group' && roomData.conversation.responsibilities?.some(r => r.member_id === m.id)) {
    entries.push(['git-fork','参与分工与跟进']);
  }
  return `<section class="friend-skills"><h3>可以一起做</h3>
    <ul>${entries.map(([glyph,label]) => `<li>${friendGlyph(glyph)}<span>${label}</span></li>`).join('')}</ul>
  </section>`;
}

// 当前人格与历史版本用同一套章节阅读方式。领域名来自用户，展开时交付完整原文。
function domainProfilesView(profiles = [], showEmpty = false) {
  const entries = profiles || [];
  if (!entries.length && !showEmpty) return '';
  const rows = entries.map(({domain,profile}) => `<details class="friend-domain" data-domain-name="${escapeHTML(domain)}">
    <summary><span><strong>${escapeHTML(domain)}</strong><span class="friend-domain-excerpt">${escapeHTML(domainExcerpt(profile))}</span></span></summary>
    <p class="friend-prose">${escapeHTML(profile)}</p>
  </details>`).join('');
  return `<section class="friend-domains">${friendHeading('领域画像','swatches')}
    ${entries.length ? `<p class="friend-hint">聊到相关话题时，TA 可以查阅对应的画像。</p><div class="friend-domain-list">${rows}</div>` : '<p class="friend-hint">还没有领域画像。</p>'}
  </section>`;
}

function friendControls(id) {
  return `<footer class="friend-controls"><div class="friend-control-list">
    <button type="button" data-action="preference" data-id="${escapeHTML(id)}">${friendGlyph('faders-horizontal')}<span>用一个情景调整特质</span></button>
    <button type="button" data-action="profile-history" data-id="${escapeHTML(id)}">${friendGlyph('clock-counter-clockwise')}<span>看看特质的变化</span></button>
  </div><p class="friend-hint">你可以直接编辑、通过情景问答调整，或在聊天中明确要求修改特质。</p></footer>`;
}

// 记忆与版本历史都能返回原来的阅读位置。实时刷新资料时也保留已读到的章节。
function friendReadingPosition(focus) {
  const panel = $('panel-content');
  return {top:panel.scrollTop, focus, introOpen:panel.querySelector('.friend-intro')?.dataset.expanded === 'true',
    domains:[...panel.querySelectorAll('.friend-domain[open]')].map(row => row.dataset.domainName)};
}

// 只有排版后确实溢出的自我介绍才出现阅读按钮；打开后显示完整原文。
function fitFriendIntro() {
  const intro = document.querySelector('.friend-sheet .friend-intro');
  if (!intro) return;
  const body = intro.querySelector('.friend-prose');
  const button = intro.querySelector('[data-intro-toggle]');
  const expanded = intro.dataset.expanded === 'true';
  button.hidden = !expanded && body.scrollHeight <= body.clientHeight + 1;
  button.setAttribute('aria-expanded', String(expanded));
  button.textContent = expanded ? '收起全文' : '展开全文';
}
window.addEventListener('resize', fitFriendIntro);

function fullProfile(id, position) {
  // 从头像、搜索或记忆页主动进入资料时，取消等待中的跳转。
  // 实时同步只重绘已有资料，不能替用户取消刚刚发起的搜索。
  readingRequest++;
  renderFriendProfile(id, position);
}
function renderFriendProfile(id, position) {
  const m = member(id);
  if (!m) return;
  if (!position && panelView === 'profile:'+id) position = friendReadingPosition();
  showPanel('朋友资料','',`<article class="friend-sheet">
    ${friendIdentity(m)}
    <section class="friend-intro" data-expanded="${!!position?.introOpen}">${friendHeading('自我介绍与特质','fingerprint')}
      <p id="friend-introduction" class="friend-prose">${escapeHTML(m.profile)}</p>
      <button type="button" class="quiet" aria-controls="friend-introduction" data-intro-toggle hidden>展开全文</button></section>
    ${focusBlock(id)}${capabilities(m)}${domainProfilesView(m.domain_profiles,true)}
    <section class="member-recollections" data-memory-preview></section>
    ${friendControls(id)}
  </article>`, 'profile:'+id);
  const panel = $('panel-content');
  const sheet = panel.querySelector('.friend-sheet');
  const intro = sheet.querySelector('.friend-intro');
  intro.querySelector('[data-intro-toggle]').onclick = () => {
    intro.dataset.expanded = String(intro.dataset.expanded !== 'true');
    fitFriendIntro();
  };
  fitFriendIntro();
  sheet.querySelectorAll('.friend-domain').forEach(row => {row.open = !!position?.domains.includes(row.dataset.domainName);});
  panel.dataset.profileSignature = JSON.stringify([m,roomData?.member_states?.find(s => s.member_id === id),state.personal_focus?.[id]]);
  panel.scrollTop = position?.top || 0;
  const initialTop = panel.scrollTop;
  loadMemoryPreview(id).then(() => {
    if (!sheet.isConnected || !position) return;
    // 等记忆占好高度再恢复页尾；已开始手动滚动时，以用户的位置为准。
    if (panel.scrollTop === initialTop) panel.scrollTop = position.top;
    if (position.focus && (document.activeElement === document.body || document.activeElement === $('panel-title') || document.activeElement === $('panel-back'))) {
      sheet.querySelector(position.focus)?.focus({preventScroll:true});
    }
  });
}

let historyOrigin;
async function profileHistory(id) {
  historyOrigin = friendReadingPosition('[data-action="profile-history"]');
  showPanel('特质的变化','','<div class="friend-history" role="status">正在读取…</div>','profile-history:'+id);
  setPanelReturn('profile-history-back','返回朋友资料');
  $('panel-content').scrollTop = 0;
  const host = $('panel-content').querySelector('.friend-history');
  const origins = {created:'初次相识',edit:'你编辑了特质',instruction:'聊天中调整',answer:'情景问答',reflection:'旧版自动更新',previous:'原有特质'};
  try {
    const changes = await api('/api/members/'+encodeURIComponent(id)+'/profile-history');
    if (!host.isConnected) return;
    host.removeAttribute('role');
    const byline = `<header class="recollection-person">${avatar(member(id),true)}<strong>${escapeHTML(member(id).name)}</strong></header>`;
    host.innerHTML = byline + (changes.length ? changes.map(change => `<details>
      <summary><time>${escapeHTML(memoryDay(change.created_at))}</time><strong>${escapeHTML(origins[change.origin] || '特质更新')}</strong></summary>
      <p class="friend-hint">${escapeHTML(change.change_note)}</p><p class="friend-prose">${escapeHTML(change.profile)}</p>
      ${domainProfilesView(change.domain_profiles)}
      <button type="button" class="secondary" data-action="restore-profile" data-id="${escapeHTML(id)}" data-revision="${Number(change.revision)}">用这一版继续编辑</button>
    </details>`).join('') : '<p class="friend-hint">还没有特质变化。</p>');
  } catch (e) {host.textContent=e.message;}
}
