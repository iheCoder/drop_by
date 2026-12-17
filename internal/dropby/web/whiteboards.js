'use strict';

// 小纸墙和整面纸墙共享目录；阅读和编辑共用一张纸。切换大小只移动节点，
// 不重新请求正文，也不重新打开聊天室，两个输入区各自保留草稿。
const groupBoards = (() => {
  const phases = {planning:'筹备中', in_progress:'进行中', paused:'暂停中', completed:'已完结'};
  const esc = escapeHTML;
  const request = args => post('/api/whiteboards', args);
  const read = (id,version) => request({action:'read',id,version,history:!version});
  const people = b => (b.participants || []).map(id=>esc(authorName(id))).join('、');
  const byline = b => `${esc(authorName(b.editor_id))} · ${memoryDate(b.updated_at)}`;
  const roomName = id => esc(state.conversations.find(c=>c.id===id)?.name);
  const trigger = $('show-boards');
  const btn = (action, text, cls='', label='') =>
    `<button type="button" data-wb="${action}" class="${cls}" ${label?`title="${label}" aria-label="${label}"`:''}>${text}</button>`;
  const glyph = (action,name,title) => btn(action,icon(name),'wb-icon',title);
  const star = b => btn('star','<svg viewBox="0 0 24 24" class="icon" aria-hidden="true"><path d="M12 3l2.88 5.9 6.52.94-4.72 4.59 1.11 6.47L12 17.84 6.21 20.9l1.11-6.47L2.6 9.84l6.52-.94Z"/></svg>',
    'wb-icon'+(b.following?' marked':''),b.following?'取消关注':'关注白板');
  const phase = key => key ? `<i class="wb-dot ${key}"></i>${phases[key]}` : '全部阶段';
  const stage = key => btn('phase',phase(key)+icon('chevron-down'),'wb-stage '+key);
  const faces = b => `<span class="wb-faces" title="${people(b)}">${(b.participants||[]).map(id=>
    avatar(id==='user'?{...state.profile,color:'user'}:member(id),true)).join('')}</span>`;
  const drawings=[
    'M9 46Q39 19 87 9L62 66 45 46 33 57 34 39 87 9 44 46M33 39 9 46M2 58q7 19 24 6',
    'M49 22Q28 10 8 15l4 46q16-6 37 3 18-9 37-5l4-46q-24-4-41 9v42M17 27l23 5m-22 5 21 5m22-11 18-5m-19 16 17-4',
    'M49 4l6 24 22 8-23 5-9 24-3-24-23-6 22-7zM80 1v16m-8-8h17M9 47v18m-8-9h16',
    'M7 59l28-32 15 21 15-16 23 28H7M66 16a8 8 0 1 1-16 0 8 8 0 0 1 16 0',
    'M16 44l17 16L79 6M27 68l41-7'
  ];
  // 每个群依次使用纸色。同一次打开应用期间，同一张纸在筛选、排序和改进度后仍然能一眼认出。
  const palettes = new Map();
  function tint(room,id) {
    if (!palettes.has(room)) palettes.set(room,new Map());
    const palette=palettes.get(room);
    const next=palette.size%drawings.length;
    if (!id) return next;
    if (!palette.has(id)) palette.set(id,next);
    return palette.get(id);
  }
  const errorBox = '<div class="wb-error" role="alert"></div>';
  function report(root,err) {
    root.querySelector('.wb-error').textContent = err?.message || '';
  }
  function changed(room) {
    document.querySelectorAll('[data-wb-room]').forEach(root=>{
      if (!room || !root.dataset.wbRoom || root.dataset.wbRoom===room) root.refreshBoard?.();
    });
  }
  stream.addEventListener('whiteboards',e=>changed(JSON.parse(e.data).conversation_id));
  stream.addEventListener('ready',()=>changed());

  // 菜单挂在触发按钮所在的浮层内，保留浏览器原生的外部点击、Esc 和焦点恢复。
  function phaseMenu(anchor,key,choose,filter=false) {
    const pop=document.createElement('div');
    pop.className='wb-menu'; pop.popover='auto';
    const keys=Object.keys(phases);
    if (filter) keys.unshift('');
    pop.innerHTML=keys.map(k=>btn(k,phase(k)+(k===key?icon('check'):''))).join('');
    anchor.parentElement.append(pop);
    pop.ontoggle=()=>{if (!pop.matches(':popover-open')) pop.remove();};
    pop.onclick=e=>{
      e.stopPropagation();
      const item=e.target.closest('button');
      if (!item) return;
      pop.hidePopover();
      anchor.focus({preventScroll:true});
      if (item.dataset.wb!==key) choose(item.dataset.wb);
    };
    pop.onkeydown=e=>{
      if (!['ArrowUp','ArrowDown'].includes(e.key)) return;
      e.preventDefault();
      const i=Array.from(pop.children).indexOf(document.activeElement);
      pop.children[(i+(e.key==='ArrowUp'?-1:1)+keys.length)%keys.length].focus();
    };
    pop.showPopover();
    positionFloating(pop,anchor);
    pop.children[keys.indexOf(key)].focus({preventScroll:true});
  }

  function paper(b,personal) {
    const color=tint(b.conversation_id,b.id);
    return `<section class="wb-note wb-${color}" data-board="${esc(b.id)}">
      <div class="wb-line">${stage(b.phase)}${star(b)}</div>
      <button type="button" class="wb-open" data-wb="open">
        ${personal?`<small>${roomName(b.conversation_id)}</small>`:''}
        <strong>${esc(b.title)}</strong><span>${esc(b.status)}</span>
        <svg viewBox="0 0 96 76" fill="none" stroke="currentColor" stroke-width="3.4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="${drawings[color]}"/></svg>
      </button>
      <div class="wb-foot">${faces(b)}<small title="${byline(b)}">${chatTimestamp(b.updated_at,new Date())}</small>
        ${glyph('quick','pencil','改进度')}</div></section>`;
  }

  const peek=document.createElement('section');
  peek.id='wb-peek'; peek.className='wb-wall wb-peek'; peek.popover='auto';
  peek.setAttribute('aria-label','群白板');
  document.body.append(peek);
  trigger.popoverTargetElement=peek;
  trigger.setAttribute('aria-controls',peek.id);
  function align() {
    if (!peek.matches(':popover-open')) return;
    const rect=trigger.getBoundingClientRect();
    peek.style.setProperty('--wb-top',Math.max(8,rect.bottom+10)+'px');
    peek.style.setProperty('--wb-right',Math.max(10,innerWidth-rect.right-40)+'px');
  }
  window.addEventListener('resize',align);
  peek.onbeforetoggle=e=>{
    if (e.newState==='open') directory(peek,selected);
  };
  peek.ontoggle=()=>{
    align();
    if (!peek.matches(':popover-open')) {
      peek.replaceChildren();
      delete peek.dataset.wbRoom;
      peek.refreshBoard=null;
    }
    syncPanelButtons();
  };
  function fullWall(room) {
    const wall=document.createElement('dialog');
    wall.className='wb-wall wb-full';
    wall.setAttribute('aria-label',room?'群白板':'我的白板');
    document.body.append(wall);
    directory(wall,room);
    wall.onclose=()=>wall.remove();
    wall.showModal();
  }

  function directory(root,room) {
    const compact=root===peek, personal=!room;
    root.dataset.wbRoom=room;
    const tabs={'':'全部',...(personal?{mine:'与我有关'}:{}),participating:'我参与的',following:'我关注的'};
    let relation=personal?'mine':'', filter='', serial=0, editing=null;
    const add=personal?'':btn('new',icon('plus')+(compact?'新建':'新建白板'),'wb-primary');
    root.innerHTML=`<div class="wb-bar">${compact?
      '<strong>群白板</strong>'+btn('wide',icon('expand')+'展开纸墙')+add:
      btn('back',icon('arrow-left')+(personal?'个人中心':'回到聊天'))+
      `<strong>${personal?'我的白板':roomName(room)}</strong>`+add}</div>
      ${compact?'':`<div class="wb-controls"><h2>${personal?'我的白板':'群白板'}</h2>
        <div class="wb-tools"><label>${icon('search')}<input type="search" placeholder="搜索白板" aria-label="搜索白板"></label>
        ${btn('filter','阶段'+icon('chevron-down'))}</div>
        <div class="wb-tabs">${Object.entries(tabs).map(([k,t])=>`<button type="button" data-wb="tab" data-tab="${k}">${t}</button>`).join('')}</div></div>`}
      ${errorBox}<div class="wb-grid" aria-live="polite">正在读取…</div>`;
    const grid=root.querySelector('.wb-grid');
    let rows=[];
    async function load() {
      if (editing) return;
      const n=++serial;
      const args={action:'list',conversation_id:room,query:root.querySelector('input')?.value||''};
      if (filter) args.phase=filter;
      if (relation && relation!=='mine') args[relation]=true;
      root.querySelectorAll('[data-tab]').forEach(t=>t.setAttribute('aria-pressed',String(t.dataset.tab===relation)));
      try {
        const items=await request(args);
        if (n!==serial || !grid.isConnected || editing) return;
        rows=relation==='mine'?items.filter(b=>b.participating||b.following):items;
        grid.innerHTML=rows.map(b=>paper(b,personal)).join('')||
          `<div class="wb-empty">${icon('sticky-note')}<strong>${args.query||filter||relation?'没有符合条件的白板':'还没有白板'}</strong>
           ${args.query||filter||relation?btn('clear','查看全部'):btn('new','新建第一块白板','wb-primary')}</div>`;
      } catch(err) { if (n===serial && grid.isConnected) report(root,err); }
    }
    root.refreshBoard=load;
    root.oninput=e=>{ if (e.target.type==='search') load(); };
    // 快速改进度不重绘整面墙；版本发生冲突时，保留手上的字和最新进度供核对。
    function quick(note,b) {
      editing=note;
      note.innerHTML=`<strong>${esc(b.title)}</strong><textarea aria-label="最新进度" placeholder="一句话写下最新进度"></textarea>
        <div class="wb-latest"></div><div class="wb-line">${btn('skip','取消')}${btn('done','保存进度','wb-primary')}</div>`;
      const input=note.querySelector('textarea');
      input.value=b.status;
      input.focus();
      note.querySelector('[data-wb=done]').onclick=async e=>{
        e.stopPropagation();
        const save=e.currentTarget;
        save.disabled=true;
        try {
          if (input.value!==b.status) await request({action:'edit',id:b.id,version:b.version,status:input.value});
          editing=null;report(root);load();
        } catch(err) {
          report(root,err);
          try {
            const latest=await read(b.id);
            if (latest.version>b.version) {
              const comparison=note.querySelector('.wb-latest');
              comparison.innerHTML=`<small>最新进度　${esc(latest.status)||'未填写'}</small>${btn('accept','已核对，继续编辑')}`;
              comparison.querySelector('button').onclick=event=>{
                event.stopPropagation(); b=latest;comparison.replaceChildren();save.disabled=false;report(root);
              };
              return;
            }
          } catch(error) { report(root,error); }
          save.disabled=false;
        }
      };
    }
    root.onclick=e=>{
      const button=e.target.closest('[data-wb]');
      if (!button || button.closest('.wb-menu') || !grid.isConnected) return;
      const action=button.dataset.wb;
      if (editing && action!=='skip') { editing.querySelector('textarea').focus();return; }
      report(root);
      if (action==='skip') {editing=null;return load();}
      if (action==='back') return root.close();
      if (action==='wide') {peek.hidePopover();return fullWall(room);}
      if (action==='tab') {relation=button.dataset.tab;return load();}
      if (action==='clear') {
        relation=filter='';root.querySelector('input').value='';
        root.querySelector('[data-wb=filter]').innerHTML='阶段'+icon('chevron-down');return load();
      }
      if (action==='filter') return phaseMenu(button,filter,value=>{
        filter=value; button.innerHTML=phase(value)+icon('chevron-down');load();
      },true);
      const note=button.closest('.wb-note');
      const board=rows.find(b=>b.id===note?.dataset.board);
      if (action==='new'||action==='open') {
        const rect=note?.getBoundingClientRect();
        if (compact) peek.hidePopover();
        return openSheet(room,board,compact?null:root,rect);
      }
      if (!board) return;
      if (action==='quick') return quick(note,board);
      async function change(args) {
        button.disabled=true;
        try { await request({id:board.id,...args}); }
        catch(err) {report(root,err);}
        finally { button.disabled=false;load(); }
      }
      if (action==='star') change({action:'follow',following:!board.following});
      if (action==='phase') phaseMenu(button,board.phase,value=>change({action:'edit',phase:value,version:board.version}));
    };
    load();
  }

  function body(b) {
    return `<h2>${esc(b.title)}</h2><div class="wb-status">${esc(b.status)}</div>
      <article>${richText(b.content||'')}</article>`;
  }

  // 群聊保留发言时的近况。打开时直接读最新正文，已经变动的白板可以回看分享时的版本。
  function cards(message) {
    return (message.whiteboards||[]).map(b=>`
      <button type="button" class="wb-quote wb-${tint(message.conversation_id,b.id)}" data-open-board="${esc(b.id)}" data-version="${b.version}">
        <small>白板 · 第 ${b.version} 版 <span>${phase(b.phase)}</span></small>
        <strong>${esc(b.title)}</strong>${b.status?`<span>${esc(b.status)}</span>`:''}
        ${icon('chevron-right')}
      </button>`).join('');
  }
  const draft=$('board-quote-draft');
  function renderDraft() {
    draft.hidden=!boardDraft.length;
    draft.innerHTML=boardDraft.map(b=>`<button type="button" data-remove-board="${esc(b.id)}" class="wb-${tint(selected,b.id)}" aria-label="移除白板引用 · ${esc(b.title)}">
      ${icon('sticky-note')}<span>${esc(b.title)}</span>${icon('x')}</button>`).join('');
  }
  function updateDraft(boards) {
    boardDraft=boards;
    renderDraft();sizeComposer();rememberDraft();
    $('message-input').focus();
  }
  draft.onclick=e=>{
    const button=e.target.closest('[data-remove-board]');
    if (button) updateDraft(boardDraft.filter(b=>b.id!==button.dataset.removeBoard));
  };

  function openSheet(room,board,wall,rect,quotedVersion) {
    const sheet=document.createElement('section');
    sheet.className='wb-sheet wb-'+tint(board?.conversation_id||room,board?.id);
    sheet.dataset.wbRoom=board?.conversation_id||room;
    const zoom=document.createElement('dialog');
    zoom.className='wb-zoom';
    zoom.setAttribute('aria-label','白板');
    const personal=!room;
    let serial=0;
    const find=selector=>sheet.querySelector(selector);
    function dock() {
      if (wall) { wall.close();wall=null; }
      if (zoom.open) {zoom.close();zoom.remove();}
      showPanel('白板','','','boards');
      $('panel-content').append(sheet);
    }
    function enlarge() {
      document.body.append(zoom);
      zoom.append(sheet);
      zoom.showModal();
    }
    function close() {
      if (zoom.open) {zoom.close();zoom.remove();}
      if (!wall) dismissPanel();
    }
    function sizeLabel() {
      return zoom.open ? icon('panel-left')+(wall?'并排看':'回到聊天') : icon('expand')+'放大';
    }
    // 已在群里并排阅读时放大，收回时复用同一编辑节点。整墙打开的纸可以直接带回聊天。
    function resize() {
      const scroller=find('.wb-scroll'),y=scroller?.scrollTop;
      const input=find('textarea:focus,input:focus');
      if (zoom.open) dock();else enlarge();
      find('[data-wb=size]').innerHTML=sizeLabel();
      if (!wall && find('[data-wb=wall]')) {
        const back=find('[data-wb=wall]');
        back.dataset.wb='swap';back.innerHTML=icon('messages-square')+'换一张';
      }
      input?.focus({preventScroll:true});
      if (scroller) scroller.scrollTop=y;
    }
    function bar(edit=false,back=false) {
      const left=edit?btn('cancel','取消'):back?btn('current',icon('arrow-left')+'当前白板'):
        wall?btn('wall',icon('arrow-left')+'纸墙'):btn('swap',icon('messages-square')+'换一张');
      return `<div class="wb-bar">${left}<div>${personal?'':btn('size',sizeLabel())}
        ${edit?btn('save',board?'保存':'创建','wb-primary'):glyph('close','x','关闭白板')}</div></div>`;
    }
    sheet.addEventListener('click',e=>{
      const button=e.target.closest('[data-wb]');
      if (!button || button.closest('.wb-menu')) return;
      switch(button.dataset.wb) {
        case 'close':case 'wall':close();break;
        case 'size':resize();break;
        case 'swap':peek.showPopover();break;
        case 'current':detail();break;
        case 'cancel':if (board) detail();else close();break;
      }
    });
    zoom.oncancel=e=>{
      e.preventDefault();
      if (find('form')) {if (!wall) resize();return;}
      if (!wall) resize();else close();
    };
    if (wall) enlarge();else dock();

    async function detail() {
      sheet.refreshBoard=detail;
      const n=++serial;
      if (!find('.wb-current')) sheet.innerHTML=bar()+errorBox+'<div class="wb-leaf">正在读取…</div>';
      let b;
      try {b=await read(board.id);}
      catch(err) {if (n===serial) report(sheet,err);return;}
      if (!sheet.isConnected || n!==serial) return;
      board=b;
      const y=find('.wb-scroll')?.scrollTop||0;
      const historyOpen=!!find('.wb-history[open]');
      sheet.className='wb-sheet wb-'+tint(b.conversation_id,b.id);
      sheet.innerHTML=bar()+errorBox+`<div class="wb-leaf wb-current"><div class="wb-scroll">
        <div class="wb-line">${stage(b.phase)}<small title="${byline(b)}">${esc(authorName(b.editor_id))} · ${chatTimestamp(b.updated_at,new Date())}</small></div>
        ${personal?`<small>${roomName(b.conversation_id)}</small>`:''}
        <h2>${esc(b.title)}</h2><div class="wb-status">${esc(b.status)}</div>
        <div class="wb-people">${faces(b)}<span>${people(b)||'还没有人参与'}</span>
          ${btn('join',icon(b.participating?'check':'plus')+(b.participating?'已参与':'参与'),'',b.participating?'退出参与':'参与这块白板')}</div>
        ${quotedVersion && quotedVersion!==b.version?`<button class="wb-original" type="button" data-wb="version" data-version="${quotedVersion}">已更新 · 查看引用时的第 ${quotedVersion} 版${icon('chevron-right')}</button>`:''}
        <article>${richText(b.content||'')}</article>
        <details class="wb-history" ${historyOpen?'open':''}><summary>修改历史 · ${b.version} 版</summary>
        ${b.history.map(v=>`<button type="button" data-wb="version" data-version="${v.version}">第 ${v.version} 版 <small>${byline(v)}</small>${icon('chevron-right')}</button>`).join('')}</details>
        </div><div class="wb-foot">${star(b)}${glyph('history','history','版本历史')}
        ${personal?'':btn('quote',icon('reply')+'引用','', '引用到群聊')}
        ${['completed','paused'].includes(b.phase)?btn('reopen','重新开启'):''}
        ${btn('edit',icon('pencil')+'编辑','wb-primary')}</div></div>`;
      find('.wb-scroll').scrollTop=y;
      if (rect && !matchMedia('(prefers-reduced-motion: reduce)').matches) {
        const leaf=find('.wb-leaf'),end=leaf.getBoundingClientRect();
        leaf.animate([{transform:`translate(${rect.left-end.left}px,${rect.top-end.top}px) scale(${rect.width/end.width},${rect.height/end.height})`,opacity:.35},{transform:'none',opacity:1}],{duration:320,easing:'cubic-bezier(.2,.8,.22,1)'});
        rect=null;
      }
      find('.wb-leaf').onclick=e=>{
        const button=e.target.closest('[data-wb]');
        if (!button || button.closest('.wb-menu')) return;
        const action=button.dataset.wb;
        const change=async args=>{
          button.disabled=true;
          try {await request({id:b.id,...args});if (n===serial) detail();}
          catch(err) {if (n===serial) report(sheet,err);}
          finally {button.disabled=false;}
        };
        if (action==='quote' && room===selected) {
          if (wall || zoom.open || matchMedia('(max-width:960px)').matches) {close();wall?.close();}
          updateDraft([...boardDraft.filter(x=>x.id!==b.id),{id:b.id,title:b.title}]);
        }
        if (action==='edit') edit(b);
        if (action==='join') change({action:'participate',participating:!b.participating});
        if (action==='star') change({action:'follow',following:!b.following});
        if (action==='phase') phaseMenu(button,b.phase,value=>change({action:'edit',version:b.version,phase:value}));
        if (action==='reopen') change({action:'edit',version:b.version,phase:'in_progress'});
        if (action==='history') {
          const history=find('details');
          history.open=!history.open;
          if (history.open) history.scrollIntoView({block:'nearest'});
        }
        if (action==='version') history(Number(button.dataset.version));
      };
    }

    // 回看历史时不覆盖当时的内容，也不把当前参与者误当成当时的分工。
    async function history(version) {
      const n=++serial;
      sheet.refreshBoard=null;
      sheet.innerHTML=bar(false,true)+errorBox+'<div class="wb-leaf"><div class="wb-scroll">正在读取…</div></div>';
      try {
        const [b,prev]=await Promise.all([read(board.id,version),version>1?read(board.id,version-1):null]);
        if (n!==serial||!sheet.isConnected) return;
        const values=x=>[x.title,phases[x.phase],x.status,x.content||''].join('\n');
        const diff=prev && Diff.diffLines(values(prev),values(b)).map(part=>
          `<span class="${part.added?'added':part.removed?'removed':''}">${esc(part.value)}</span>`).join('');
        find('.wb-scroll').innerHTML=`<small>第 ${version} 版 · ${byline(b)} · ${phases[b.phase]}</small>${body(b)}
          ${prev?`<details open class="wb-history"><summary>与第 ${version-1} 版的差异</summary><div class="wb-diff">${diff}</div></details>`:''}`;
      } catch(err) {if (n===serial) report(sheet,err);}
    }

    function edit(b) {
      serial++;
      sheet.innerHTML=bar(true)+errorBox+`<form class="wb-leaf board-form"><div class="wb-scroll">
        <input type="hidden" name="phase" value="${b?.phase||'planning'}">${stage(b?.phase||'planning')}
        <input aria-label="标题" name="title" required placeholder="白板标题" value="${esc(b?.title)}">
        <textarea aria-label="进度" name="status" rows="1" placeholder="一句话写下最新进度"></textarea>
        <label><input type="checkbox" name="participating" checked> 我参与这件事</label>
        <div class="wb-format">${btn('h','H','','小标题')}${btn('bold','<b>B</b>','','加粗')}${btn('i','<i>I</i>','','斜体')}${btn('list','≡','','列表')}<small>Markdown</small></div>
        <textarea aria-label="白板正文" name="content" rows="9" placeholder="写下现在的分工和约定…"></textarea>
        <div class="wb-conflict"></div></div></form>`;
      const form=find('form'),fields=form.elements,submit=find('[data-wb=save]'),conflict=find('.wb-conflict');
      fields.content.value=b?.content||'';
      fields.status.value=b?.status||'';
      function bindStage() {
        const button=find('.wb-stage');
        button.onclick=()=>phaseMenu(button,fields.phase.value,key=>{
          fields.phase.value=key;button.outerHTML=stage(key);bindStage();
        });
      }
      bindStage();
      find('.wb-format').onclick=e=>{
        const key=e.target.closest('button')?.dataset.wb;
        if (!key) return;
        const input=fields.content, start=input.selectionStart,end=input.selectionEnd;
        const left={h:'### ',bold:'**',i:'*',list:'- '}[key],right=['bold','i'].includes(key)?left:'';
        input.setRangeText(left+input.value.slice(start,end)+right,start,end);
        input.focus();input.setSelectionRange(start+left.length,end+left.length);
      };
      // 同伴更新时保留用户手上的字。确认后只同步自己未改过的字段。
      let checking=0,saving=false;
      async function compare() {
        if (!b||saving) return;
        const token=++checking;
        try {
          const latest=await read(b.id);
          if (!form.isConnected||token!==checking||saving||latest.version<=b.version) return;
          conflict.innerHTML=`<p>${esc(authorName(latest.editor_id))} 刚更新了白板。草稿已保留，请核对第 ${latest.version} 版。</p>
            ${phase(latest.phase)}${body(latest)}${btn('accept','已核对，继续编辑','wb-primary')}`;
          submit.disabled=true;
          conflict.scrollIntoView({block:'nearest'});
          conflict.querySelector('button').onclick=()=>{
            for (const key of ['title','phase','status','content']) {
              if (fields[key].value===(b[key]||'')) fields[key].value=latest[key]||'';
            }
            b=latest;
            find('.wb-stage').outerHTML=stage(fields.phase.value);bindStage();
            conflict.replaceChildren();report(sheet);submit.disabled=false;
          };
        } catch(err) { if (form.isConnected) report(sheet,err); }
      }
      sheet.refreshBoard=compare;
      submit.onclick=()=>form.requestSubmit();
      form.onsubmit=async e=>{
        e.preventDefault();
        if (submit.disabled) return;
        const args=b?{action:'edit',id:b.id,version:b.version}:{action:'create',conversation_id:room};
        args.participating=fields.participating.checked;
        for (const key of ['title','status','phase','content']) {
          if (!b||fields[key].value!==(b[key]||'')) args[key]=fields[key].value;
        }
        saving=submit.disabled=true;
        try {
          const saved=await request(args);
          if (form.isConnected) {board=saved;detail();}
        } catch(err) {
          saving=submit.disabled=false;
          if (form.isConnected) {report(sheet,err);compare();}
        }
      };
      if (!b) fields.title.focus();
    }
    if (board) detail();else edit();
  }

  document.addEventListener('click',event=>{
    const card=event.target.closest('[data-open-board]');
    if (card) return openSheet(selected,{id:card.dataset.openBoard},null,card.getBoundingClientRect(),Number(card.dataset.version));
    const action=event.target.closest('[data-action]')?.dataset.action;
    if (action==='boards') fullWall(selected);
    if (action==='my-boards') fullWall('');
  });
  return {cards,renderDraft};
})();
