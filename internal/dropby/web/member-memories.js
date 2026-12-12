// 列表保留已加载的页与阅读位置。详情另外读取当前版本，不用目录摘要代替全文。
let memoryList, memoryOrigin, memoryObserver;
function disposeMemoryList() { memoryObserver?.disconnect(); }
const memberMemoryURL = id => '/api/members/' + encodeURIComponent(id) + '/memories';
function memoryDay(stamp) {
  return new Date(stamp).toLocaleDateString('zh-CN',{year:new Date(stamp).getFullYear()===new Date().getFullYear()?undefined:'numeric',month:'short',day:'numeric'});
}
function bindMemoryRows(el,id,fromList) {
  el.onclick = event => {
    const row=event.target.closest('[data-note]');
    if(row) {
      memoryOrigin={id,fromList,focus:row.dataset.note,top:$('panel-content').scrollTop,
        profile:fromList ? null : friendReadingPosition('[data-note="'+CSS.escape(row.dataset.note)+'"]')};
      openMemoryNote(id,row.dataset.note);
    }
  };
}
// 预览与长列表共用日期和正文的读法，便于从资料页继续往下翻。
function memoryRows(entries) {
  return entries.map(m => {
    const d = new Date(m.updated_at);
    const month = d.toLocaleDateString('zh-CN', {month:'short', year:d.getFullYear()===new Date().getFullYear()?undefined:'numeric'});
    return `<button type="button" class="memory-leaf" data-note="${escapeHTML(m.id)}">
      <time datetime="${escapeHTML(m.updated_at)}" aria-label="${escapeHTML(memoryDay(m.updated_at))}"><small>${escapeHTML(month)}</small><b>${d.getDate()}</b></time>
      <span class="memory-leaf-copy">${escapeHTML(m.body)}</span></button>`;
  }).join('');
}
async function loadMemoryPreview(id) {
  const host=$('panel-content').querySelector('[data-memory-preview]');
  if(!host)return;
  host.innerHTML=`<header>${friendHeading('记得的事','treasure-chest')}</header><div class="memory-leaves" role="status">正在读取…</div>`;
  try {
    const page=await api(memberMemoryURL(id)+'?limit=3');
    if(!host.isConnected)return;
    if(page.more)host.querySelector('header').insertAdjacentHTML('beforeend',`<button type="button" class="quiet" data-all>查看全部 ${icon('chevron-right')}</button>`);
    host.querySelector('.memory-leaves').innerHTML=memoryRows(page.entries)||'<p>还没有留下记忆。</p>';
    bindMemoryRows(host,id,false);
    host.querySelector('[data-all]')?.addEventListener('click',()=>{
      memoryList={id,q:'',entries:[],more:true,profile:friendReadingPosition('[data-all]')};
      openMemoryList();
    });
  } catch(e) { host.textContent=e.message; }
}
function memoryPanel(title,body,id,back) {
  showPanel(title,'',body,'remembrances:'+id);
  setPanelReturn('memory-back',back);
  $('panel-content').scrollTop=0;
}
function backToMemberMemories() {
  if($('panel-content').querySelector('[data-memory-library]')) { fullProfile(memoryList.id,memoryList.profile); return; }
  const origin=memoryOrigin;
  if(origin.fromList)openMemoryList(origin); else fullProfile(origin.id,origin.profile);
}
function openMemoryList(origin) {
  const list=memoryList;
  memoryPanel('记得的事',`<section data-memory-library><p class="recollection-person">${avatar(member(list.id),true)}<strong>${escapeHTML(member(list.id).name)}</strong></p><label class="recollection-search">${icon('search')}<input type="search" aria-label="搜索记忆" placeholder="搜索记忆" value="${escapeHTML(list.q)}"></label><div data-entries>${memoryRows(list.entries)}</div><p data-edge role="status"></p></section>`,list.id,'返回朋友资料');
  const host=$('panel-content').querySelector('[data-memory-library]'), rows=host.querySelector('[data-entries]'), edge=host.querySelector('[data-edge]');
  bindMemoryRows(rows,list.id,true);
  let version=0,busy=false,timer;
  // 查询改变后立即丢弃旧游标；晚到的响应不能覆盖新查询或已离开的页面。
  async function more() {
    if(!host.isConnected||busy||!list.more)return;
    busy=true; const current=version;
    edge.textContent='正在读取…';
    const params=new URLSearchParams({q:list.q});
    const last=list.entries.at(-1);
    if(last){params.set('before',last.updated_at);params.set('before_id',last.id);}
    try {
      const page=await api(memberMemoryURL(list.id)+'?'+params);
      if(!host.isConnected||current!==version)return;
      list.entries.push(...page.entries); list.more=page.more;
      rows.insertAdjacentHTML('beforeend',memoryRows(page.entries));
      edge.textContent=list.entries.length?'':'没有找到记忆。';
      if(list.more){memoryObserver.unobserve(edge);memoryObserver.observe(edge);}
    } catch(e) {
      if(host.isConnected&&current===version){edge.textContent=e.message+' ';const retry=document.createElement('button');retry.className='quiet';retry.textContent='重试';retry.onclick=more;edge.append(retry);}
    } finally {if(current===version)busy=false;}
  }
  memoryObserver=new IntersectionObserver(([entry])=>{if(entry.isIntersecting)more();},{root:$('panel-content'),rootMargin:'100px'});
  memoryObserver.observe(edge);
  host.querySelector('input').oninput=e=>{
    clearTimeout(timer);version++;busy=true;list.q=e.target.value;list.entries=[];list.more=true;rows.replaceChildren();edge.textContent='正在查找…';
    timer=setTimeout(()=>{busy=false;more();},160);
  };
  if(origin){$('panel-content').scrollTop=origin.top;rows.querySelector('[data-note="'+CSS.escape(origin.focus)+'"]')?.focus({preventScroll:true});}
}
async function openMemoryNote(id,note) {
  memoryPanel('记忆详情','<article data-memory-note role="status">正在读取…</article>',id,memoryOrigin.fromList?'返回记忆列表':'返回朋友资料');
  const host=$('panel-content').querySelector('[data-memory-note]');
  try {
    const {memory,sources}=await api(memberMemoryURL(id)+'/'+encodeURIComponent(note));
    if(!host.isConnected)return;
    host.innerHTML=`<header class="recollection-person">${avatar(member(id),true)}<strong>${escapeHTML(member(id).name)}</strong><time datetime="${escapeHTML(memory.updated_at)}">${escapeHTML(memoryDay(memory.updated_at))} 更新</time></header><p class="recollection-body">${escapeHTML(memory.body)}</p>${friendHeading('记忆来源','quotes')}${sources.map(s=>{
      if(s.kind==='unavailable')return '<p>这段依据已无法读取。</p>';
      const chat=state.conversations.find(c=>c.id===s.conversation_id);
      const message=s.kind==='message',type=message?(chat?.name||'聊天'):(s.kind==='work'?'个人行动':'工具记录');
      return `<section class="recollection-source"><small>${escapeHTML(type)} · ${escapeHTML(authorName(s.author_id))} · ${escapeHTML(memoryDay(s.created_at))}</small><blockquote>${escapeHTML(s.body || (message?'这条消息没有文字正文。':'没有文字记录。'))}</blockquote>${message?`<button class="quiet" data-room="${escapeHTML(s.conversation_id)}" data-source="${escapeHTML(s.id)}">在聊天中查看 ${icon('chevron-right')}</button>`:''}</section>`;
    }).join('')}`;
    host.onclick = async e => {
      const b = e.target.closest('[data-source]');
      if (!b) return;
      try {
        closePanel();
        // 这次切群若已被新跳转取代，不能再去新会话中查找旧消息。
        if (selected !== b.dataset.room && !await openRoom(b.dataset.room)) return;
        await jumpToMessage(b.dataset.source);
      } catch (err) { toast(err.message); }
    };
  } catch(e){host.textContent=e.message;}
}
