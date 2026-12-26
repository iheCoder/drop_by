'use strict';

// 前端只呈现真实持久化记录。没有示例聊天、模拟输入状态或浏览器端后台定时生成。
const $ = id => document.getElementById(id);
const escapeHTML = value => String(value ?? '').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
let state = { members: [], conversations: [], active_rooms: [] };
let selected = localStorage.getItem('dropby-room') || '';
let roomData = null, messages = [], replyTo = null, artifactQuoteDraft = null, boardDraft = [], loadSequence = 0;
let roomNavigation = 0, hasEarlier = false, hasLater = false;
let refreshTimer, toastTimer, budgetRefreshTimer, currentVersions = [];
let syncingMessages = false, refreshQueued = false, waitingForMessageCheck = false;
const messageCheckInterval = 15_000;
const messageRetryDelay = 2_000;
let currentArtifactIndex = 0, artifactMode = 'preview', panelRequest = 0;
let panelView = '', avatarData = '', avatarIcon = 'cat', avatarColor = 'jade';
let sideTab = 'chats', sending = false, renderedMessages = '', profileBaseline = null;
let chatDay = new Date().toDateString();
let domainEditorIndex = null, domainEditorFresh = false;
let avatarRequest = 0, avatarLoading = false;
const drafts = new Map();
let pendingSubmission = null;
const notificationCursor = {};
const avatarPresets = [['portrait-sky','晴空'],['portrait-cat','墨镜猫'],['portrait-traveler','旅人'],['cat','小猫'],['fox','狐狸'],['bear','小熊'],['rabbit','兔子'],['owl','猫头鹰'],['sprout','嫩芽'],['flower','花朵'],['sun','太阳'],['moon','月亮'],['cloud','云朵'],['ghost','小幽灵'],['orbit','星球']];
const colors = [['jade','青绿'],['apricot','杏橙'],['blue','雾蓝'],['rose','玫瑰'],['violet','浅紫'],['moss','苔绿']];
const icon = name => `<svg class="icon" aria-hidden="true"><use href="/icons.svg#${name}"/></svg>`;
let initialLoad = true;

async function api(path, options = {}) {
  const response = await fetch(path, { ...options, headers: { ...(options.body instanceof FormData ? {} : {'Content-Type': 'application/json'}), ...options.headers } });
  const data = await response.json();
  if (!response.ok) throw new Error(data.error || '请求没有完成，请稍后再试。');
  return data;
}
const post = (path, data) => api(path, { method: 'POST', body: JSON.stringify(data) });
function toast(text) { $('toast').textContent = text; $('toast').hidden = false; clearTimeout(toastTimer); toastTimer = setTimeout(() => $('toast').hidden = true, 5000); }
function member(id) { return state.members.find(m => m.id === id); }
// 列表、选择器和浮卡共享当前人物说明，不再展示创建时留下的 direction。
// 摘录只截短原文，不根据一次聊天另生成或持久化一份人格。
function memberIntroduction(m) {
  const text=(m?.profile || '').trim();
  if(!text || text==='性格和兴趣尚未设定，可在实际交流中逐步形成；不虚构过往经历。') return '边聊，边认识';
  return text.length>90 ? `${text.slice(0,90)}…` : text;
}
function authorName(id) { return id === 'user' ? (state.profile?.name || '你') : member(id)?.name || '成员'; }
// 已有成员使用稳定的图形头像；视觉升级不重写成员身份或历史记录。
function presetFor(m) {
  const seed = Array.from(m?.id || m?.name || '友').reduce((total, c) => total + c.codePointAt(0), 0);
  return avatarPresets.some(([id]) => id === m?.avatar_icon) ? m.avatar_icon : avatarPresets[seed % avatarPresets.length][0];
}
function avatar(m, small = false) {
  const preset = presetFor(m);
  const portrait = preset.startsWith('portrait-') ? `<img src="/assets/${preset}.webp" alt="">` : m?.color === 'user' ? icon('user-round') : `<svg aria-hidden="true"><use href="/avatars.svg#${preset}"/></svg>`;
  return `<span class="avatar ${escapeHTML(m?.color || 'jade')} ${small ? 'small' : ''}" aria-hidden="true">${m?.avatar ? `<img src="${escapeHTML(m.avatar)}" alt="">` : portrait}</span>`;
}
function groupAvatar(c) {
  if (c.avatar) return avatar({avatar:c.avatar});
  const people = c.member_ids.map(member).filter(Boolean).slice(0, 2);
  return people.length > 1 ? `<span class="group-portrait" aria-hidden="true">${people.map(m => avatar(m, true)).join('')}</span>` : `<span class="group-icon" aria-hidden="true">${icon('users')}</span>`;
}
function timeLabel(date) { return new Date(date).toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit' }); }
function dateLabel(date) { return new Date(date).toLocaleDateString('zh-CN', { month: 'long', day: 'numeric' }); }

function chatDateLabel(date, today) {
  return date.getFullYear() === today.getFullYear() ? dateLabel(date) : `${date.getFullYear()}年${dateLabel(date)}`;
}

// 和时分使用同一个浏览器本地时区，按日历日期判断今天。
function chatTimestamp(value, today, includePastTime = false) {
  const date = new Date(value);
  if (date.toDateString() === today.toDateString()) return timeLabel(date);
  const day = chatDateLabel(date, today);
  return includePastTime ? `${day} ${timeLabel(date)}` : day;
}

// 周边界由服务端统一计算；界面只呈现它返回的重置时刻，不按浏览器时区另算一周。
function budgetResetLabel() {
  const reset = new Date(state.usage?.reset_at);
  if (!Number.isFinite(reset.getTime())) return '';
  const timeZone = state.usage.time_zone;
  const format = {month:'numeric',day:'numeric',hour:'2-digit',minute:'2-digit'};
  try {
    const zoneLabel=timeZone === 'Asia/Shanghai' ? '北京时间' : timeZone ? new Intl.DateTimeFormat('zh-CN',{timeZone,timeZoneName:'short'}).formatToParts(reset).find(p=>p.type==='timeZoneName')?.value : '本地时间';
    return `${reset.toLocaleString('zh-CN', {...format,...(timeZone ? {timeZone} : {})})}（${zoneLabel || '本地时间'}）`;
  } catch {
    // 未配置时区的服务可能返回 Local；仍显示同一绝对时刻，并明确这是浏览器本地时间。
    return `${reset.toLocaleString('zh-CN', format)}（本地时间）`;
  }
}

// 识别站内原图、音视频和文件下载地址，供聊天与作品正文使用。
function attachmentKind(path) {
  if (/^\/api\/(?:chat-media\/file\/[^/]+\/\d+|workspace-files\/tool_[a-zA-Z0-9_-]+)$/.test(path)) return 'file';
  if (/^\/api\/(?:chat-images\/[^/]+|conversations\/[^/]+\/messages\/[^/]+\/images|generated-images\/tool_[a-zA-Z0-9_-]+)\/\d+$/.test(path)) return 'image';
  return path.match(/^\/api\/chat-media\/(audio|video)\/[^/]+\/\d+$/)?.[1] || '';
}

// Markdown 先解析再用本地 DOMPurify 白名单清洗。聊天不是 HTML 执行环境；
// 图文消息由 media.markdown 处理，完整 HTML 作品在预览页运行。
function richText(text) {
  return renderProse(marked.parse(String(text || ''), {gfm:true,breaks:true}));
}
function renderProse(markup, extraTags = []) {
  const fragment = DOMPurify.sanitize(markup, {
    RETURN_DOM_FRAGMENT:true, ALLOW_DATA_ATTR:false,
    ALLOWED_TAGS:['p','br','strong','em','del','blockquote','ul','ol','li','pre','code','a','hr','h1','h2','h3','h4','h5','h6','table','thead','tbody','tr','th','td',...extraTags],
    ALLOWED_ATTR:['href','title','start','align']
  });
  for (const link of fragment.querySelectorAll('a')) {
    const href = link.getAttribute('href') || '';
    if (!/^https?:\/\//i.test(href) && !attachmentKind(href.split(/[?#]/)[0])) link.removeAttribute('href');
    else { link.target='_blank'; link.rel='noopener noreferrer'; }
  }
  for (const table of [...fragment.querySelectorAll('table')]) {
    const wrap=document.createElement('div'); wrap.className='markdown-table'; wrap.tabIndex=0;
    wrap.setAttribute('role','region'); wrap.setAttribute('aria-label','可横向滚动的表格');
    table.replaceWith(wrap); wrap.append(table);
  }
  const container=document.createElement('div'); container.className='markdown'; container.append(fragment);
  return container.outerHTML;
}

async function refresh(signal) {
  try {
    state = await api('/api/state', {signal});
    // 新私聊也能提醒；通知游标和已读游标分开，围观其他群不会把它们误标为已读。
    for (const c of state.conversations) {
      const previous = notificationCursor[c.id];
      if (!initialLoad && document.hidden && c.last_seq > (previous || 0) && 'Notification' in window && Notification.permission === 'granted') {
        const data = await api(`/api/conversations/${c.id}?activity=paged`, {signal});
        for (const m of data.messages.filter(m => m.seq > (previous || 0) && m.notify && m.author_id !== 'user' && m.author_id !== 'system')) {
          const n = new Notification(`${authorName(m.author_id)} · ${c.name}`, { body: m.body.slice(0, 120), tag: m.id });
          n.onclick = () => { window.focus(); openRoom(c.id); n.close(); };
        }
      }
      notificationCursor[c.id] = c.last_seq;
    }
    initialLoad = false;
    renderSidebar();
    renderMyProfile();
    // 周额度恢复即刷新提示；这是账户状态刷新，不会触发模型或重复轮询。
    clearTimeout(budgetRefreshTimer);
    const untilReset=new Date(state.usage?.reset_at).getTime()-Date.now();
    if (untilReset>0) budgetRefreshTimer=setTimeout(scheduleRefresh,Math.min(untilReset+100,2147483647));
    const banner = !state.model_ready ? '聊天服务暂未连接，仍可以查看记录和编辑朋友资料。' : state.budget_blocked ? '可用额度暂时不足，进展已保留。恢复后会继续，也可以在个人中心查看。' : !state.search_ready ? '网页探索暂未接通，聊天和本地创作仍可使用。' : '';
    $('service-banner').textContent = banner; $('service-banner').hidden = !banner;
    if (workspaceView === 'account') updateAccountUsage();
    if (workspaceView === 'budget') updateBudgetPreview();
    if (workspaceView === 'usage') refreshUsageAnalysis();
    if (!selected || !state.conversations.some(c => c.id === selected)) {
      selected = state.conversations.find(c => !c.archived_at)?.id || state.conversations[0]?.id || '';
    }
    if (selected) await loadConversation(selected, true, signal); else renderWelcome();
  } catch (error) {
    if (signal) throw error;
    toast(error.message);
  }
}

function scheduleRefresh() {
  // 实时通知合并处理。连续失败后由定时检查接手，避免通知不断触发重试。
  if (waitingForMessageCheck) return;
  clearTimeout(refreshTimer);
  refreshTimer = setTimeout(() => {
    refreshTimer = undefined;
    syncMessages();
  }, 150);
}

async function syncMessages(checkOnly = false) {
  if (syncingMessages) {
    if (!checkOnly) refreshQueued = true;
    return;
  }
  if (checkOnly && (document.hidden || $('workspace-page').open || refreshTimer)) return;
  // 借用已有的消息检查，让页面开过午夜时也能更新标签，无需重新请求历史。
  if (checkOnly) {
    // 成员可能与浏览器处于不同时区，沿用消息检查更新跨日的声纹。
    if (panelView === 'status') refreshWakeDay();
    const day = new Date().toDateString();
    if (day !== chatDay) {
      chatDay = day;
      renderSidebar();
      if (roomData) renderMessages(false);
    }
  }
  if (checkOnly && !selected && !waitingForMessageCheck) return;

  syncingMessages = true;
  const notice = $('message-sync-notice');
  // 如果上一次更新失败，直接补读，避免只查到相同编号就误判为恢复。
  let needsRefresh = !checkOnly || waitingForMessageCheck;
  try {
    const attempts = waitingForMessageCheck ? 1 : 2;
    for (let attempt = 0; attempt < attempts; attempt++) {
      const signal = AbortSignal.timeout(8_000);
      try {
        if (!needsRefresh) {
          const room = selected;
          const {last_seq} = await api(`/api/conversations/${room}/latest`, {signal});
          if (selected !== room) return;
          // 浏览历史片段时，末行本来就不是会话末尾。用侧栏已同步的序号检测新消息。
          const known = hasLater ? state.conversations.find(c => c.id === room)?.last_seq : latestLoadedSequence();
          needsRefresh = roomData?.conversation.id !== room || last_seq > (known || 0);
        }
        if (needsRefresh) await refresh(signal);
        waitingForMessageCheck = false;
        notice.hidden = true;
        return;
      } catch {
        if (attempt + 1 < attempts) await new Promise(resolve => setTimeout(resolve, messageRetryDelay));
      }
    }
    waitingForMessageCheck = true;
    notice.hidden = false;
  } finally {
    syncingMessages = false;
    if (refreshQueued) {
      refreshQueued = false;
      scheduleRefresh();
    }
  }
}

function renderSidebar() {
  const today = new Date();
  const {conversations, members:people} = state;
  // 活跃会话在前，已归档群聊自然沉在列表下方；不做二级菜单、不加分隔线、不显示计数角标。
  const ordered = [...conversations.filter(c => !c.archived_at), ...conversations.filter(c => c.archived_at)];
  $('conversation-list').innerHTML = ordered.length ? ordered.map(c => {
    const m = c.kind === 'direct' ? member(c.member_ids[0]) : null;
    const archived = Boolean(c.archived_at);
    const unread = !archived && c.last_seq > (seen[c.id] || 0) && c.id !== selected;
    // 升级前的日预算提示仍是原始聊天记录，不能在列表里冒充今天的额度状态。
    const previewNode=document.createElement('div'); previewNode.innerHTML=richText(c.last_message);
    const preview=previewNode.textContent.replace(/\s+/g,' ').trim();
    return `<button class="room-button ${c.id === selected ? 'selected' : ''} ${archived ? 'is-archived' : ''}" data-action="open-room" data-id="${c.id}" ${c.id === selected ? 'aria-current="page"' : ''} ${archived ? 'aria-description="已归档群聊"' : ''}>${m ? avatar(m) : groupAvatar(c)}<span class="room-copy"><span class="room-heading"><span class="room-name">${escapeHTML(c.name)}</span><span class="room-meta">${archived ? `<span class="room-archive-mark" title="已归档" aria-hidden="true">${icon('archive')}</span>` : ''}<time class="room-time">${c.updated_at ? chatTimestamp(c.updated_at, today) : ''}</time></span></span><span class="room-preview">${escapeHTML(preview || '从一句随口的话开始')}</span></span>${unread ? '<span class="unread" aria-label="有新消息"></span>' : ''}</button>`;
  }).join('') : `<p class="side-empty">还没有聊天。<br>先认识一位新朋友吧。</p>`;
  $('member-list').innerHTML = people.length ? people.map(m => `<button class="person-button" data-action="profile" data-id="${m.id}">${avatar(m)}<span class="person-copy"><span class="person-name">${escapeHTML(m.name)}</span><span class="person-note">${escapeHTML(memberIntroduction(m))}</span></span>${icon('chevron-right')}</button>`).join('') : `<p class="side-empty">一个名字，一个头像。<br>其余的，边聊边认识。</p>`;
  $('conversation-list').hidden = sideTab !== 'chats';
  $('member-list').hidden = sideTab !== 'people';
  for (const name of ['chats','people']) {
    const tab = $(name + '-tab');
    tab.setAttribute('aria-selected', String(sideTab === name)); tab.tabIndex = sideTab === name ? 0 : -1;
  }
  // 桌面导航与窄屏标签共享同一选择；缩放后不留下另一套高亮状态。
  document.querySelectorAll('.rail-navigation [aria-pressed]').forEach(button => {
    const active = button.dataset.action === `rail-${sideTab}`;
    button.classList.toggle('active', active); button.setAttribute('aria-pressed', String(active));
  });
}
function renderWelcome() {
  $('main').classList.remove('is-archived');
  $('start-call').hidden = true;
  $('welcome').hidden = false; $('chat-body').hidden = true; $('composer-wrap').hidden = true; $('archived-bar').hidden = true; $('show-boards').hidden = true; $('show-artifacts').hidden = true; $('show-activity').hidden = true; $('show-status').hidden = true;
  $('room-title').textContent = '有空，来坐坐'; $('room-subtitle').textContent = '从认识一位朋友开始';
  renderHeaderPeople(null); delete $('chat-header').dataset.kind; $('room-details').disabled = true;
  $('welcome-action').innerHTML = state.members.length ? `邀请朋友，开一个群 ${icon('plus')}` : `认识第一位朋友 ${icon('plus')}`;
}

// 草稿属于具体会话。切换聊天时保留输入和引用，回来后可以接着写。
function rememberDraft() {
  // 启动时 selected 只是上次的选择，尚未载入的输入框不代表该会话的草稿。
  if (!roomData || selected !== roomData.conversation.id) return;
  const skills = skillPicker.picks(), body = $('message-input').value;
  if (body || replyTo || artifactQuoteDraft || imageDraft.length || boardDraft.length || skills.length) {
    drafts.set(selected, {skills, body, reply:replyTo, images:imageDraft, artifact:artifactQuoteDraft, boards:boardDraft});
  } else drafts.delete(selected);
}
function restoreDraft(id) {
  const draft = drafts.get(id);
  replyTo = draft?.reply || null;
  artifactQuoteDraft = draft?.artifact || null;
  boardDraft = draft?.boards || [];
  skillPicker.restore(draft?.skills);
  $('message-input').value = draft?.body || '';
  setImageDraft(draft?.images || []);
  renderReply();
  sizeComposer();
}
function sizeComposer() {
  const input = $('message-input'); input.style.height = 'auto';
  input.style.height = `${Math.min(160, input.scrollHeight)}px`;
  // 成员与技能候选共用输入框上方的空间，长名单自身滚动。
  for (const list of document.querySelectorAll('.mention-options:not([hidden])')) {
    const room = $('composer').getBoundingClientRect().top - $('chat-header').getBoundingClientRect().bottom - 10;
    const height = Math.max(40, room) + 'px';
    list.style.maxHeight = list.id === 'skill-options' ? `min(45dvh, ${height})` : height;
  }
  $('send').disabled = sending || (!input.value.trim() && !skillPicker.picks().length && !imageDraft.length && !artifactQuoteDraft && !boardDraft.length);
}
function selectRoom(id) {
  showCardPicker(false);
  closeTransient();
  closeWorkspace(false);
  if (id !== selected) {
    skillPicker.close();
    rememberDraft(); closePanel(); selected = id; messages = []; renderedMessages = ''; hasLater = false;
  }
  localStorage.setItem('dropby-room', id); $('sidebar').classList.remove('open'); $('mobile-nav').setAttribute('aria-expanded','false'); renderSidebar();
}

// 打开聊天、作品所在的群和历史消息都先读目标会话。请求还在等待或失败时，
// 画面、草稿、本地记录和发送地址必须一起留在原群。只有最后一次跳转能切换它们。
async function openRoom(id, {around = '', closeDetails = false} = {}) {
  // 读者可能改去看作品或朋友，聊天窗口仍是同一个。这些操作也要取消旧跳转，
  // 但无需让该窗口内的正常翻页失效，所以分别检查会话与阅读请求。
  const navigation = ++roomNavigation, request = ++readingRequest, sequence = loadSequence;
  const current = () => navigation === roomNavigation && request === readingRequest;
  const query = new URLSearchParams({activity:'paged'});
  if (around) query.set('around', around);
  const data = await api(`/api/conversations/${id}?${query}`);
  if (!current()) return null;

  // 等待期间若发生了实时更新，按即将显示的新窗口再同步一次。
  if (sequence !== loadSequence) scheduleRefresh();
  if (selected === id && panelView && (around || closeDetails)) closePanel();
  selectRoom(id);
  const target = await displayConversation(data, ++loadSequence, true, around);
  if (!current()) return null;
  return around ? target : true;
}

async function loadConversation(id, preserve, signal) {
  // 从历史发送后回最新也属于原发送流程，不能把刷新算作一次新的用户跳转。
  const stillHere = captureReadingPosition();
  let sequence = ++loadSequence;
  const reset = !preserve || roomData?.conversation.id !== id;
  const query = new URLSearchParams({activity:'paged'});
  const oldestCard = !reset && messages.find(m => m.card);
  if (oldestCard) query.set('cards_from', oldestCard.seq);
  // 仍在历史中时，刷新窗口以当前最后一条为界。旧投票、接龙照常更新，
  // 新消息留在最新页，避免一次实时事件拉回几千条中间记录或带走阅读位置。
  const through = !reset && hasLater && messages.at(-1).seq;
  if (through) query.set('before', through + 1);
  const data = await api(`/api/conversations/${id}?${query}`, {signal});
  // 原地查看引用也会使旧跳转失效，但不应丢掉同一窗口正在同步的投票和接龙。
  // 真正换了会话或历史窗口时，selected 或 loadSequence 会拦住旧刷新。
  if (selected !== id || (!preserve && !stillHere())) return;
  if (sequence !== loadSequence) {
    if (preserve) return;
    // 点“回到最新”时可能恰有旧片段的刷新在等待。先完成明确的跳转，
    // 再以新窗口补一次刷新，防止旧响应盖住最新页。
    sequence = ++loadSequence;
    scheduleRefresh();
  }
  if (!reset) {
    // 离线期间若新增超过一整页，最新页和已加载历史可能没有交集。沿原序号
    // 向前读到衔接处，避免在界面中间留下一段点“更早”也找不回来的空白。
    const newest = messages.at(-1)?.seq;
    let page = data;
    const incoming = [...page.messages];
    while (!through && newest && page.has_earlier && page.messages[0]?.seq > newest) {
      page = await fetchMessagePage(id, page.messages[0].seq, signal);
      if (sequence !== loadSequence || selected !== id) return;
      incoming.push(...page.messages);
    }
    // 通话的身份由通话号决定，里面某段原话的顺序只影响转写阅读器。
    const key = m => m.voice_call ? 'call-'+m.voice_call : m.id;
    const combined = new Map(messages.map(m => [key(m), m]));
    for (const [id, card] of Object.entries(data.historical_cards || {})) {
      if (combined.has(id)) combined.get(id).card = card;
    }
    // 命中靠近末尾时，前后文可能不足整页。刷新不能偷偷在顶部补入更早的消息，
    // 否则同一个 scrollTop 会落到另一条消息上。只有点“查看更早”才往前翻。
    const first = messages[0]?.seq || 0;
    for (const m of incoming) if (m.seq >= first) combined.set(key(m), m);
    messages = [...combined.values()].filter(m => !m.id.startsWith('budget_')).sort((a, b) => a.seq - b.seq);
  }
  await displayConversation(data, sequence, reset);
  return sequence === loadSequence && selected === id;
}

async function displayConversation(data, sequence, reset, targetID = '') {
  if (reset) {
    messages = data.messages;
    hasEarlier = data.has_earlier;
    hasLater = !!data.has_later;
  }
  const c = data.conversation, id = c.id;
  const changedRoom = roomData?.conversation.id !== id;
  roomData = data;
  $('chat-header').dataset.kind=c.kind;
  $('start-call').hidden = c.kind !== 'direct';
  const archived = Boolean(data.conversation.archived_at);
  $('main').classList.toggle('is-archived', archived);
  $('chat-header').classList.toggle('room-archived', archived);
  $('welcome').hidden = true; $('chat-body').hidden = false; $('composer-wrap').hidden = archived; $('archived-bar').hidden = !archived;
  // 首次载入、回退到可用会话和手动切群共用这一处。普通刷新不能覆盖正在输入的内容。
  if (changedRoom) restoreDraft(id);
  $('room-title').textContent = c.name; $('room-details').disabled = false;
  renderHeaderPeople(c);
  const paused = [c.discussion_paused && '讨论已暂停', c.research_paused && '研究已停止'].filter(Boolean);
  $('chat-header').classList.toggle('room-paused', !archived && paused.length > 0);
  if (archived) {
    const day = chatDateLabel(new Date(c.archived_at), new Date());
    $('room-subtitle').innerHTML = `${icon('archive')}<span>已归档 · ${escapeHTML(day)}</span>`;
    $('archived-bar').querySelector('[data-action="unarchive-group"]').dataset.id = id;
  } else {
    $('room-subtitle').textContent = [c.kind === 'direct' ? '私聊 · AI 朋友' : '', ...paused].filter(Boolean).join(' · ');
  }
  $('show-boards').hidden = c.kind !== 'group'; $('show-artifacts').hidden = false; refreshBadges();
  $('message-input').placeholder = data.messages.some(m => m.question && m.question_status === 'open') ? '写下你的回答，或者聊点别的…' : '说点什么…';
  $('earlier').hidden = !hasEarlier;
  $('later').hidden = !hasLater;
  $('show-activity').hidden = false;
  $('show-status').hidden = false;
  $('work-count').textContent = roomData.plans?.length || '';
  renderMemberPresence();
  if (panelView === 'transcript') document.querySelector('.call-reader')?.dispatchEvent(new Event('callupdate'));
  if (panelView === 'activity') void refreshActivityHead();
  if (panelView === 'activity-detail') void refreshActivityDetail();
  if (panelView === 'status') refreshStatus();
  if (panelView.startsWith('evidence:')) {
    const run=data.tool_runs.find(r=>r.id===panelView.slice(9));
    if(run) await refreshEvidence(run);
    if(sequence!==loadSequence || selected!==id)return;
  }
  refreshPersonCard();
  if (panelView === 'artifacts' && $('panel-content').dataset.artifactListSignature !== JSON.stringify(data.artifacts.map(a => [a.id,a.version,a.title]))) {
    paintShelf($('panel-content').scrollTop);
  }
  if (panelView === 'room') roomDetails(false);
  if (panelView.startsWith('profile:')) {
    const id = panelView.slice(8), current = member(id);
    const signature = JSON.stringify([current, roomData.member_states?.find(s => s.member_id === id),state.personal_focus?.[id]]);
    if ($('panel-content').dataset.profileSignature !== signature) renderFriendProfile(id);
  }
  if (activePage) syncArtifact();
  const call = targetID && messages.find(m=>m.voice_time?.target===targetID);
  const target = renderMessages(reset, {targetID:call ? '' : targetID});
  if (call) {
    $('call-'+call.voice_call)?.scrollIntoView({block:'center',behavior:'instant'});
    return openVoiceHistory(call,targetID);
  }
  return target;
}

function renderMessages(scrollToBottom, {targetID, keepTop} = {}) {
  const body = $('chat-body'), previousTop = body.scrollTop;
  const nearBottom = body.scrollHeight - body.scrollTop - body.clientHeight < 110;
  const today = new Date();
  const signature = JSON.stringify([today.toDateString(), messages.map(({reactions, ...message}) => message), state.profile, state.members.map(m => [m.id,m.name,m.avatar,m.avatar_icon,m.color]), roomData.reply_notice]);
  // SSE 也会报告后台活动。聊天内容没变时保留 DOM 和键盘焦点，避免打断正在点选的问题。
  if (signature === renderedMessages && !scrollToBottom) { syncLoadedReactions(); updateLatestButton(); return; }
  // 输入法选词靠浏览器持有原编辑行；等这一段上屏再刷新，才能保住候选词。
  if (!scrollToBottom && $('messages').querySelector('.relay-write textarea[data-composing]')) return;
  renderedMessages = signature;
  let lastDate = '', previous;
  // 同一分钟、同一人、同一段回复只显示一次头像和名字。系统提示、作品、投票等保留各自的上下文。
  function continues(m){
    const prior=previous;
    previous=m;
    return prior && prior.author_id===m.author_id && prior.reply_to===m.reply_to &&
      !prior.artifact_quote && !m.artifact_quote && !prior.card && !m.card &&
      !prior.whiteboards?.length && !m.whiteboards?.length &&
      !prior.artifacts?.length && !m.artifacts?.length &&
      Math.floor(Date.parse(prior.created_at)/60000)===Math.floor(Date.parse(m.created_at)/60000);
  }
  const lastHumanSeq = Math.max(0, ...messages.filter(m => m.author_id === 'user' && !m.voice_call).map(m => m.seq));
  // 只展示公开消息明确分享的成果版本。安静研究保存的作品留在成果集合里，
  // 不因数据库多了一份草稿，就替角色自动在群里发布内容。
  closeMessageMenu();
  // 新消息触发重绘时保留正在浏览的投票名单和键盘焦点。
  const listOffsets = [...$('messages').querySelectorAll('.voter-fold:not([inert]) ul')].map(el => [el.id,el.scrollTop]);
  const voteFocus = document.activeElement.closest?.('[data-vote-option],.inline-voters')?.id;
  const relayPosition = rememberRelayPosition();
  const expandedCalls = new Set([...$('messages').querySelectorAll('.call-record[open]')].map(el => el.id));
  const threadHTML = messages.length ? messages.map(m => {
    // 隐藏的旧预算记录不占用当天的分隔线。
    if (m.author_id === 'system' && m.id.startsWith('budget_')) return '';
    const date = chatDateLabel(new Date(m.created_at), today);
    const divider = date !== lastDate ? `<div class="date-divider">${date}</div>` : '';
    lastDate = date;
    if (m.voice_call) {
      previous = null;
      return divider + voiceRecordCard(m, expandedCalls);
    }
    if (m.author_id === 'system') {
      previous=null;
      if (m.body.startsWith('这次运行暂未完成')) return `${divider}<details class="system-message" id="message-${escapeHTML(m.id)}"><summary>${chatTimestamp(m.created_at, today, true)} 的一次行动中断了 · 查看当时记录</summary><p>${escapeHTML(m.body)}</p><button class="quiet" data-action="activity">查看动态</button></details>`;
      return `${divider}<div class="system-message" id="message-${escapeHTML(m.id)}" role="status">${escapeHTML(m.body)}</div>`;
    }
    const isUser = m.author_id === 'user', person = isUser ? state.profile : member(m.author_id);
    const quoted = messages.find(q => q.id === m.reply_to);
    const quote = m.reply_to ? `<button class="quote" data-action="jump-message" data-id="${m.reply_to}" aria-label="查看引用的消息"><strong>${escapeHTML(quoted ? authorName(quoted.author_id) : '较早的消息')}</strong><span>${escapeHTML(quoted ? (quoted.body || attachmentSummary(quoted)).slice(0,100) : '点击查看这段交流')}</span></button>` : '';
    const q = m.question, open = q && m.question_status === 'open' && m.seq > lastHumanSeq;
    const options = q?.options || [];
    const choices = open && options.length ? `<div class="question-options quick-answers">${options.map((option,i) => `<button class="question-option" data-action="answer-question" data-id="${m.id}" data-option="${i}"><span>${escapeHTML(option)}</span>${icon('message-circle')}</button>`).join('')}</div>` : '';
    const hint = open ? `<span class="question-hint">${options.length ? '点一句直接回复，也可以自己写。' : '可以直接写下你的回答。'}</span>` : '';
    const question = q ? `${m.body !== q.text ? `<span class="question-text">${m.body ? '\n\n' : ''}${escapeHTML(q.text)}</span>` : ''}${choices}${hint}${m.question_status === 'answered' ? '<span class="question-closed">已回答</span>' : ''}` : '';
    const prose = m.body && m.card?.kind !== 'chain' ? media.markdown(m.body) : '';
    const caption = m.card?.kind === 'reveal' ? '<div class="reveal-caption">'+cardGlyph('reveal')+'揭晓</div>' : '';
    return `${divider}<article class="message ${isUser ? 'user-message' : ''}${continues(m) ? ' together' : ''}" id="message-${m.id}" data-message-id="${m.id}">${isUser ? avatar(person) : `<button class="avatar-button" data-action="profile" data-id="${m.author_id}" aria-label="了解 ${escapeHTML(authorName(m.author_id))}">${avatar(person)}</button>`}<div class="message-content"><div class="message-meta"><strong>${escapeHTML(authorName(m.author_id))}</strong><time datetime="${m.created_at}">${chatTimestamp(m.created_at, today, true)}</time><button type="button" class="message-menu-trigger" popovertarget="message-menu" data-id="${m.id}" aria-label="消息操作" aria-haspopup="dialog" aria-controls="message-menu" aria-expanded="false">${icon('ellipsis')}</button></div><div class="message-bubble${m.images?.length && !m.media?.length && !m.body && !m.reply_to && !m.artifact_quote && !m.whiteboards?.length ? ' media-only' : ''}">${artifactQuoteButton(m)}${chatAttachments(m)}${caption}${prose}${question}${interactiveCard(m)}</div>${groupBoards.cards(m)}${quote}${replyNoticeFor(m)}${m.artifacts?.length ? `<div class="message-artifacts">${m.artifacts.map(artifactCard).join('')}</div>` : ''}<div class="message-reactions" hidden></div></div></article>`;
  }).join('') : `<div class="empty-chat"><div class="empty-avatars">${roomData.conversation.member_ids.map(id => avatar(member(id))).join('')}</div><strong>${roomData.conversation.kind === 'direct' ? `和 ${escapeHTML(authorName(roomData.conversation.member_ids[0]))} 打个招呼` : '人到齐了，随便聊聊'}</strong><p>一个念头、一件小事、一个好奇的问题。<br>从哪里开始，都可以。</p></div>`;
  media.renderThread(threadHTML);
  for (const [id,top] of listOffsets) if ($(id)) $(id).scrollTop = top;
  if (voteFocus) $(voteFocus)?.focus({preventScroll:true});
  refreshBadges();
  observeArtifactCards();
  syncLoadedReactions();
  restoreRelayPosition(relayPosition);
  // 先把实际命中行放到视口内再判断已读，避免先滚到底部造成闪动和错误回执。
  const target = targetID && $(`message-${targetID}`);
  if (target) {
    if (target.matches('details')) target.open = true;
    target.scrollIntoView({block:'center', behavior:'instant'});
  } else {
    const follow = nearBottom && !hasLater && !keepTop && !relayPosition.selection;
    body.scrollTop = scrollToBottom || follow ? body.scrollHeight : previousTop;
  }
  updateLatestButton();
  return target;
}
// 卡片以第一句参与翻页，已读位置要覆盖最后一句，不能把电话中途的文字跳过去。
function latestLoadedSequence() {
  return messages.reduce((seq,m)=>Math.max(seq,m.seq,m.voice_time?.last_seq || 0),0);
}
function updateLatestButton() {
  const body = $('chat-body'), away = hasLater || body.scrollHeight - body.scrollTop - body.clientHeight >= 110;
  $('latest-messages').hidden = !away || !messages.length;
  const last = hasLater ? messages.at(-1)?.seq || 0 : latestLoadedSequence();
  if (!away && selected === roomData?.conversation.id && last > (seen[selected] || 0) &&
      !(narrowReader.matches && !$('inspector').hidden) && userReads.visible(body)) {
    userReads.chat(selected, last);
  }
}
function fetchMessagePage(room, before, signal) {
  return api(`/api/conversations/${room}/messages?before=${before}`, {signal});
}

async function jumpToMessage(id) {
  // 引用也可能来自当前历史片段之后。已有行直接定位，未加载的行按 ID 读取上下文。
  // 加载中的作品也不能盖住这次跳转。页面内定位不会经过 openRoom，
  // 因此在这里让先前的会话请求失效，不必重新请求已有的消息。
  const preview = messages.find(m=>m.voice_time?.preview.some(line=>line.id===id));
  if (preview) {
    roomNavigation++;
    readingRequest++;
    $('call-'+preview.voice_call)?.scrollIntoView({block:'center',behavior:'instant'});
    return openVoiceHistory(preview,id);
  }
  let target = $(`message-${id}`);
  if (target) {
    roomNavigation++;
    readingRequest++;
    if (panelView.startsWith('artifact:')) closePanel();
    if (target.matches('details')) target.open = true;
    target.scrollIntoView({block:'center',behavior:window.matchMedia('(prefers-reduced-motion: reduce)').matches ? 'auto' : 'smooth'});
  } else {
    target = await openRoom(selected, {around:id});
    if (!target) return;
  }
  target.classList.add('highlight'); setTimeout(() => target.classList.remove('highlight'),1800);
}

function renderReply() {
  renderArtifactDraft();
  groupBoards.renderDraft();
  $('reply-preview').hidden = !replyTo;
  $('reply-preview').innerHTML = replyTo ? `<span>接 ${escapeHTML(authorName(replyTo.author_id))} 的话：${escapeHTML((replyTo.body || attachmentSummary(replyTo)).slice(0, 140))}</span><button class="icon-button" data-action="clear-reply" aria-label="取消引用">${icon('x')}</button>` : '';
}
function showMentions() {
  const text = $('message-input').value.slice(0, $('message-input').selectionStart), match = text.match(/[@＠]([^\s@＠]{0,24})$/);
  if (!match || !roomData) { $('mention-options').hidden = true; return; }
  const choices = roomData.conversation.member_ids.map(member).filter(m => m.name.includes(match[1]));
  $('mention-options').innerHTML = choices.map(m => `<button type="button" data-action="mention" data-id="${m.id}">${avatar(m, true)}${escapeHTML(m.name)}</button>`).join('');
  $('mention-options').hidden = !choices.length;
}

function syncPanelButtons() {
  $('header-members').querySelector('.roster-more')?.setAttribute('aria-expanded', String(panelView === 'room'));
  $('show-activity').setAttribute('aria-expanded', String(panelView.startsWith('activity')));
  $('show-status').setAttribute('aria-expanded', String(panelView === 'status'));
  $('show-boards').setAttribute('aria-expanded', String(panelView === 'boards' || !!$('wb-peek')?.matches(':popover-open')));
  $('show-artifacts').setAttribute('aria-expanded', String(panelView.startsWith('artifact')));
  const directProfile = roomData?.conversation.kind === 'direct' && $('person-popover').matches(':popover-open') && personID === roomData.conversation.member_ids[0];
  $('room-details').setAttribute('aria-expanded', String(panelView === 'room' || directProfile));
}

// 同一个面板返回键服务于动态、记忆和特质历史。切换页面时一并重置动作和读屏名称。
function setPanelReturn(action, label = '返回行动') {
  const button = $('panel-back');
  button.dataset.action = action || 'activity-back';
  button.title = label;
  button.setAttribute('aria-label', label);
  button.hidden = !action;
}

// 详情是聊天旁的一个页面，不再用遮罩和模态弹窗打断交流。
function showPanel(title, description, body, view = '') {
  clearReadingUI();
  disposeActivity();
  setPanelReturn();
  closeTransient();
  const opening=$('inspector').hidden;
  if (opening) panelInvoker=document.activeElement;
  closeWorkspace(false);
  panelRequest++; panelView=view; syncPanelButtons();
  $('artifact-reading-actions').hidden = true;
  if (!view.startsWith('artifact:')) readerOrigin = null;
  const app=document.querySelector('.app');
  app.classList.toggle('transcript-open',view==='transcript');
  app.classList.toggle('artifact-open',view.startsWith('artifact:') || view==='transcript');
  if (!view.startsWith('artifact:')) app.classList.remove('artifact-expanded');
  $('panel-title').textContent=title;
  $('panel-content').innerHTML=`${description ? `<p class="panel-description">${escapeHTML(description)}</p>` : ''}${body}`;
  $('inspector').hidden=false; app.classList.add('panel-open'); $('sidebar').classList.remove('open'); $('mobile-nav').setAttribute('aria-expanded','false');
  syncReaderBackground();
  if (opening) $('panel-title').focus({preventScroll:true});
}
function dismissPanel(restoreFocus = true) {
  if (panelView === 'artifacts') return glide(() => closePanel(restoreFocus));
  if (panelView.startsWith('compose:')) return closeCardEditor();
  if (panelView.startsWith('artifact:')) return leaveArtifact(false, restoreFocus);
  closePanel(restoreFocus);
}
function closePanel(restoreFocus = false) {
  // 分栏打开和关闭都会让长消息重新折行，返回时让这张通话卡留在原来的高度。
  const callCard=panelView==='transcript' && $(document.querySelector('.call-reader')?.dataset.cardId);
  const cardTop=callCard && !narrowReader.matches ? callCard.getBoundingClientRect().top : null;
  clearReadingUI();
  $('artifact-reading-actions').hidden = true; readerOrigin = null;
  disposeActivity();
  setPanelReturn();
  $('inspector').hidden=true; $('panel-content').replaceChildren(); document.querySelector('.app').classList.remove('panel-open','artifact-open','artifact-expanded','transcript-open');
  panelRequest++; panelView=''; syncPanelButtons(); avatarRequest++; avatarLoading=false; syncReaderBackground();
  if (cardTop!=null) $('chat-body').scrollTop+=callCard.getBoundingClientRect().top-cardTop;
  if (restoreFocus && callCard) {
    callCard.querySelector(callCard.open?'.call-read':'summary').focus({preventScroll:true});
    return;
  }
  if(restoreFocus) (panelInvoker?.isConnected && panelInvoker.getClientRects().length ? panelInvoker : $('message-input')).focus();
}

function formError(form, error) { const el = form.querySelector('.form-error'); el.textContent = error.message; el.hidden = false; }
function pending(form, text) { const button = form.querySelector('button[type=submit]'); const label = button.textContent; button.textContent = text; button.disabled = true; return () => { button.textContent = label; button.disabled = false; }; }

function avatarEditor(m = {}, title = '选一个喜欢的样子') {
  avatarRequest++; avatarLoading = false;
  avatarData = m.avatar || ''; avatarIcon = m.avatar_icon || (m.id ? presetFor(m) : 'portrait-cat'); avatarColor = m.color || 'jade';
  return `<div class="avatar-editor"><label class="avatar-edit-preview" for="avatar-file" title="更换头像"><span id="avatar-preview">${avatar({avatar:avatarData,avatar_icon:avatarIcon,color:avatarColor})}</span><span class="avatar-camera">${icon('image')}</span></label><div class="avatar-edit-copy"><strong>${escapeHTML(title)}</strong><small>照片会在本机裁剪，保存后生效</small><label class="avatar-upload" for="avatar-file">${icon('upload')}更换头像</label></div><input class="sr-only" id="avatar-file" type="file" aria-label="上传头像图片" accept="image/png,image/jpeg"></div>
    <details class="avatar-options"><summary>默认头像与颜色 ${icon('chevron-down')}</summary><fieldset class="avatar-gallery"><legend class="sr-only">默认头像</legend><div class="avatar-grid">${avatarPresets.map(([id,label]) => `<button type="button" class="avatar-choice" data-action="avatar-preset" data-id="${id}" aria-label="${label}头像" aria-pressed="${!avatarData && id === avatarIcon}">${avatar({avatar_icon:id,color:avatarColor})}</button>`).join('')}</div></fieldset><div class="color-picker" role="group" aria-label="图标头像颜色">${colors.map(([color,label]) => `<label class="color-choice ${color}"><input type="radio" name="color" value="${color}" ${color === avatarColor ? 'checked' : ''} aria-label="${label}"><span></span></label>`).join('')}</div></details>`;
}
function renderAvatarPreview() {
  if ($('group-avatar-preview')) { $('group-avatar-preview').innerHTML = groupAvatar({avatar:avatarData,member_ids:groupSelection}); return; }
  if (!$('avatar-preview')) return;
  $('avatar-preview').innerHTML = avatar({avatar:avatarData,avatar_icon:avatarIcon,color:avatarColor});
  for (const choice of document.querySelectorAll('.avatar-choice')) {
    choice.setAttribute('aria-pressed',String(!avatarData && choice.dataset.id === avatarIcon));
    choice.innerHTML = avatar({avatar_icon:choice.dataset.id,color:avatarColor});
  }
}
function newMember() {
  showWorkspace('认识新朋友', '一个名字就可以开始，TA 会带着自己的特质来打招呼。', `<form id="member-form">${avatarEditor()}<label class="field"><span>名字</span><input name="name" maxlength="24" required placeholder="怎么称呼这位朋友？" autocomplete="off"></label><label class="field"><span>大致方向 · 可选</span><textarea name="direction" rows="2" placeholder="例如：喜欢简洁设计的设计师"></textarea><small class="field-hint">留空也可以。认识之后，随时能调整 TA 的特质。</small></label><div class="form-error" hidden role="alert"></div><button class="primary full-width" type="submit">开始聊天 ${icon('arrow-up')}</button></form>`, 'new-member');
  $('workspace-content').querySelector('input[name=name]').focus();
}
const domainExcerpt = text => String(text ?? '').replace(/\s+/g, ' ').trim();
// 可见章节只是视图。每篇领域始终留在隐藏行里，保存和恢复都读这些行。
function domainProfileStore({domain, profile} = {}) {
  return `<div data-domain-profile hidden><input name="domain" value="${escapeHTML(domain)}"><textarea name="domain_profile">${escapeHTML(profile)}</textarea></div>`;
}
function syncDomainEditor() {
  const form = $('profile-form');
  if (!form || domainEditorIndex == null) return;
  const row = form.querySelectorAll('[data-domain-profile]')[domainEditorIndex];
  const title = form.querySelector('[data-domain-draft="domain"]');
  const body = form.querySelector('[data-domain-draft="profile"]');
  if (!row || !title || !body) return;
  row.querySelector('[name=domain]').value = title.value;
  row.querySelector('[name=domain_profile]').value = body.value;
}
function collectDomainProfiles(form) {
  syncDomainEditor();
  for (const row of [...form.querySelectorAll('[data-domain-profile]')]) {
    if (!row.querySelector('[name=domain]').value.trim() && !row.querySelector('[name=domain_profile]').value.trim()) row.remove();
  }
  const domains = Array.from(form.querySelectorAll('[data-domain-profile]'), row => ({
    domain: row.querySelector('[name=domain]').value.trim(),
    profile: row.querySelector('[name=domain_profile]').value.trim(),
  }));
  const partial = domains.findIndex(item => !item.domain || !item.profile);
  if (partial >= 0) return {error: '领域名称和画像正文都需要填写', index: partial};
  const seen = new Set();
  for (let i = 0; i < domains.length; i++) {
    if (seen.has(domains[i].domain)) return {error: `领域名称重复：${domains[i].domain}`, index: i};
    seen.add(domains[i].domain);
  }
  return {domains};
}
function renderDomainEditor() {
  const form = $('profile-form');
  const view = form?.querySelector('[data-domain-view]');
  if (!view) return;
  const rows = [...form.querySelectorAll('[data-domain-profile]')];
  if (domainEditorIndex != null && !rows[domainEditorIndex]) { domainEditorIndex = null; domainEditorFresh = false; }
  if (domainEditorIndex == null) {
    const items = rows.map((row, index) => {
      const domain = row.querySelector('[name=domain]').value.trim();
      const profile = domainExcerpt(row.querySelector('[name=domain_profile]').value);
      return `<button class="domain-row" type="button" data-action="open-domain-profile" data-index="${index}"><span class="domain-row-copy"><strong>${escapeHTML(domain || '未命名领域')}</strong><span>${escapeHTML(profile || '还没有写下这篇')}</span></span>${icon('chevron-right')}</button>`;
    }).join('');
    view.innerHTML = `${friendHeading('领域画像','swatches')}<p class="domain-hint">聊到相关话题时，TA 可以查阅对应的画像。可以留空。</p>${items ? `<div class="domain-group">${items}</div>` : '<p class="domain-empty">还没有领域画像。</p>'}<button class="domain-add" type="button" data-action="add-domain-profile">${icon('plus')}添加领域</button>`;
    return;
  }
  const row = rows[domainEditorIndex];
  const domain = row.querySelector('[name=domain]').value;
  const profile = row.querySelector('[name=domain_profile]').value;
  const title = domain.trim();
  const name = form.elements.name.value.trim() || '这位朋友';
  view.innerHTML = `<button class="domain-back" type="button" data-action="domain-profiles-back">${icon('arrow-left')}全部领域</button><p class="domain-note">${escapeHTML(name)} 的自我介绍留在全部领域里。这里只改这一篇。</p><label class="field"><span>领域</span><input data-domain-draft="domain" value="${escapeHTML(domain)}" placeholder="例如：写作与评论" autocomplete="off"></label><label class="field"><span>这篇画像</span><textarea data-domain-draft="profile" rows="8" placeholder="具体的品味、判断和做法">${escapeHTML(profile)}</textarea><small class="field-hint">聊到这个领域时，TA 才会读到这段。</small></label><button class="domain-remove" type="button" data-action="remove-domain-profile">${title ? `移除「${escapeHTML(title)}」` : '移除这篇'}</button>`;
}
function editProfile(id) {
  const m = member(id); if (!m) return;
  const domains = m.domain_profiles || [];
  domainEditorIndex = null; domainEditorFresh = false;
  showWorkspace('编辑朋友', '', `<form id="profile-form" data-id="${m.id}">
    <section class="friend-edit-portrait">${avatarEditor(m,m.name+'的头像')}</section>
    <label class="field"><span>名字</span><input name="name" maxlength="24" required value="${escapeHTML(m.name)}" autocomplete="off"></label>
    ${voiceChoice(m)}
    <label class="field"><span class="friend-field-name">${friendGlyph('fingerprint')}自我介绍与特质</span><textarea name="profile" rows="8">${escapeHTML(m.profile)}</textarea><small class="field-hint">这就是 TA 交流和行动时使用的人物说明。性格、兴趣、判断和相处方式，都可以直接调整。</small></label>
    <div data-domain-profiles hidden>${domains.map(domainProfileStore).join('')}</div>
    <div data-domain-view></div>
    <div class="form-error" hidden role="alert"></div><div class="panel-footer"><button class="secondary" type="button" data-action="close-workspace">取消</button><button class="primary" type="submit">保存修改</button></div>
  </form>`, 'edit-profile');
  renderDomainEditor();
  // 只提交用户实际改过的字段，避免头像修改覆盖同时从聊天中学到的新偏好。
  profileBaseline = {voice:m.voice || '',name:m.name.trim(),profile:m.profile.trim(),domain_profiles:domains,profile_revision:m.profile_revision || 0,color:avatarColor,avatar:avatarData,avatar_icon:avatarIcon};
}

// 历史按需读取。恢复先放回同一个编辑器，用户仍可修改，保存仍基于当前版本。
async function restoreProfile(id, revision) {
  const changes = await api(`/api/members/${id}/profile-history`);
  const change = changes.find(item => item.revision === Number(revision));
  if (!change) return;
  editProfile(id);
  const form = $('profile-form');
  form.elements.profile.value = change.profile;
  form.querySelector('[data-domain-profiles]').innerHTML = (change.domain_profiles || []).map(domainProfileStore).join('');
  domainEditorIndex = null; domainEditorFresh = false;
  renderDomainEditor();
}
async function openDirect(id) {
  const c = await post('/api/conversations', {name:'',kind:'direct',member_ids:[id]});
  closePanel(); await refresh(); await openRoom(c.id); return c;
}
async function askPreference(id, button) {
  button.disabled = true;
  try {
    const c = await openDirect(id);
    const question = await post(`/api/members/${id}/question`, {conversation_id:c.id});
    if (selected !== c.id) return;
    await loadConversation(c.id,true);
    if (selected !== c.id) return;
    await jumpToMessage(question.id);
    if (selected === c.id) $('message-input').focus({preventScroll:true});
  } catch (error) { button.disabled = false; throw error; }
}

function newGroup() { startGroup(); }

function roomDetails(scroll = true) {
  if (!roomData) return;
  const c = roomData.conversation;
  if (c.kind === 'direct') { profile(c.member_ids[0]); return; }
  const signature=JSON.stringify([c,state.members,roomData.member_states]);
  if (!scroll && $('panel-content').dataset.roomSignature===signature) return;
  const top=$('panel-content').scrollTop;
  const people=c.member_ids.map(id=>`<button class="person-button" data-action="profile" data-id="${id}">${avatar(member(id))}<span class="person-copy"><span class="person-name">${escapeHTML(authorName(id))}</span><span class="person-note">${escapeHTML(memberIntroduction(member(id)))}</span></span>${icon('chevron-right')}</button>`).join('');
  const archived = Boolean(c.archived_at);
  const editButton = archived ? '' : `<button class="secondary full-width" data-action="edit-group">${icon('pencil')}编辑群资料与成员</button>`;
  const archiveZone = archived
    ? `<button type="button" class="primary full-width room-restore-btn" data-action="unarchive-group" data-id="${escapeHTML(c.id)}">${icon('archive')}恢复群聊</button>`
    : `<button type="button" class="room-archive-btn full-width" data-action="confirm-archive-group" data-id="${escapeHTML(c.id)}">${icon('archive')}归档群聊</button>`;
  showPanel('聊天详情', '', `<div class="room-details-head ${archived ? 'is-archived' : ''}">${groupAvatar(c)}<h3>${escapeHTML(c.name)}</h3><p>${c.member_ids.length+1} 位成员${archived ? ' · 已归档' : ''}</p></div>${editButton}<h3 class="section-label">群成员</h3><div class="person-button own-member">${avatar(state.profile)}<span class="person-copy"><span class="person-name">${escapeHTML(authorName('user'))}</span><span class="person-note">我</span></span></div>${people}<div class="panel-nav"><button data-action="boards">${icon('notebook')}白板${icon('chevron-right')}</button><button data-action="activity">${icon('history')}行动${icon('chevron-right')}</button><button data-action="status">${icon('user-round')}近况${icon('chevron-right')}</button><button data-action="artifacts">${icon('folder')}成果${icon('chevron-right')}</button></div><div class="room-archive-zone">${archiveZone}</div>`, 'room');
  $('panel-content').dataset.roomSignature=signature;
  renderMemberPresence();
  if (!scroll) $('panel-content').scrollTop=top;
}
document.addEventListener('click', async event => {
  const button = event.target.closest('[data-action]'); if (!button) return;
  const {action,id} = button.dataset;
  try {
    if (action === 'open-room') await openRoom(id);
    if (action === 'profile') profile(id, button);
    if (action === 'room-members') panelView === 'room' ? dismissPanel() : roomDetails();
    if (action === 'edit-profile') editProfile(id);
    if (action === 'add-domain-profile') {
      const form = button.form;
      syncDomainEditor();
      const domains = form.querySelector('[data-domain-profiles]');
      domains.insertAdjacentHTML('beforeend', domainProfileStore());
      domainEditorIndex = domains.querySelectorAll('[data-domain-profile]').length - 1;
      domainEditorFresh = true;
      renderDomainEditor();
      form.querySelector('[data-domain-draft="domain"]')?.focus();
    }
    if (action === 'open-domain-profile') {
      syncDomainEditor();
      domainEditorIndex = Number(button.dataset.index);
      domainEditorFresh = false;
      renderDomainEditor();
      button.form.querySelector('[data-domain-draft="domain"]')?.focus();
    }
    if (action === 'domain-profiles-back') {
      const form = button.form;
      syncDomainEditor();
      const row = form.querySelectorAll('[data-domain-profile]')[domainEditorIndex];
      if (row && domainEditorFresh && !row.querySelector('[name=domain]').value.trim() && !row.querySelector('[name=domain_profile]').value.trim()) row.remove();
      domainEditorIndex = null; domainEditorFresh = false;
      renderDomainEditor();
      form.querySelector('[data-action="add-domain-profile"]')?.focus();
    }
    if (action === 'remove-domain-profile') {
      const form = button.form;
      form.querySelectorAll('[data-domain-profile]')[domainEditorIndex]?.remove();
      domainEditorIndex = null; domainEditorFresh = false;
      renderDomainEditor();
      form.querySelector('[data-action="add-domain-profile"]')?.focus();
    }
    if (action === 'profile-history') await profileHistory(id);
    if (action === 'restore-profile') await restoreProfile(id, button.dataset.revision);
    if (action === 'close-panel') dismissPanel(true);
    if (action === 'activity') showActivity();
    if (action === 'status') showStatus();
    if (action === 'activity-notice') openReplyNotice();
    if (action === 'activity-record') await openActivityRecord(id, button.dataset.member, button);
    if (action === 'activity-back') backToActivity();
    if (action === 'copy-record') await copyTechnicalRecord(button);
    if (action === 'profile-history-back') fullProfile(panelView.slice('profile-history:'.length),historyOrigin);
    if (action === 'artifacts') showArtifacts();
    if (action === 'preference') await askPreference(id,button);
    if (action === 'avatar-preset') {
      avatarRequest++;
      if (avatarLoading) { avatarLoading = false; const save = button.closest('form')?.querySelector('button[type=submit]'); if (save) save.disabled = false; }
      avatarIcon = id; avatarData = ''; renderAvatarPreview();
    }
    if (action === 'reply') { replyTo = messages.find(m => m.id === id); renderReply(); $('message-input').focus(); }
    if (action === 'clear-reply') { replyTo = null; renderReply(); }
    if (action === 'jump-message') await jumpToMessage(id);
    if (action === 'voice-history') await openVoiceHistory(messages.find(m=>String(m.voice_call)===id));
    if (action === 'answer-question') {
      const question = messages.find(m => m.id === id);
      if (!question || question.question_status !== 'open' || sending) return;
      button.disabled = true;
      try { await sendMessage(question.question.options[Number(button.dataset.option)],id,false); }
      finally { if (button.isConnected) button.disabled = false; }
    }
    if (action === 'mention') {
      const input = $('message-input'), caret = input.selectionStart;
      const prefix = input.value.slice(0,caret).replace(/[@＠][^\s@＠]{0,24}$/, `@${authorName(id)} `);
      input.value = prefix + input.value.slice(caret); input.focus(); input.setSelectionRange(prefix.length,prefix.length); $('mention-options').hidden = true; sizeComposer();
    }
    if (action === 'direct') { button.disabled = true; await openDirect(id); }
    if (action === 'artifact') await openArtifact(id, Number(button.dataset.version || 0), button);
    if (action === 'continue-artifact') carryArtifactQuote();
    if (action === 'pick-artifact-quote') toggleArtifactPicking();
    if (action === 'clear-artifact-quote') { artifactQuoteDraft = null; renderReply(); sizeComposer(); rememberDraft(); }
    if (action === 'open-artifact-quote') {
      const quote = messages.find(m => m.id === id)?.artifact_quote;
      if (quote) await openArtifact(quote.artifact_id, quote.version, button, quote);
    }
    if (action === 'evidence') await showEvidence(id);

  } catch (error) { toast(error.message); button.disabled = false; }
});

document.addEventListener('input', event => {
  if (!event.target.matches('[data-domain-draft]')) return;
  syncDomainEditor();
  if (event.target.dataset.domainDraft !== 'domain') return;
  const remove = event.target.form.querySelector('[data-action="remove-domain-profile"]');
  if (!remove) return;
  const title = event.target.value.trim();
  remove.textContent = title ? `移除「${title}」` : '移除这篇';
});
document.addEventListener('submit', async event => {
  const form = event.target;
  if (!['member-form','profile-form'].includes(form.id)) return;
  event.preventDefault(); if (avatarLoading) return;
  const reset = pending(form, form.id === 'profile-form' ? '正在保存…' : '正在准备…');
  try {
    const data = new FormData(form);
    if (form.id === 'member-form') {
      const m = await post('/api/members', {name:data.get('name').trim(),direction:data.get('direction').trim(),color:avatarColor,avatar:avatarData,avatar_icon:avatarIcon});
      await openDirect(m.id); $('message-input').focus();
    } else if (form.id === 'profile-form') {
      const values = {voice:data.get('voice'),name:data.get('name').trim(),profile:data.get('profile').trim(),color:avatarColor,avatar:avatarData,avatar_icon:avatarIcon};
      const changes = Object.fromEntries(Object.entries(values).filter(([key,value]) => value !== profileBaseline?.[key]));
      const collected = collectDomainProfiles(form);
      if (collected.error) {
        domainEditorIndex = collected.index; domainEditorFresh = false;
        renderDomainEditor();
        formError(form, {message: collected.error});
        form.querySelector('[data-domain-draft="domain"]')?.focus();
        reset();
        return;
      }
      const domains = collected.domains;
      if (JSON.stringify(domains) !== JSON.stringify(profileBaseline.domain_profiles)) changes.domain_profiles = domains;
      if ('profile' in changes || 'domain_profiles' in changes) changes.profile_revision = profileBaseline.profile_revision;
      if (Object.keys(changes).length) await api(`/api/members/${form.dataset.id}`, {method:'PATCH',body:JSON.stringify(changes)});
      await refresh(); if (form.isConnected) { closeWorkspace(true); toast('修改已保存。'); }

    }
  } catch (error) { if (form.isConnected) { formError(form,error); reset(); } else toast(error.message); }
});

// 只发送裁剪后的缩略图，原始照片和 EXIF 信息保留在本机。
document.addEventListener('change', async event => {
  if (event.target.id === 'avatar-file') {
    const file = event.target.files[0], form = event.target.closest('form');
    // 清空文件值后，再次选择同一张照片也会触发 change。
    event.target.value = ''; if (!file) return;
    const request = ++avatarRequest, save = form.querySelector('button[type=submit]');
    avatarLoading = true; save.disabled = true; form.querySelector('.form-error').hidden=true;
    try {
      if (!['image/png','image/jpeg'].includes(file.type) || file.size > 10*1024*1024) throw new Error('请选择 10MB 以内的 PNG 或 JPEG 图片。');
      const cropped = await cropAvatar(file, request);
      if (cropped && request === avatarRequest && form.isConnected) { avatarData = cropped; renderAvatarPreview(); }
    } catch (error) { if (request === avatarRequest && form.isConnected) formError(form,error); }
    finally {
      if (request === avatarRequest) { avatarLoading = false; if (form.isConnected) save.disabled = false; }
    }
  }
  if (event.target.name === 'color') { avatarColor = event.target.value; renderAvatarPreview(); }
});
document.addEventListener('keydown', event => {
  if (event.key === 'Escape') {
    // 纸墙和放大的纸使用原生浮层，让 Escape 只关闭最上面的一层。
    if (document.querySelector('.wb-menu:popover-open,.wb-wall:popover-open,.wb-wall[open],.wb-zoom[open]')) return;
    if ($('voice-picker').open || $('voice-call').open || $('crop-dialog').open || $('chat-image-viewer').open) return;
    if (closeTransient(true)) { event.preventDefault(); return; }
    if (!$('mention-options').hidden) $('mention-options').hidden = true;
    else if (panelView === 'activity-detail') backToActivity();
    else if (!$('inspector').hidden) dismissPanel(true);
    else if (!$('workspace-page').hidden) closeWorkspace(true);
    else { $('sidebar').classList.remove('open'); $('mobile-nav').setAttribute('aria-expanded','false'); }
  }
});

// 发送回执、刷新和滚动之间都可能发生新的跳转。同群内换了阅读位置也要停止跟随，
// 但普通的实时数据刷新不代表用户主动离开。
function captureReadingPosition() {
  const room = selected, navigation = roomNavigation, request = readingRequest;
  return () => selected === room && navigation === roomNavigation && request === readingRequest;
}

async function sendMessage(body, quotedID = '', clearDraft = true) {
  const boards = clearDraft ? boardDraft : [];
  const files = clearDraft ? imageDraft : [], quote = clearDraft ? artifactQuoteDraft : null, reply = replyTo;
  // 只在提交当前草稿时将选中的技能还原为斜杠原文。快捷答复和互动卡片沿用自己的内容。
  const skills = clearDraft ? skillPicker.picks() : [];
  if (skills.length) {
    // 围栏必须留在行首，否则贴出的脚本里的 /名称 会被当成一次额外点名。
    const separator = /^[ \t]*(?:```|~~~)/.test(body) ? '\n' : ' ';
    body = skills.map(skill => '/' + skill.name).join(' ') + separator + body;
  }
  if (!selected || (!body.trim() && !files.length && !quote && !boards.length) || sending) return;
  if (clearDraft) skillPicker.close();
  const id = selected, original = $('message-input').value, stillHere = captureReadingPosition();
  const mentions = roomData.conversation.member_ids.filter(memberID => {
    const name = authorName(memberID).replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
    return new RegExp(`(^|\\s)[@＠]${name}(?=$|\\s|[，。！？：:,!?])`).test(body);
  });
  sending = true; sizeComposer();
  try {
    const path = `/api/conversations/${id}/messages`, data = {body:body.trim(),reply_to:quotedID,mentions};
    if (boards.length) data.whiteboards = boards.map(b => b.id);
    if (quote) data.artifact_quote = quote;
    if (files.length || quote?.snapshot) {
      const form = new FormData(); form.append('message',JSON.stringify(data));
      // 标注画面随引用一起发送，移除引用或发送失败时与草稿保持一致。
      if (quote?.snapshot) form.append('attachments',quote.snapshot.file);
      files.forEach(file => form.append('attachments',file));
      pendingSubmission = api(path,{method:'POST',body:form});
    } else pendingSubmission = post(path,data);
    // 退出只等 POST 的结果。回执到达后先同步清理对应草稿，后续刷新聊天可以独立完成。
    try { await pendingSubmission; } finally { pendingSubmission = null; }
    if (id === selected) {
      if (clearDraft && $('message-input').value === original && artifactQuoteDraft === quote && boardDraft === boards && replyTo === reply && imageDraft === files && skillPicker.picks() === skills) {
        $('message-input').value = ''; skillPicker.restore(); setImageDraft([]); drafts.delete(id);
        replyTo = null; artifactQuoteDraft = null; boardDraft = []; renderReply();
      }
      // 回执只清理刚发出的草稿。用户已跳走时，交给下方的常规同步更新数据。
      if (stillHere()) {
        $('mention-options').hidden = true;
        const applied = await loadConversation(id,!hasLater);
        if (applied && stillHere()) {
          $('chat-body').scrollTop = $('chat-body').scrollHeight;
          updateLatestButton();
        }
      }
    } else {
      const draft = drafts.get(id);
      if (clearDraft && draft?.body === original && draft.artifact === quote && draft.boards === boards && draft.reply === reply && draft.images === files && draft.skills === skills) drafts.delete(id);
    }
    scheduleRefresh();
  } finally { sending = false; sizeComposer(); if (stillHere() && !$('global-search').open) $('message-input').focus(); }
}
$('composer').addEventListener('submit', async event => {
  event.preventDefault();
  try { await sendMessage($('message-input').value,replyTo?.id || ''); } catch (error) { toast(error.message); }
});
$('message-input').addEventListener('keydown', event => {
  if (skillPicker.keydown(event)) return;
  // 输入法选词用的回车不发送消息；确认组词后再按回车才发送。
  if (event.key === 'Enter' && !event.shiftKey && !event.isComposing && event.keyCode !== 229) {
    event.preventDefault(); if (!$('send').disabled) $('composer').requestSubmit();
  }
});
$('message-input').addEventListener('input', () => { showMentions(); sizeComposer(); rememberDraft(); });
$('new-member').onclick = () => startChat();
$('welcome-action').onclick = () => state.members.length ? startGroup() : newMember();
$('show-artifacts').onclick = () => panelView.startsWith('artifact') ? glide(()=>closePanel(true)) : showArtifacts();
$('show-status').onclick = () => panelView === 'status' ? dismissPanel() : showStatus();
$('show-activity').onclick = () => panelView.startsWith('activity') ? dismissPanel() : showActivity();
$('room-details').onclick = () => panelView === 'room' ? dismissPanel() : roomDetails();
$('close-sidebar').onclick = () => { $('sidebar').classList.remove('open'); $('mobile-nav').setAttribute('aria-expanded','false'); };
$('chats-tab').onclick = () => { sideTab = 'chats'; renderSidebar(); };
$('people-tab').onclick = () => { sideTab = 'people'; renderSidebar(); };
const sidebarTabs = [$('chats-tab'),$('people-tab')];
for (const tab of sidebarTabs) tab.addEventListener('keydown', event => {
  if (event.key !== 'ArrowLeft' && event.key !== 'ArrowRight') return;
  event.preventDefault(); const next = sidebarTabs[1 - sidebarTabs.indexOf(tab)]; next.click(); next.focus();
});
$('mobile-nav').onclick = () => { if (panelView) closePanel(); const open = $('sidebar').classList.toggle('open'); $('mobile-nav').setAttribute('aria-expanded',String(open)); };
$('latest-messages').onclick = async () => {
  // 已经加载了最新一页时，直接滚到底部同样代表一次新的定位。
  if (hasLater) {
    try { await openRoom(selected); } catch (error) { toast(error.message); }
    return;
  }
  roomNavigation++;
  readingRequest++;
  $('chat-body').scrollTop = $('chat-body').scrollHeight;
  updateLatestButton();
};
$('chat-body').addEventListener('scroll',updateLatestButton,{passive:true});
// 按实际页边界分别向前、向后续读。若请求期间又定位到同一聊天的另一条
// 消息，旧页不得拼进新窗口，也不能再用原窗口的高度调整滚动位置。
async function extendHistory(forward) {
  const room = selected, navigation = roomNavigation, sequence = loadSequence;
  const edge = () => (forward ? messages.at(-1) : messages[0])?.seq;
  const cursor = edge(), button = $(forward ? 'later' : 'earlier');
  if (!cursor || button.hidden) return;
  button.disabled = true;
  try {
    const page = forward ? await api(`/api/conversations/${room}/messages?after=${cursor}`) : await fetchMessagePage(room, cursor);
    if (room !== selected || navigation !== roomNavigation || edge() !== cursor) return;
    const body = $('chat-body'), top = body.scrollTop, height = body.scrollHeight;
    if (forward) {
      messages.push(...page.messages);
      hasLater = !!page.has_later;
      button.hidden = !hasLater;
    } else {
      messages = [...page.messages, ...messages];
      hasEarlier = page.has_earlier;
      button.hidden = !hasEarlier;
    }
    renderMessages(false, {keepTop:true});
    if (!forward) body.scrollTop = top + body.scrollHeight - height;
    // 接到最新页后同步最新动态。翻页和实时事件并发时也要补齐刚载入的卡片状态。
    if ((forward && !hasLater) || (sequence !== loadSequence && page.messages.some(m => m.card))) scheduleRefresh();
  } catch (error) { toast(error.message); } finally { button.disabled = false; }
}
$('earlier').onclick = () => extendHistory(false);
$('later').onclick = () => extendHistory(true);
async function requestNotifications() {
  if (!('Notification' in window)) return toast('这个浏览器不支持系统通知，聊天中的新消息仍会保留。');
  const result = await Notification.requestPermission(); toast(result === 'granted' ? '已开启通知。值得及时提醒的新消息会通知你。' : '继续在聊天里查看新消息就好。');
};
document.addEventListener('visibilitychange', () => {
  if (!document.hidden) {
    if (waitingForMessageCheck) syncMessages(true);
    else scheduleRefresh();
  }
});
