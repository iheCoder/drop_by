'use strict';

// 每个状态由执行端给出种类和作用会话。个人探索在认识这位朋友的会话里可见，
// 读写某一段对话时，只在那段对话里替换他的探索标记。
const presenceKinds = {
  read:    {rank:1, decoration:'<i class="turning-page"></i>'},
  think:   {rank:2, decoration:'<i class="bulb-light"></i>'},
  tools:   {rank:3, decoration:'<i class="gear-mate"><img src="/motion-assets/tools.webp" alt=""></i>'},
  reply:   {rank:4, decoration:'<svg class="written-ink" viewBox="0 0 100 100"><path d="M9 84q8-8 11-4t10-1 13 0" pathLength="1"/></svg>'},
  explore: {rank:0, decoration:'<i class="orbit-frames"></i>'}
};
let presenceSnapshot = null;
let lastPresenceRoom = '';
let lastPresenceSignature = '';
const portraitMarkup = new WeakMap();

function setPortraitMarkup(host, html) {
  // 刷新消息和成员资料时保留同一颗头像 DOM，避免动效重启、键盘焦点丢失。
  if (portraitMarkup.get(host) === html) return;
  host.innerHTML = html;
  portraitMarkup.set(host, html);
}

function renderHeaderPeople(conversation) {
  const direct = conversation?.kind === 'direct';
  const ids = conversation?.member_ids || [];
  const roster = $('header-members');
  setPortraitMarkup($('header-avatar'), direct ? avatar(member(ids[0])) : '');
  const people = conversation?.kind === 'group' ? ids.map(id =>
    `<button type="button" data-action="profile" data-id="${escapeHTML(id)}" aria-label="查看 ${escapeHTML(authorName(id))}">${avatar(member(id),true)}</button>`).join('') : '';
  setPortraitMarkup(roster, people ? people + '<button type="button" class="roster-more" data-action="room-members" aria-controls="inspector" aria-expanded="false" hidden><span></span><i class="summary-signal" hidden></i></button>' : '');
  roster.style.setProperty('--portraits', ids.length);
  $('room-details').setAttribute('aria-controls', direct ? 'person-popover' : 'inspector');
  if (!conversation) $('presence-announcement').textContent = '';
}

function paintPortrait(host, action) {
  const kind = action?.kind || '';
  let portrait = host.querySelector('.motion-portrait');
  if (!portrait) {
    const avatar = host.querySelector('.avatar');
    if (!kind || !avatar) return;
    portrait = document.createElement('span');
    portrait.className = 'motion-portrait';
    avatar.replaceWith(portrait);
    portrait.append(avatar);
  }
  if ((portrait.dataset.mood || '') === kind) return;
  portrait.dataset.mood = kind;
  const previous = portrait.querySelector('.portrait-fx:not(.leaving)');
  if (previous) {
    previous.classList.add('leaving');
    setTimeout(() => previous.remove(), 220);
  }
  if (!kind) return;
  const layer = document.createElement('span');
  layer.className = 'portrait-fx';
  layer.setAttribute('aria-hidden','true');
  layer.innerHTML = `<i class="portrait-reflection"></i><span class="motion-object" data-object="${kind}"><i class="object-body"><img src="/motion-assets/${kind}.webp" alt="" draggable="false"></i>${presenceKinds[kind].decoration}</span>`;
  portrait.append(layer);
}

function visibleMemberActions(conversation) {
  const shown = new Map();
  for (const action of presenceSnapshot ?? state.activities ?? []) {
    if (!Object.hasOwn(presenceKinds, action.kind) || !conversation.member_ids.includes(action.member_id)) continue;
    if (action.conversation_id !== conversation.id && (action.conversation_id || action.kind !== 'explore')) continue;
    const current = shown.get(action.member_id);
    if (!current || presenceKinds[action.kind].rank > presenceKinds[current.kind].rank) shown.set(action.member_id, action);
  }
  return shown;
}

function presenceDescription(id, action) {
  return authorName(id) + (action ? '，' + action.label : '');
}

function renderMemberPresence() {
  const conversation = roomData?.conversation;
  if (!conversation || conversation.id !== selected) return;
  const shown = visibleMemberActions(conversation);
  const presenceSignature = [...shown.entries()].map(([id, a]) => `${id}:${a.kind}:${a.label}`).join('|');
  if (lastPresenceRoom === conversation.id && lastPresenceSignature !== presenceSignature && (panelView === 'activity' || panelView === 'activity-detail')) {
    scheduleActivityRefresh();
  }
  lastPresenceRoom = conversation.id;
  lastPresenceSignature = presenceSignature;
  // 和头像共用此会话可见的行动，不把其他聊天中的活动当成在线状态。
  if (panelView === 'status') updateStatusLabels(shown);
  $('show-status').classList.toggle('has-activity', shown.size > 0);
  if (conversation.kind === 'direct') {
    const id = conversation.member_ids[0], description = presenceDescription(id, shown.get(id));
    paintPortrait($('header-avatar'), shown.get(id));
    $('room-details').title = description;
    $('room-details').setAttribute('aria-label','查看 ' + description + ' 的资料');
  } else {
    const roster = $('header-members'), people = roster.querySelectorAll('[data-action="profile"]');
    const more = roster.querySelector('.roster-more');
    if (more) {
      const style = getComputedStyle(roster);
      const gap = parseFloat(style.columnGap) || 0;
      const size = parseFloat(style.getPropertyValue('--portrait-size'));
      const capacity = Math.max(1, Math.floor((roster.getBoundingClientRect().width + gap + .5) / (size + gap)));
      const visible = people.length <= capacity ? people.length : capacity - 1;
      const hiddenActions = [];
      people.forEach((button, index) => {
        const id = button.dataset.id, action = shown.get(id);
        button.hidden = index >= visible;
        button.dataset.status = action?.label || '';
        button.dataset.caption = presenceDescription(id, action);
        button.setAttribute('aria-label','查看 ' + button.dataset.caption);
        paintPortrait(button, button.hidden ? null : action);
        if (button.hidden && action) hiddenActions.push(button.dataset.caption);
      });
      more.hidden = visible === people.length;
      more.firstElementChild.textContent = '+' + (people.length - visible);
      more.lastElementChild.hidden = !hiddenActions.length;
      more.dataset.caption = [...hiddenActions, '查看全部群成员'].join('。');
      more.setAttribute('aria-label', `另有 ${people.length - visible} 位成员。${more.dataset.caption}`);
    }
    $('room-details').title = '查看聊天详情';
    $('room-details').setAttribute('aria-label','查看 ' + conversation.name + ' 的聊天详情');
  }

  // 名单、浮层和屏幕阅读器使用同一份状态；安静时保留原本的头像和名字。
  const status = conversation.member_ids.filter(id => shown.has(id)).map(id => presenceDescription(id, shown.get(id))).join('。');
  if ($('presence-announcement').textContent !== status) $('presence-announcement').textContent = status;
  if (panelView === 'room') {
    for (const row of $('panel-content').querySelectorAll('.person-button[data-action="profile"]')) {
      const id = row.dataset.id;
      paintPortrait(row, shown.get(id));
      row.setAttribute('aria-label', presenceDescription(id, shown.get(id)));
    }
  }
  updatePortraitTip();
  const pop = $('person-popover');
  if (pop.matches(':popover-open')) {
    const action = shown.get(personID);
    paintPortrait(pop.querySelector('.person-portrait'), action);
    pop.querySelector('.open-profile-state').textContent = action ? ' · ' + action.label : '';
  }
}
function receivePresence(snapshot) {
  presenceSnapshot = snapshot;
  renderMemberPresence();
}

// 鼠标命中区保持不动，只改变头像的视觉位置，避免光标扫过时反复丢失焦点。
const roster=$('header-members'),tip=$('portrait-tip');
let hovered=null;
function updatePortraitTip(){
  const el=hovered;
  if(!el?.isConnected||el.hidden){tip.hidden=true;return}
  const box=el.getBoundingClientRect();
  if(!box.width){tip.hidden=true;return}
  tip.replaceChildren();
  if(el.classList.contains('roster-more')){
    const hidden=[...roster.querySelectorAll('button[hidden][data-status]')].filter(row=>row.dataset.status);
    for(const row of hidden)tip.insertAdjacentHTML('beforeend','<div>'+avatar(member(row.dataset.id),true)+escapeHTML(row.dataset.caption)+'</div>');
    if(!hidden.length)tip.textContent='查看全部群成员';
  }else tip.textContent=(el.dataset.caption||'').replace('，',' · ');
  tip.hidden=false;
  tip.style.left=Math.max(6,Math.min(innerWidth-tip.offsetWidth-6,box.x+(box.width-tip.offsetWidth)/2))+'px';
  tip.style.top=(box.bottom+13)+'px';
}
function dock(el){
  hovered=el;
  const all=[...roster.querySelectorAll('button:not([hidden])')];
  all.forEach((button,i)=>{
    const distance=i-all.indexOf(el);
    button.classList.toggle('peaked',el===button);
    button.classList.toggle('near',!!el&&Math.abs(distance)===1);
    button.style.setProperty('--nudge',el&&distance?Math.sign(distance)*(Math.abs(distance)===1?8:10)+'px':'0px');
  });
  updatePortraitTip();
}
// 鼠标跨越两个头像之间的空隙时，焦点只按固定的原始圆心移动。
roster.addEventListener('pointermove',e=>{
  if(e.pointerType!=='mouse')return;
  const x=e.clientX-roster.getBoundingClientRect().left;
  const visible=[...roster.querySelectorAll('button:not([hidden])')];
  if(!visible.length)return;
  const step=parseFloat(getComputedStyle(roster).columnGap)+visible[0].offsetWidth;
  const chosen=visible[Math.min(visible.length-1,Math.max(0,Math.round((x-visible[0].offsetWidth/2)/step)))];
  if(hovered!==chosen)dock(chosen);
});
roster.addEventListener('pointerleave',()=>dock(null));
roster.addEventListener('focusin',e=>{if(e.target.matches(':focus-visible'))dock(e.target.closest('button'))});
roster.addEventListener('focusout',()=>dock(null));
roster.addEventListener('click',()=>dock(null));
