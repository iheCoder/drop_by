'use strict';
const shell=document.querySelector('.app'), pane=$('panel-content'), topBar=$('inspector').querySelector('.panel-heading');
const closeReader=topBar.querySelector('[data-action="close-panel"]');
// 早期的客户端只记聊天已读。以本机首次启用的时间为起点，避免旧作品突然变成一堆未读。
// 每篇独立记录已打开的最高版本，阅读位置按版本存放，切回旧版不会消去新版提醒。
const readingKey=a=>a.id+'@'+a.version;
const readKey=id=>'dropby-artifact-read:'+id;
const placeKey=a=>'dropby-artifact-place:'+readingKey(a);
const startedKey='dropby-artifact-since';
const readingSince=Number(localStorage.getItem(startedKey))||Date.now();
localStorage.setItem(startedKey,String(readingSince));
const unseen=a=>Date.parse(a.created_at)>readingSince && a.version>Number(localStorage.getItem(readKey(a.id)));
function readingPlace(a){
  try{return JSON.parse(localStorage.getItem(placeKey(a)));}
  catch{return null}
}
window.addEventListener('storage',event=>{
  if(event.key?.startsWith('dropby-artifact-read:'))refreshBadges();
});
const displayTitle=s=>s.replace(/^《(.+)》$/,'$1');
const resumeLabel=a=>readingPlace(a)?.scrolled?'继续阅读':a.format==='html'?'打开作品':'展开阅读';
let activePage=null,move=null,readingRequest=0;
function refreshBadges(){
  if(!roomData)return;
  // 角标按篇数，作品入口跟随当前版本，消息中的原文引用仍按版次定位。
  const count=roomData.artifacts.filter(unseen).length;
  const label=count?'成果，'+count+' 篇未读':'成果';
  $('show-artifacts').dataset.tip=label;
  $('show-artifacts').setAttribute('aria-label',label);
  $('artifact-count').textContent=count||'';
  // 保存回执与会话更新可能先后到达。卡片追随作品，版次只用于下载、历史和未读。
  const latest=new Map(roomData.artifacts.map(a=>[a.id,a]));
  refreshInlineApps(latest);
  for(const el of document.querySelectorAll('.artifact-card')){
    const a=latest.get(el.dataset.id);
    if(!a)continue;
    if(el.closest('.message-artifacts')&&Number(el.dataset.version)<a.version)refreshArtifactCard(el,a);
    const unread=unseen(a);
    el.classList.toggle('unseen',unread);
    if(!unread)el.querySelector('.shelf-aside em')?.remove();
    const text=el.querySelector('.artifact-read');
    // 自动保存时新旧版回执可能交叉到达，保持“正在阅读”稳定。历史版不占用打开最新版的入口。
    const open=activePage?.id===a.id&&currentArtifactIndex===0;
    el.classList.toggle('current-page',!!open);
    const action=open?(isAppPage(a)?'正在使用':'正在阅读'):resumeLabel(a);
    if(text&&text.textContent!==action)text.innerHTML=action+(open?'':icon('chevron-right'));
    const title=el.querySelector('[data-shared-title]');
    if(title&&title.textContent!==displayTitle(a.title))title.textContent=displayTitle(a.title);
    const accessibleName=a.title+'，第 '+a.version+' 版，'+(unread?'未读，':'')+action;
    if(el.ariaLabel!==accessibleName)el.ariaLabel=accessibleName;
  }
}
// 每一栏只沿自己的边界伸缩。消失的一栏在对应的边缘留一个空的终点，
// 浏览器据此插值四个相邻矩形，途中不会出现两页盖在同一块地方的情况。
function columnStops() {
  const main=$('main'), rail=shell.querySelector('.app-rail');
  const left=main.inert?0:main.getBoundingClientRect().left-shell.getBoundingClientRect().left-shell.clientLeft;
  const stops=[];
  for(const [element,name,edge] of [
    [rail,'rail',0],[$('sidebar'),'rooms',left],[main,'conversation',0],[$('inspector'),'sheet',shell.clientWidth]
  ]){
    if(element.offsetWidth && getComputedStyle(element).visibility!=='hidden')continue;
    const stop=document.createElement('div');
    stop.className='column-stop';
    stop.style.left=edge+'px';
    stop.style.viewTransitionName=name;
    shell.append(stop);
    stops.push(stop);
  }
  return ()=>stops.forEach(el=>el.remove());
}
// 从成果列表打开时，聊天卡片没有作为点击来源记录，只在可见聊天中找同一版本。
function chatCard(origin){
  if(!origin?.list)return findOriginButton(origin,false);
  return [...$('messages').querySelectorAll('.artifact-card')].find(el=>
    el.dataset.id===origin.id&&Number(el.dataset.version)===origin.version);
}
function glide(change,{card,expand=false,instant=false}={}){
  if(move){
    move.skipTransition();
    shell.querySelectorAll('.column-stop').forEach(el=>el.remove());
    shell.querySelector('[data-turn-card]')?.removeAttribute('data-turn-card');
  }
  const chat=$('chat-body'),bottom=chat.scrollHeight-chat.clientHeight-chat.scrollTop<12;
  const anchor=[...$('messages').children].find(el=>el.getBoundingClientRect().bottom>chat.getBoundingClientRect().top);
  const y=anchor?.getBoundingClientRect().top;
  const update=()=>{
    change();
    if(bottom)chat.scrollTop=chat.scrollHeight;
    else if(anchor?.isConnected)chat.scrollTop+=anchor.getBoundingClientRect().top-y;
  };
  if(instant||!document.startViewTransition||matchMedia('(prefers-reduced-motion:reduce)').matches){update();return}

  // 从聊天进入分栏、在阅读区域内翻页、切换全屏，三者的移动距离不同。
  const root=document.documentElement;
  const layout=()=>!shell.matches('.artifact-open,.shelf')?'chat':
    narrowReader.matches||shell.matches('.artifact-expanded')?'wide':'split';
  const from=layout();
  // 一端是全屏时，聊天连同输入框整体进出，避免控件浮在正文上。
  root.toggleAttribute('data-dock-chat',from!=='wide'&&!expand&&!narrowReader.matches);
  root.dataset.turn='moving';
  // 仅追踪聊天中看得见的原卡片。列表里的行、已滚出屏幕的卡片不参与。
  card??=chatCard(readerOrigin);
  const markCard=()=>{
    if(!card?.matches('.message-artifacts .artifact-card')||!root.hasAttribute('data-dock-chat'))return;
    const box=card.getBoundingClientRect(),viewport=chat.getBoundingClientRect();
    card.toggleAttribute('data-turn-card',box.height>0&&box.top>=viewport.top&&box.bottom<=viewport.bottom);
    if(card.hasAttribute('data-turn-card'))return box.top-viewport.bottom;
  };
  const originalTop=markCard();
  const originalHeight=chat.scrollHeight,originalScroll=chat.scrollTop;
  let clearStops=columnStops();
  const handle=document.startViewTransition(()=>{
    clearStops();
    if(move!==handle)return;
    update();
    // 消息跟随卡片上边缘，使气泡不会撞上正在展开的卡片。
    const finalTop=markCard();
    const paired=originalTop!=null&&finalTop!=null;
    root.toggleAttribute('data-paired',paired);
    root.style.setProperty('--message-shift',(paired?finalTop-originalTop:0)+'px');
    const to=layout();
    root.toggleAttribute('data-reflow',from!==to||originalHeight!==chat.scrollHeight||originalScroll!==chat.scrollTop);
    root.dataset.turn=from===to?'page':from==='chat'?'open':to==='chat'?'close':'resize';
    clearStops=columnStops();
  });
  move=handle;
  handle.ready.catch(()=>{});
  handle.finished.finally(()=>{
    clearStops();
    if(move!==handle)return;
    move=null;
    card?.removeAttribute('data-turn-card');
    root.removeAttribute('data-dock-chat');
    root.removeAttribute('data-paired');
    root.removeAttribute('data-reflow');
    root.style.removeProperty('--message-shift');
    delete root.dataset.turn;
  });
}
function listMarkup(){
  return roomData.artifacts.map(a=>{
    const preview=artifactPreview(a),subtitle=preview?.excerpt;
    const kind=preview?.app?'互动应用':a.format==='html'?'网页作品':'文稿';
    const state=unseen(a)?(a.version>1?'已更新':'未读'):'';
    return `<button type="button" class="artifact-card shelf-row${a.format==='html'?' shelf-web':''}" data-action="artifact" data-id="${escapeHTML(a.id)}" data-version="${a.version}">
      ${coverImage(a,preview)}
      <span class="shelf-text"><strong data-shared-title>${escapeHTML(displayTitle(a.title))}</strong>
      ${preview?.summary?'<span class="artifact-summary" data-summary="'+escapeHTML(preview.summary)+'"></span>':''}
      ${subtitle?'<span class="shelf-excerpt">'+escapeHTML(subtitle)+'</span>':''}
      <small>${escapeHTML(authorName(a.member_id))} · ${dateLabel(a.created_at)} · ${kind} · 第 ${a.version} 版</small></span>
      <span class="shelf-aside">${state?'<em>'+state+'</em>':''}<span class="artifact-read"></span></span>
    </button>`;
  }).join('')||'<div class="empty-note">这里还没有聊天成果。</div>';
}
function paintShelf(offset=0){
  showPanel('成果','',listMarkup(),'artifacts');
  shell.classList.add('shelf');syncReaderBackground();
  closeReader.title='返回聊天';closeReader.setAttribute('aria-label','返回聊天');
  pane.dataset.artifactListSignature=JSON.stringify(roomData.artifacts.map(a=>[a.id,a.version,a.title]));
  pane.scrollTop=offset;refreshBadges();
  pane.querySelectorAll('.shelf-row').forEach(refreshAppSummary);
}
function showArtifacts(){
  if(!roomData)return;
  const origin=readerOrigin;
  glide(()=>{
    paintShelf(origin?.listTop||0);
    const focus=findOriginButton(origin,true)||$('panel-title');
    focus.focus({preventScroll:true});
  });
}
// 只有确实载入了指定版本才开始转场并记为已读。等待期间保留原界面，
// 切换会话、关闭面板或再次选择时，较早的响应不能把用户带回旧页面。
async function openArtifact(id,version,trigger,quote){
  const request=++readingRequest, panel=panelRequest, room=selected;
  if(activePage?.id===id&&activePage.version===version&&!quote){
    pane.focus({preventScroll:true});return;
  }
  const origin={
    room,id,version,quoted:!!quote,message:trigger.closest('.message')?.dataset.messageId,
    list:!!trigger.closest('.shelf-row'),listTop:pane.scrollTop,
    activity:trigger.closest('.saved-piece') ? activityReaderOrigin(trigger) : null
  };
  const current=()=>request===readingRequest&&panel===panelRequest&&room===selected;
  trigger.setAttribute('aria-busy','true');
  try{
    const versions=await readVersions(room,id);
    if(!current())return;
    // 聊天卡与书目进入最新版。历史引用和行动回执只打开当时的版本。
    const index=(quote||origin.activity)&&version?versions.findIndex(a=>a.version===version):0;
    if(!versions[index])throw new Error('这个版本暂时无法读取。');
    glide(()=>{
      if(!current())return;
      readerOrigin=origin;currentVersions=versions;
      // 搜索与选句一样固定版本。网页正文命中时直接进入可定位的阅读页。
      artifactMode=quote?.text || quote?.searchTargets?.length ? 'reading' : 'preview';
      renderArtifact(index,quote);
      $('panel-title').focus({preventScroll:true});
    },{card:origin?.list?chatCard(origin):trigger});
  }catch(error){
    if(current())toast(error.message);
  }finally{
    trigger.removeAttribute('aria-busy');
  }
}
function leaveArtifact(toDraft,restoreFocus=true){
  const origin=readerOrigin;
  glide(()=>{
    if(origin?.activity&&!toDraft&&origin.room===selected){
      restoreActivity(origin.activity);
      return;
    }
    const list=origin?.list&&!toDraft;
    if(list)paintShelf(origin.listTop);
    else closePanel();
    const target=findOriginButton(origin,list);
    if(restoreFocus||toDraft)(toDraft?$('message-input'):target||$('show-artifacts')).focus({preventScroll:true});
  // 行动详情和读者分处聊天两侧。直接恢复详情自己的入场动效，避免整列翻页时挡住下一次返回。
  },{card:chatCard(origin),instant:!!origin?.activity});
}
function clearReadingUI(){
  if(!activePage&&!shell.classList.contains('shelf'))return;
  clearTimeout(savedTimer);
  rememberReading();
  endReading();
  activePage=null;
  pane.removeAttribute('tabindex');
  refreshBadges();
  $('selection-tools').hidden=true;
  shell.classList.remove('shelf','has-scrolled');
  topBar.querySelectorAll('.reader-controls,.reader-progress').forEach(el=>el.remove());
  closeReader.removeAttribute('title');closeReader.setAttribute('aria-label','关闭详情');
}
function presentArticle(a){
  activePage=a;
  voiceUI.readingChanged();
  const html=a.format==='html', title=displayTitle(a.title);
  readerToolbar(a);
  const body=$('artifact-quote-text').querySelector('.markdown');
  // 隐藏重复标题但保留它在原稿里的字符数。新增的署名放在正文之外，历史选句的偏移仍然有效。
  const first=body.firstElementChild;
  if(first?.matches('h1,h2')&&displayTitle(first.textContent.trim())===title)first.hidden=true;
  if(!html||artifactMode==='reading')$('panel-title').textContent=title;
  const creator=currentVersions.at(-1).member_id;
  body.insertAdjacentHTML('beforebegin',`<header class="story-head"><h1 id="story-heading">${escapeHTML(title)}</h1><div>${avatar(creator==="user"?state.profile:member(creator),true)}${escapeHTML(authorName(creator))}<i></i>${dateLabel(a.created_at)}</div></header>`);
  pane.tabIndex=0;pane.scrollTop=0;
  const key=readKey(a.id);
  if(a.version>Number(localStorage.getItem(key)))localStorage.setItem(key,String(a.version));
  refreshBadges();
}
// 段落与视口的相对距离共同定位，避免窗口宽度变化后仍然按照旧像素数滚动。
function paragraphNodes(){return [...pane.querySelectorAll('#artifact-quote-text .story-head,#artifact-quote-text .markdown > :not([hidden])')]}
function rememberReading(){
  if(!activePage||!$('artifact-quote-text')?.offsetHeight||editSession?.editor)return;
  const top=pane.getBoundingClientRect().top;
  const nodes=paragraphNodes();
  const index=nodes.findIndex(el=>el.getBoundingClientRect().bottom>top+2);
  if(index<0)return;
  const rect=nodes[index].getBoundingClientRect();
  const scrolled=pane.scrollTop>2&&pane.scrollTop+pane.clientHeight<pane.scrollHeight-3;
  const place={index,offset:(rect.top-top)/Math.max(1,rect.height),scrolled};
  localStorage.setItem(placeKey(activePage),JSON.stringify(place));
}
function resumeReading(force=false){
  if(!activePage||!$('artifact-quote-text')?.offsetHeight||editSession?.editor)return;
  const p=readingPlace(activePage);
  if(!p||(!force&&!p.scrolled))return;
  const el=paragraphNodes()[p.index];
  if(!el)return;
  const r=el.getBoundingClientRect();
  pane.scrollTop+=r.top-pane.getBoundingClientRect().top-r.height*p.offset;
}
function updateProgress(){
  const bar=topBar.querySelector('.reader-progress');
  if(!bar)return;
  shell.classList.toggle('has-scrolled',pane.scrollTop>95);
  bar.style.transform='scaleX('+(pane.scrollTop/Math.max(1,pane.scrollHeight-pane.clientHeight))+')';
}
let savedTimer;
pane.addEventListener('scroll',()=>{
  $('selection-tools').hidden=true;
  if(!activePage)return;
  updateProgress();clearTimeout(savedTimer);
  savedTimer=setTimeout(rememberReading,140);
},{passive:true});
window.addEventListener('pagehide',rememberReading);
function setWide(wide){
  rememberReading();shell.classList.toggle('artifact-expanded',wide);
  const control=topBar.querySelector('.artifact-expand');
  control.innerHTML=readerIcon(wide?'arrows-in-simple':'arrows-out-simple');
  control.setAttribute('aria-pressed',String(wide));
  control.title=wide?'返回分栏':activePage.format==='html'?'全屏预览':'全屏阅读';
  control.setAttribute('aria-label',control.title);
  syncReaderBackground();resumeReading(true);updateProgress();
  $('selection-tools').hidden=true;
}
function toggleWide(){
  const wide=!shell.classList.contains('artifact-expanded');
  glide(()=>setWide(wide),{expand:wide});
}
function showSelection(range){
  const rect=range.getBoundingClientRect(), tools=$('selection-tools');
  if(pickingPassage&&getSelection().isCollapsed){tools.hidden=true;return}
  if(!rect.width)return;
  tools.hidden=false;
  tools.style.left=Math.max(8,Math.min(innerWidth-tools.offsetWidth-8,rect.x+(rect.width-tools.offsetWidth)/2))+'px';
  const top=$('voice-island').hidden ? 8 : $('voice-island').getBoundingClientRect().bottom+8;
  const above=rect.top-tools.offsetHeight-8;
  tools.style.top=Math.max(top,Math.min(innerHeight-tools.offsetHeight-8,above<top?rect.bottom+6:above))+'px';
}
$('take-quote').onclick=carryArtifactQuote;
$('copy-words').onclick=async()=>{
  if(!pickedPassage)return;
  try{await navigator.clipboard.writeText(pickedPassage.text);toast('已复制原文');$('selection-tools').hidden=true}
  catch{toast('请用系统复制快捷键复制选中的文字。')}
};
document.addEventListener('pointerdown',e=>{
  if(!e.target.closest('#selection-tools,#artifact-reading-actions')&&!$('selection-tools').hidden){
    $('selection-tools').hidden=true;
    if(!pickingPassage)clearPickedPassage();
  }
});
// 选句工具与聊天框都在阅读区域之外，保留选区直到点击操作。
$('selection-tools').addEventListener('mousedown',e=>e.preventDefault());
function quoteInPlace(){
  $('selection-tools').hidden=true;
  clearPickedPassage();window.getSelection().removeAllRanges();
  const focusDraft=()=>{
    const chat=$('chat-body'),nearBottom=chat.scrollHeight-chat.clientHeight-chat.scrollTop<20;
    renderReply();sizeComposer();rememberDraft();
    if(nearBottom) chat.scrollTop=chat.scrollHeight;
    $('message-input').focus({preventScroll:true});
  };
  if(narrowReader.matches){focusDraft();leaveArtifact(true);return}
  if(shell.classList.contains('artifact-expanded'))glide(()=>{setWide(false);focusDraft()});
  else focusDraft();
}

// 阅读器与内嵌网页共用快捷键。输入框、媒体和网页自己处理的按键保持原生行为。
function readerKey(e){
  if(!activePage||e.defaultPrevented||e.isComposing||e.keyCode===229||document.querySelector('dialog[open]'))return;
  const wide=shell.classList.contains('artifact-expanded');
  const inPage=e.currentTarget!==document;
  const target=e.target;
  const editing=editSession?.box;
  const input=target.isContentEditable||target.closest?.('input,textarea,select,video,audio,[role="slider"]');
  if(inPage&&input)return;
  if(!inPage&&!inspector.contains(target)&&target!==document.body)return;
  const take=()=>{e.preventDefault();e.stopImmediatePropagation()};
  if((e.metaKey||e.ctrlKey)&&e.key.toLowerCase()==='s'&&!e.altKey&&!e.shiftKey&&editing){
    take();flushEdits(editSession);return;
  }
  if(e.key==='Escape'){
    if($('edit-history')){take();$('edit-history').remove();syncArtifact();return}
    if(webMarks){take();webMarks.stop();return}
    if(editing||wide||!$('selection-tools').hidden){
      take();
      if(editing)editing.blur();
      clearPickedPassage();getSelection().removeAllRanges();
      if(wide)toggleWide();
      else pane.focus({preventScroll:true});
    }else if(inPage){take();dismissPanel(true)}
    return;
  }
  if(input||editing||$('edit-history')||e.metaKey||e.altKey||e.ctrlKey)return;
  if(inPage&&target.closest?.('button,a,[role="button"],[role="application"],[tabindex]'))return;
  if(e.shiftKey&&e.key!==' ')return;
  const frame=shell.classList.contains('web-preview')&&pane.querySelector('iframe');
  const scroller=frame?frame.contentDocument?.scrollingElement:pane;
  if(!scroller)return;
  const step=Math.max(1,scroller.clientHeight-48);
  const distances={ArrowDown:54,ArrowUp:-54,PageDown:step,PageUp:-step,' ':e.shiftKey?-step:step};
  if(!['Home','End'].includes(e.key)&&!Object.hasOwn(distances,e.key))return;
  take();
  const behavior=matchMedia('(prefers-reduced-motion: reduce)').matches?'instant':'smooth';
  if(e.key==='Home'||e.key==='End')scroller.scrollTo({top:e.key==='End'?scroller.scrollHeight:0,behavior:'instant'});
  else scroller.scrollBy({top:distances[e.key],behavior});
}
document.addEventListener('keydown',readerKey,true);
