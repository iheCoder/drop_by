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
  // 列表每篇仅有最新版，历史消息则保留发布时的版次。角标按篇数，卡片按版次。
  const count=roomData.artifacts.filter(unseen).length;
  const label=count?'聊天成果，'+count+' 篇未读':'聊天成果';
  $('show-artifacts').title=label;
  $('show-artifacts').setAttribute('aria-label',label);
  $('artifact-count').textContent=count||'';
  const cards=new Map(roomData.artifacts.map(a=>[readingKey(a),a]));
  for(const message of messages){
    for(const a of message.artifacts||[])cards.set(readingKey(a),a);
  }
  for(const el of document.querySelectorAll('.artifact-card')){
    const a=cards.get(readingKey(el.dataset));
    if(!a)continue;
    const unread=unseen(a);
    el.classList.toggle('unseen',unread);
    if(!unread)el.querySelector('.shelf-aside em')?.remove();
    const text=el.querySelector('.artifact-read');
    const open=activePage&&readingKey(activePage)===readingKey(a);
    el.classList.toggle('current-page',!!open);
    const action=open?'正在阅读':resumeLabel(a);
    if(text&&text.textContent!==action)text.innerHTML=action+(open?'':icon('chevron-right'));
    const title=el.querySelector('[data-shared-title]');
    if(title&&title.textContent!==displayTitle(a.title))title.textContent=displayTitle(a.title);
    el.setAttribute('aria-label',a.title+'，第 '+a.version+' 版，'+(unread?'未读，':'')+action);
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
function glide(change,{card,expand=false}={}){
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
  if(!document.startViewTransition||matchMedia('(prefers-reduced-motion:reduce)').matches){update();return}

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
    const subtitle=artifactPreview(a)?.excerpt;
    const kind=a.format==='html'?'网页作品':'文稿';
    const state=unseen(a)?(a.version>1?'已更新':'未读'):'';
    return `<button type="button" class="artifact-card shelf-row" data-action="artifact" data-id="${escapeHTML(a.id)}" data-version="${a.version}">
      <span class="shelf-symbol">${icon(a.format==='html'?'external-link':'notebook')}</span>
      <span class="shelf-text"><strong data-shared-title>${escapeHTML(displayTitle(a.title))}</strong>
      ${subtitle?'<span class="shelf-excerpt">'+escapeHTML(subtitle)+'</span>':''}
      <small>${escapeHTML(authorName(a.member_id))} · ${dateLabel(a.created_at)} · ${kind} · 第 ${a.version} 版</small></span>
      <span class="shelf-aside">${state?'<em>'+state+'</em>':''}<span class="artifact-read"></span></span>
    </button>`;
  }).join('')||'<div class="empty-note">这里还没有聊天成果。</div>';
}
function paintShelf(offset=0){
  showPanel('一起留下的东西','',listMarkup(),'artifacts');
  shell.classList.add('shelf');syncReaderBackground();
  closeReader.title='返回聊天';closeReader.setAttribute('aria-label','返回聊天');
  pane.dataset.artifactListSignature=JSON.stringify(roomData.artifacts.map(a=>[a.id,a.version,a.title]));
  pane.scrollTop=offset;refreshBadges();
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
  const switching=trigger.id==='artifact-new-version';
  const origin=switching?readerOrigin:{
    room,id,version,quoted:!!quote,message:trigger.closest('.message')?.dataset.messageId,
    list:!!trigger.closest('.shelf-row'),listTop:pane.scrollTop
  };
  const current=()=>request===readingRequest&&panel===panelRequest&&room===selected;
  trigger.setAttribute('aria-busy','true');
  try{
    const versions=await (fetchingPreviews.get(id)||api('/api/artifacts/'+encodeURIComponent(id)).then(d=>d.versions));
    if(!current())return;
    const index=version?versions.findIndex(a=>a.version===version):0;
    if(!versions[index])throw new Error('这条消息分享的版本暂时无法读取。');
    glide(()=>{
      if(!current())return;
      readerOrigin=origin;currentVersions=versions;
      artifactMode=quote?.text?'reading':'preview';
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
    const list=origin?.list&&!toDraft;
    if(list)paintShelf(origin.listTop);
    else closePanel();
    const target=findOriginButton(origin,list);
    if(restoreFocus||toDraft)(toDraft?$('message-input'):target||$('show-artifacts')).focus({preventScroll:true});
  },{card:chatCard(origin)});
}
function clearReadingUI(){
  if(!activePage&&!shell.classList.contains('shelf'))return;
  clearTimeout(savedTimer);
  rememberReading();
  activePage=null;
  pane.removeAttribute('tabindex');
  refreshBadges();
  $('selection-tools').hidden=true;
  shell.classList.remove('shelf','has-scrolled');
  topBar.querySelectorAll('.reader-controls,.reader-progress').forEach(el=>el.remove());
  closeReader.removeAttribute('title');closeReader.setAttribute('aria-label','关闭详情');
}
function presentArticle(a,versions){
  activePage=a;
  const html=a.format==='html', title=displayTitle(a.title);
  const wide=shell.classList.contains('artifact-expanded');
  const expandLabel=wide?'返回分栏':html?'全屏预览':'全屏阅读';
  closeReader.title=readerOrigin?.list?'返回全部成果':'返回聊天';
  closeReader.setAttribute('aria-label',closeReader.title);
  const downloadURL='/api/artifacts/'+encodeURIComponent(a.id)+'/download?version='+a.version;
  topBar.insertAdjacentHTML('afterbegin',`<div class="reader-controls back-control"><button data-action="artifacts">${icon('arrow-left')}全部成果</button></div>`);
  closeReader.insertAdjacentHTML('beforebegin',`<div class="reader-controls">${versions}
    <a href="${downloadURL}" download aria-label="下载第 ${a.version} 版" title="下载第 ${a.version} 版">${icon('arrow-down')}</a>
    <button class="artifact-expand" data-action="expand-artifact" aria-label="${expandLabel}" title="${expandLabel}" aria-pressed="${wide}">${icon('expand')}</button></div>`);
  topBar.insertAdjacentHTML('beforeend','<div class="reader-progress"></div>');
  const body=$('artifact-quote-text').querySelector('.markdown');
  // 隐藏重复标题但保留它在原稿里的字符数。新增的署名放在正文之外，历史选句的偏移仍然有效。
  const first=body.firstElementChild;
  if(first?.matches('h1,h2')&&displayTitle(first.textContent.trim())===title)first.hidden=true;
  if(!html||artifactMode==='reading')$('panel-title').textContent=title;
  body.insertAdjacentHTML('beforebegin',`<header class="story-head"><h1 id="story-heading">${escapeHTML(title)}</h1><div>${avatar(member(a.member_id),true)}${escapeHTML(authorName(a.member_id))}<i></i>${dateLabel(a.created_at)}</div></header>`);
  pane.tabIndex=0;pane.scrollTop=0;
  const key=readKey(a.id);
  if(a.version>Number(localStorage.getItem(key)))localStorage.setItem(key,String(a.version));
  refreshBadges();
}
// 段落与视口的相对距离共同定位，避免窗口宽度变化后仍然按照旧像素数滚动。
function paragraphNodes(){return [...pane.querySelectorAll('#artifact-quote-text .story-head,#artifact-quote-text .markdown > :not([hidden])')]}
function rememberReading(){
  if(!activePage||!$('artifact-quote-text')?.offsetHeight)return;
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
  if(!activePage||!$('artifact-quote-text')?.offsetHeight)return;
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
  tools.style.top=Math.max(8,Math.min(innerHeight-tools.offsetHeight-8,rect.top<65?rect.bottom+6:rect.top-tools.offsetHeight-8))+'px';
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
  if(!e.target.closest('.version-menu'))topBar.querySelector('.version-menu')?.removeAttribute('open');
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
document.addEventListener('keydown',e=>{
  if(['PageDown','PageUp','Home','End'].includes(e.key)&&activePage&&topBar.contains(document.activeElement)&&!topBar.querySelector('details[open]')){
    e.preventDefault();
    if(e.key==='Home'||e.key==='End')pane.scrollTop=e.key==='Home'?0:pane.scrollHeight;
    else pane.scrollTop+=(e.key==='PageDown'?1:-1)*(pane.clientHeight-40);
  }
  if(e.key==='Escape'&&!$('selection-tools').hidden){e.stopImmediatePropagation();clearPickedPassage();getSelection().removeAllRanges()}
  else if(e.key==='Escape'&&shell.classList.contains('artifact-expanded')&&!topBar.querySelector('details[open]')){e.stopImmediatePropagation();toggleWide()}
},true);
