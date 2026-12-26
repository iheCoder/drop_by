'use strict';

function callClock(ms) {
  const s = Math.max(0,Math.floor(ms/1000)), pad = n => String(n).padStart(2,'0');
  return (s >= 3600 ? Math.floor(s/3600)+':' : '') + pad(Math.floor(s/60)%60)+':'+pad(s%60);
}

function voiceLineMarkup(line, index, prior) {
  const mine = line.author_id === 'user', next = prior?.author_id === line.author_id;
  const name = mine ? '你' : authorName(line.author_id);
  const attrs = index == null ? '' : `id="message-${escapeHTML(line.id)}" data-turn="${index}"`;
  return `<article class="call-turn${mine?' mine':''}${next?' again':''}" ${attrs} data-line="${escapeHTML(line.id)}">
    ${next?'':avatar(mine ? state.profile : member(line.author_id))}
    <div><header><strong>${escapeHTML(name)}</strong><time>${callClock(line.start_ms)}</time></header>
      <div class="call-words">${escapeHTML(line.body)}</div></div></article>`;
}

// 预览固定为开头两段。历史翻页和实时刷新只需要一张卡，原句 ID 留给独立阅读器。
function voiceRecordCard(m, expanded) {
  const t = m.voice_time, id = 'call-' + m.voice_call;
  const start = Date.parse(t.started);
  const range = timeLabel(start) + (t.duration_ms ? ' – ' + timeLabel(start+t.duration_ms) : '');
  return `<details id="${id}" class="call-record" ${expanded.has(id)?'open':''}>
    <summary><span class="call-symbol">${icon('phone')}</span>
      <span class="call-title">语音通话<small>${range}</small></span>
      <span class="call-fold">${t.live?'通话中':t.duration_ms?callClock(t.duration_ms):'通话结束'}${icon('chevron-down')}</span></summary>
    <div class="call-turns">${t.preview.map((line,i)=>voiceLineMarkup(line,null,t.preview[i-1])).join('')}</div>
    <button type="button" class="call-read" data-action="voice-history" data-id="${m.voice_call}">查看完整转写 <span>共 ${t.count} 段</span>${icon('chevron-right')}</button>
  </details>`;
}

// 用户正好在最下面展开时，把预览和入口一起带进视野。刷新重绘不改变阅读位置。
$('messages').addEventListener('click',e=>{
  const card=e.target.closest('.call-record > summary')?.parentElement;
  if (!card || card.open) return;
  requestAnimationFrame(()=>{
    if (card.open && card.getBoundingClientRect().bottom>$('chat-body').getBoundingClientRect().bottom)
      card.scrollIntoView({block:'nearest',behavior:'instant'});
  });
});

// 只取完整的时间、说话人和发言序号索引。正文按位置加载，快进、搜词与滚动不会互相抢回焦点。
async function openVoiceHistory(m, target = '') {
  if (!m) return;
  const meta = m.voice_time, room = m.conversation_id;
  const path = `/api/conversations/${room}/voice/${m.voice_call}`;
  const title = '和'+authorName(roomData.conversation.member_ids[0])+'的通话';
  const card = $('call-'+m.voice_call);
  const top = card?.getBoundingClientRect().top;
  showPanel(title,'',`<div class="call-reader" data-card-id="call-${m.voice_call}">
    <div class="call-head"><button class="icon-button" data-action="close-panel" aria-label="返回聊天">${icon('arrow-left')}</button>
      <div><h2>${escapeHTML(title)}</h2><small>${dateLabel(meta.started)}　${timeLabel(meta.started)} · ${meta.count} 段对话</small></div>
      <button class="icon-button" id="call-find" aria-label="搜索转写" aria-expanded="false" aria-controls="call-search">${icon('search')}</button>
    </div>
    <div id="call-search" hidden><input type="search" id="call-query" aria-label="搜索通话内容" placeholder="输入即搜，回车下一处" enterkeyhint="search" autocomplete="off" aria-describedby="call-hits">
      <output id="call-hits" aria-live="polite" aria-atomic="true"></output>
      <button class="icon-button" id="call-prev" aria-label="上一个结果" title="上一处（Shift + 回车）">${icon('arrow-up')}</button>
      <button class="icon-button" id="call-next" aria-label="下一个结果" title="下一处（回车）">${icon('arrow-down')}</button></div>
    <div class="call-track"><time id="call-now">00:00</time><div class="track-rail"><canvas aria-hidden="true"></canvas>
      <input id="call-seek" type="range" min="0" aria-label="按时间定位发言"></div><time id="call-duration"></time></div>
    <div class="call-scroll" tabindex="0" aria-label="通话原始转写"><div class="call-pages"></div><footer hidden></footer></div>
  </div>`,'transcript');
  if (card && !narrowReader.matches) $('chat-body').scrollTop += card.getBoundingClientRect().top - top;
  document.querySelector('.call-head button').focus({preventScroll:true});
  const scroller = document.querySelector('.call-scroll'), pages = scroller.firstElementChild, footer = scroller.lastElementChild;
  const query=$('call-query'), count=$('call-hits'), seek=$('call-seek'), clock=$('call-now');
  const current = () => scroller.isConnected && selected===room;
  const initial=await api(path+'?index&message='+encodeURIComponent(target));
  if (!current() || !initial.timeline?.length) return;
  let times, duration, through, live, focusedSeq;
  const snapshot=()=> `&through=${through}`;
  let first, end, locatedAt, load=0, busy=false, search=0, hits=[], hit=0, term='', dragging=false;
  const row = i=>pages.querySelector(`[data-turn="${i}"]`);
  function insert(page,mode) {
    const html=page.turns.map((t,i)=>{
      const at=page.offset+i;
      const prior=at && {author_id:times[at-1][2]?'user':roomData.conversation.member_ids[0]};
      return voiceLineMarkup(t,at,prior);
    }).join('');
    if (mode==='up') {
      // 入场动效有缩放，滚动量和 offsetTop 都按布局像素计算。
      const anchor=pages.firstElementChild, y=anchor.offsetTop;
      pages.insertAdjacentHTML('afterbegin',html);
      first=page.offset;
      scroller.scrollTop+=anchor.offsetTop-y;
    } else {
      if (mode==='down') pages.insertAdjacentHTML('beforeend',html);
      else { pages.innerHTML=html;first=page.offset;scroller.scrollTop=0; }
      end=page.offset+page.turns.length;
    }
    footer.hidden=end<times.length;
    // 当前定位可以暂时在已加载的正文之外，翻回那一页再恢复描边。
    if (focusedSeq!=null) {
      const offset=page.turns.findIndex((_,i)=>times[page.offset+i][3]===focusedSeq);
      if (offset>=0) row(page.offset+offset)?.classList.add('found');
    }
    markHits();
  }
  function position(ms) {
    seek.value=ms;
    clock.textContent=callClock(ms);
    seek.setAttribute('aria-valuetext',clock.textContent);
    seek.parentElement.style.setProperty('--pos',(100*ms/duration)+'%');
  }
  // 搜索按发言定位。两人接着说了同一个词时，两句都标出来，当前一句另外描边。
  function markHits() {
    if (!term || !hits.length) return;
    const needle=term.toLowerCase(), matches=new Set(hits);
    for (const el of pages.children) {
      if (!matches.has(Number(el.dataset.turn))) continue;
      const words=el.querySelector('.call-words');
      if (words.querySelector('mark')) continue;
      const content=words.textContent, lower=content.toLowerCase(), parts=[];
      let start=0;
      for (let at=lower.indexOf(needle);at>=0;at=lower.indexOf(needle,start)) {
        const mark=document.createElement('mark');
        mark.textContent=content.slice(at,at+term.length);
        parts.push(content.slice(start,at),mark);
        start=at+term.length;
      }
      words.replaceChildren(...parts,content.slice(start));
    }
  }
  function focusLine(i) {
    const el=row(i);
    if (!el) return;
    pages.querySelector('.found')?.classList.remove('found');
    focusedSeq=times[i][3];
    el.classList.add('found');
    const anchor=el.querySelector('mark')||el;
    scroller.scrollTop=anchor.offsetTop-
      Math.max(8,(scroller.clientHeight-anchor.offsetHeight)/2);
    // 居中定位也会触发 scroll，直到用户自己滚动前，保持命中原句的时间。
    locatedAt=scroller.scrollTop;
    position(times[i][0]);
  }
  async function go(i) {
    const token=++load;
    busy=true;
    try {
      if (!row(i)) {
        const page=await api(path+'?offset='+Math.max(0,i-12)+snapshot());
        if (!current() || token!==load) return;
        insert(page,'replace');
      }
      focusLine(i);
    } catch(e) { if(current())toast(e.message); }
    finally { if(token===load){busy=false;flushUpdate();} }
  }
  async function more(up) {
    busy=true;
    const token=++load;
    try {
      const page=await api(path+'?offset='+(up?Math.max(0,first-48):end)+snapshot());
      if(!current() || token!==load)return;
      if(up)page.turns=page.turns.slice(0,first-page.offset);
      insert(page,up?'up':'down');
    } catch(e) { if(current())toast(e.message); }
    finally { if(token===load){busy=false;flushUpdate();} }
  }
  scroller.onscroll=()=>{
    if (busy || dragging || locatedAt===scroller.scrollTop) return;
    locatedAt=undefined;
    // 全局搜索会把命中词放在阅读区正中，时间条也以这里的发言为准。
    const bounds=scroller.getBoundingClientRect(), left=scroller.scrollHeight-scroller.clientHeight-scroller.scrollTop;
    const line=document.elementFromPoint(bounds.left+bounds.width/2,bounds.top+bounds.height/2)?.closest('.call-turn');
    if (!first && scroller.scrollTop<=0) position(0);
    else if (left<=1 && end===times.length) position(duration);
    else if (line && pages.contains(line)) position(times[Number(line.dataset.turn)][0]);
    if (scroller.scrollTop<180 && first>0) void more(true);
    else if (left<200 && end<times.length) void more(false);
  };
  // 两种颜色对应头像与气泡，进度只用于定位原话，不模拟音频回放。
  const canvas=seek.previousElementSibling, pen=canvas.getContext('2d');
  function setIndex(page) {
    times=page.timeline;
    through=page.last_seq;
    live=page.live;
    duration=times.reduce((d,t)=>Math.max(d,t[1]),page.duration_ms||1);
    seek.max=duration;
    $('call-duration').textContent=callClock(duration);
    document.querySelector('.call-head small').textContent=`${dateLabel(meta.started)}　${timeLabel(meta.started)} · ${times.length} 段对话`;
    footer.innerHTML=`<div>${live?'通话中':page.duration_ms?'通话结束　'+timeLabel(Date.parse(meta.started)+page.duration_ms):'通话结束'}</div>`+
      (page.replies||[]).map(body=>`<details><summary>查看后台答复原文</summary><p>${escapeHTML(body)}</p></details>`).join('');
    canvas.width=1800;canvas.height=12;
    for (const [start,stop,mine] of times){
      pen.fillStyle=mine?'#65b7a7':'#ad95d2';
      pen.beginPath();pen.roundRect(1800*start/duration,0,Math.max(4,1800*(stop-start)/duration),12,5);pen.fill();
    }
  }
  // 视口和当前命中是两件事。按视口里的原话取一页，按稳定序号找回命中，
  // 搜完往前翻几页读上下文时，新到一句话也不会把人拉回搜索结果。
  async function refreshIndex(token, keepSearch=false) {
    const visible=()=>[...pages.children].find(el=>el.getBoundingClientRect().bottom>scroller.getBoundingClientRect().top);
    const anchor=(locatedAt===scroller.scrollTop && pages.querySelector('.found')) || visible() || pages.lastElementChild;
    if (!anchor) return;
    const id=anchor.dataset.line, at=load;
    const page=await api(path+'?index&message='+encodeURIComponent(id));
    if (!current() || token!==search || !page.timeline?.length || (through===page.last_seq && page.live)) return;
    const result=keepSearch && term ? await api(path+'?q='+encodeURIComponent(term)+'&through='+page.last_seq) : null;
    if (!current() || token!==search) return;
    // 等网络时又开始拖动、跳转或翻页，等用户停下后按新的落点更新。
    if (dragging || at!==load || !pages.contains(anchor)) {
      pending=true;
      return;
    }
    const selected=times[hits[hit]]?.[3], y=anchor.offsetTop-scroller.scrollTop;
    const pinned=locatedAt===scroller.scrollTop;
    setIndex(page);
    if (result) {
      hits=result;
      hit=Math.max(0,hits.findIndex(i=>times[i][3]===selected));
      showHits();
    }
    insert(page,'replace');
    const i=page.turns.findIndex(t=>t.id===id);
    if (i>=0) scroller.scrollTop=row(first+i).offsetTop-y;
    locatedAt=pinned ? scroller.scrollTop : undefined;
    position(times[first+Math.max(i,0)][0]);
  }

  // 更新事件只是提示。即使最后一条恰好在输入、翻页或搜索途中到达，
  // 操作结束时也会对照卡片补一次，不需要定时轮询。
  let pending=false, updating=false, composing=false, searching=false;
  async function flushUpdate() {
    if (!pending || !current() || !live || updating || composing || searching || dragging || busy) return;
    pending=false;
    const latest=messages.find(item=>item.voice_call===m.voice_call)?.voice_time;
    if (!latest || (latest.live && latest.last_seq<=through)) return;
    updating=true;
    const token=search;
    try {
      await refreshIndex(token,true);
    } catch(e) {
      if (current() && token===search) toast('通话记录更新失败，'+e.message);
    } finally {
      updating=false;
      if (token!==search) pending=true;
      void flushUpdate();
    }
  }
  function changed() {
    pending=true;
    void flushUpdate();
  }
  seek.oninput=()=>{dragging=true;position(+seek.value)};
  seek.onchange=()=>{
    dragging=false;
    const ms=+seek.value;
    let best=0, gap=Infinity;
    times.forEach(([start,stop],i)=>{
      const d=Math.max(0,start-ms,ms-stop);
      if(d<gap){best=i;gap=d;}
    });
    void go(best);
  };
  seek.onpointercancel=()=>{dragging=false;void flushUpdate()};
  function navigate(step) {
    if (!hits.length) return;
    hit=(hit+step+hits.length)%hits.length;
    showHits();
    void go(hits[hit]);
  }
  function showHits() {
    $('call-prev').disabled=$('call-next').disabled=hits.length<2;
    count.textContent=hits.length ? `${hit+1} / ${hits.length}` : '无结果';
  }
  function reset() {
    search++;load++;busy=false;searching=false;focusedSeq=undefined;hits=[];hit=0;term='';count.textContent='';
    $('call-prev').disabled=$('call-next').disabled=true;
    pages.querySelector('.found')?.classList.remove('found');
    for (const mark of pages.querySelectorAll('mark')) mark.replaceWith(mark.textContent);
  }
  async function findText(retry=false) {
    const value=query.value.trim();
    if (value===term && (!retry || searching)) return;
    reset();
    term=value;
    if (!term) return flushUpdate();
    const token=search;
    searching=true;
    count.textContent='搜索中…';
    try {
      if (live) await refreshIndex(token);
      if (!current() || search!==token || !term) return;
      const result=await api(path+'?q='+encodeURIComponent(term)+snapshot());
      if (!current() || search!==token) return;
      hits=result;
      showHits();
      if (hits.length) {
        markHits();
        await go(hits[hit]);
      }
    } catch(e) {
      if (current() && search===token) count.textContent='搜索失败';
    } finally {
      if (search===token) { searching=false;void flushUpdate(); }
    }
  }
  // 中文输入法的最后一个 input 也可能在选词中。用事件监听器接住选词完成，
  // 即使浏览器随后还派发一次 input，同一段文字也只发一次请求。
  query.addEventListener('compositionstart',()=>{composing=true;reset()});
  query.addEventListener('compositionend',()=>{
    composing=false;
    void findText();
    void flushUpdate();
  });
  query.oninput=e=>{if (!composing && !e.isComposing) void findText()};
  $('call-find').onclick=()=>{
    const bar=$('call-search');
    bar.hidden=!bar.hidden;
    $('call-find').setAttribute('aria-expanded',String(!bar.hidden));
    if(bar.hidden){query.value='';composing=false;reset();void flushUpdate()}else query.focus();
  };
  query.onkeydown=e=>{
    if (composing || e.isComposing || e.keyCode===229) return;
    if (e.key==='Enter') {
      e.preventDefault();
      // 输入已变化、没有结果或上次失败时，回车直接查。正在搜索时等待第一处。
      if (term!==query.value.trim() || !hits.length) void findText(true);
      else navigate(e.shiftKey?-1:1);
    }
    if(e.key==='Escape'){e.preventDefault();e.stopPropagation();$('call-find').click();$('call-find').focus()}
  };
  $('call-next').onclick=()=>navigate(1);
  $('call-prev').onclick=()=>navigate(-1);
  setIndex(initial);
  scroller.parentElement.addEventListener('callupdate',changed);
  reset();insert(initial,'replace');position(0);
  // 首次取索引的这段时间也可能刚好挂断。
  if (messages.find(item=>item.voice_call===m.voice_call)?.voice_time!==meta) changed();
  if (target) {
    const i=initial.turns.findIndex(t=>t.id===target);
    if(i>=0){focusLine(first+i);return row(first+i);}
  }
}
