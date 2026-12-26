// 浏览器里只替换外部媒体与网络，真实点击、资料保存、字幕和清理仍由应用处理。
window.addEventListener('DOMContentLoaded', async () => {
  const check = (ok, message) => { if (!ok) throw Error(message); };
  async function wait(until, message) {
    const start = performance.now();
    while (!until()) {
      check(performance.now()-start<5500, message);
      await new Promise(requestAnimationFrame);
    }
  }
  let error = '';
  const original = window.fetch;
  const audio = new AudioContext();
  try {
    let channel, microphone, permission, posts = 0, onclose, shareWork, failCall, gathering=false;
    const reading=[], transcriptQueries=[];
    const stream = () => {
      const source = audio.createMediaStreamDestination().stream;
      microphone = source.getAudioTracks()[0];
      return source;
    };
    navigator.mediaDevices.getUserMedia = async () => permission ? permission() : stream();
    window.RTCPeerConnection = class {
      iceGatheringState=gathering?'gathering':'complete';
      createDataChannel() {
        return channel = { readyState:'open',send(data) {
          if (JSON.parse(data).type==='session.close') onclose();
        }};
      }
      addTrack() {}
      async createOffer(){ return {sdp:'browser-sdp'}; }
      async setLocalDescription(sdp){ this.localDescription=sdp; }
      async setRemoteDescription(){ emit({type:'session.started'}); }
      close(){ this.closed=true; }
    };
    const emit = data => channel.onmessage({data:JSON.stringify(data)});
    window.fetch = (path,opts) => {
      if (String(path).includes('/voice/1?q=')) transcriptQueries.push(new URL(path,location.href).searchParams.get('q'));
      if (String(path).endsWith('/voice/2/reading')) {
        reading.push(JSON.parse(opts.body));
        return Promise.resolve(new Response('{"ok":true}'));
      }
      if (!String(path).endsWith('/voice')) return original(path,opts);
      posts++;
      const encoder = new TextEncoder();
      return Promise.resolve(new Response(new ReadableStream({start(ctrl) {
        ctrl.enqueue(encoder.encode('{"sdp":"answer","call_id":2,"connect_ms":5000}\n'));
        shareWork=()=>ctrl.enqueue(encoder.encode('{"artifact":{"id":"demo","version":1,"title":"小屋"}}\n'));
        failCall=()=>{ctrl.enqueue(encoder.encode('{"error":"本周剩余额度不足，通话已结束"}\n'));ctrl.close()};
        onclose=()=>{ctrl.enqueue(encoder.encode('{"closed":true}\n'));ctrl.close();};
      }})));
    };
    await wait(()=>state.conversations?.length,'没有会话');
    const room = kind => state.conversations.find(c=>c.kind===kind);
    await openRoom(room('group').id);
    check($('start-call').hidden,'群里显示了电话');
    await openRoom(room('direct').id);
    const cards = document.querySelectorAll('.call-record');
    check(cards.length === 1 && !cards[0].open,'通话应折叠成一张卡片');
    const card = cards[0];
    card.querySelector('summary').click();
    check(card.open && card.querySelectorAll('.call-turn').length===2 && card.innerText.includes('我想，我想看看'),'转写必须保留双方原话');
    card.querySelector('summary').click();
    const lineID=card.querySelector('.call-turn').dataset.line;
    const focused=await openRoom(room('direct').id,{around:lineID});
    check(focused?.id==='message-'+lineID && focused.closest('.call-reader'),'定位原句应自动打开完整转写');
    $('call-find').click();
    // 复现 Chrome 中文选词。最后一次 input 仍在组字，compositionend 后不一定再有 input。
    const query=$('call-query'), result=$('call-hits');
    const enter=(props={})=>query.dispatchEvent(new KeyboardEvent('keydown',{key:'Enter',bubbles:true,cancelable:true,...props}));
    query.dispatchEvent(new CompositionEvent('compositionstart'));
    for (const text of ['kankan','看看']) {
      query.value=text;
      query.dispatchEvent(new InputEvent('input',{isComposing:true}));
    }
    enter({isComposing:true});
    check(!transcriptQueries.length,'拼音或选词回车提前触发了搜索');
    query.dispatchEvent(new CompositionEvent('compositionend',{data:'看看'}));
    await wait(()=>result.textContent==='1 / 2','中文选词后没有搜索');
    query.dispatchEvent(new InputEvent('input'));
    check(transcriptQueries.join(',')==='看看' && document.querySelectorAll('.call-words mark').length===2,'中文搜索重复请求或漏标当前页的命中');
    enter();
    check(result.textContent==='2 / 2' && document.querySelector('.call-turn.found').textContent.includes('看看什么'),'回车未切到下一段');
    enter({shiftKey:true});
    check(result.textContent==='1 / 2','Shift + 回车未回到前一段');
    $('call-next').click();
    check(result.textContent==='2 / 2','下一处按钮未切换');
    // 值已改变但尚未派发 input 时，回车也会查询新文字，不能跳到旧结果。
    query.value='什么';enter();
    await wait(()=>result.textContent==='1 / 1','回车没有执行新搜索');
    query.value='不在原文中';query.dispatchEvent(new Event('input'));
    await wait(()=>result.textContent==='无结果','无命中时没有反馈');
    query.value='';query.dispatchEvent(new Event('input'));
    check(!result.textContent && !document.querySelector('.call-words mark'),'清空后仍显示旧结果');
    dismissPanel();
    // 阅读器打开后补到两段，第一段插在前面，最后一段正好是搜索目标。
    // 时间条、计数、高亮和挂断后的答复应与新索引同一时刻切换。
    const fetchVoice=window.fetch, liveCard=messages.find(m=>m.voice_call===1);
    const page=await (await original('/api/conversations/'+selected+'/voice/1?index')).json();
    let newer=false, finished=false;
    window.fetch=async (path,opts)=>{
      const url=new URL(path,location.href);
      if (!url.pathname.endsWith('/voice/1')) return fetchVoice(path,opts);
      if (url.searchParams.has('q')) {
        check(+url.searchParams.get('through')===page.last_seq+2,'搜索未绑定新索引');
        return Response.json(url.searchParams.get('q')==='补录'?[0]:[3]);
      }
      const p=structuredClone(page);
      p.live=!finished; p.duration_ms=0;
      if (newer) {
        p.last_seq+=2;
        p.turns.unshift({id:'earlier',author_id:'user',body:'补录',start_ms:0});
        p.turns.push({id:'latest',author_id:'user',body:'灵动岛',start_ms:6600});
        p.timeline.unshift([0,50,1,p.last_seq-1]);p.timeline.push([6600,6900,1,p.last_seq]);
      }
      if (finished) {p.duration_ms=7000;p.replies=['工作已完成'];}
      return Response.json(p);
    };
    await openVoiceHistory(liveCard);
    newer=true;
    $('call-find').click();
    $('call-query').value='灵动岛';
    $('call-query').dispatchEvent(new Event('input'));
    await wait(()=>document.querySelector('.call-turn.found mark')?.textContent==='灵动岛','新增转写未命中');
    check($('call-now').textContent==='00:06' && document.querySelector('.call-head small').textContent.includes('4 段'),'时间轴或计数未更新');
    // 在拖动或查询在途时只通知一次挂断。阅读器必须自行补上结果，
    // 通话结束时即使没有时长和新台词，也要同步结束状态。
    const changed=()=>document.querySelector('.call-reader').dispatchEvent(new Event('callupdate'));
    const ended=()=>document.querySelector('.call-scroll footer')?.textContent.includes('工作已完成');
    const fetchTranscript=window.fetch;
    let release;
    window.fetch=async (path,opts)=>{
      const res=await fetchTranscript(path,opts);
      if (String(path).includes('/voice/1?q=') && !release) await new Promise(resolve=>{release=resolve});
      return res;
    };
    $('call-query').value='补录';
    $('call-query').dispatchEvent(new Event('input'));
    await wait(()=>release,'未收到搜索请求');
    finished=true;
    changed();
    release();
    await wait(ended,'搜索期间丢掉挂断更新');
    dismissPanel();

    // 真实 DOM 按页展开 170 段，第二处命中留在视口外，补录开头后仍
    // 保持正在阅读的前文。时间条定位时保留选中的原话，不能靠数组下标。
    const lines=Array.from({length:170},(_,i)=>({
      id:'part'+i,seq:i+1,start_ms:2000*(i+1),author_id:'user',body:[12,100,158].includes(i)?'灵动岛':'其他段落'+i
    }));
    const before=liveCard.voice_time;
    let last=lines.length, live=true;
    liveCard.voice_time={...before,last_seq:last,live};
    window.fetch=async(path,opts)=>{
      const {pathname,searchParams:q}=new URL(path,location.href);
      if (!pathname.endsWith('/voice/1')) return fetchVoice(path,opts);
      const rows=lines.filter(line=>!q.has('through')||line.seq<=+q.get('through'));
      if (q.has('q')) return Response.json(rows.flatMap((line,i)=>line.body.includes(q.get('q'))?[i]:[]));
      const offset=q.has('index')?Math.max(0,rows.findIndex(x=>x.id===q.get('message'))-24):+q.get('offset');
      return Response.json({live,last_seq:last,offset,turns:rows.slice(offset,offset+48),
        timeline:rows.map(x=>[x.start_ms,x.start_ms+100,1,x.seq]),replies:live?[]:['工作已完成']});
    };
    const prepend=()=>{
      lines.unshift({id:'late'+last,seq:++last,start_ms:0,author_id:'user',body:'补到开头'});
      liveCard.voice_time.last_seq=last;
      changed();
    };
    await openVoiceHistory(liveCard,'part100');
    prepend();
    await wait(()=>document.querySelector('.call-turn.found')?.dataset.turn==='101','新转写清掉了原话定位');
    check(document.querySelector('.call-turn.found').dataset.line==='part100','更新后定位漂移');
    $('call-find').click();
    $('call-query').value='灵动岛';
    $('call-query').dispatchEvent(new Event('input'));
    await wait(()=>$('call-hits').textContent==='1 / 3' && document.querySelector('.call-turn.found')?.dataset.line==='part12','初次搜索未完成');
    $('call-next').click();
    await wait(()=>document.querySelector('.call-turn.found')?.dataset.line==='part100','第二个结果未定位');
    const scroller=document.querySelector('.call-scroll');
    scroller.scrollTop=0;
    await wait(()=>scroller.querySelectorAll('.call-turn').length>=96,'没有载入上一页');
    scroller.scrollTop=400;
    const topLine=()=>[...scroller.querySelectorAll('.call-turn')].find(row=>row.getBoundingClientRect().bottom>scroller.getBoundingClientRect().top)?.dataset.line;
    const topID=topLine();
    const anchorY=()=>scroller.querySelector(`[data-line="${topID}"]`)?.offsetTop-scroller.scrollTop;
    const priorY=anchorY();
    prepend();
    await wait(()=>document.querySelector('.call-head small').textContent.includes('172 段'),'实时补录未更新');
    check(anchorY()===priorY && $('call-hits').textContent==='2 / 3','刷新跳回首个结果或移走了前文');
    $('call-next').click();
    await wait(()=>document.querySelector('.call-turn.found')?.dataset.line==='part158','补录后找不到下一处');
    const slider=$('call-seek');
    slider.value=8000;slider.dispatchEvent(new Event('input'));
    liveCard.voice_time.live=live=false;
    changed();
    slider.dispatchEvent(new Event('change'));
    await wait(ended,'拖动期间错过零时长挂断');
    check(voiceRecordCard({...liveCard,voice_time:{...liveCard.voice_time,duration_ms:0}},new Set()).includes('通话结束'),'零时长的电话仍显示通话中');
    dismissPanel();
    liveCard.voice_time=before;
    window.fetch=fetchVoice;
    const phone = $('start-call');
    check(!phone.hidden && phone.form === $('composer') && phone.type==='button' && phone.nextElementSibling===$('send'),'电话应在发送左边，不能提交草稿');
    editProfile(room('direct').member_ids[0]);

    // 程序点击无法取得音频播放手势。只替换播放时钟，每个文件仍从应用读取并由浏览器解码。
    const NativeAudio = window.Audio, samples = [];
    window.Audio = class {
      constructor(src) { this.src=src; samples.push(this); }
      async play() { this.paused=false; }
      pause() { this.paused=true; }
    };
    $('choose-voice').click();
    const picker = $('voice-picker');
    const buttons = [...picker.querySelectorAll('.voice-sample')];
    check(new Set(buttons.map(b=>b.dataset.voice)).size===39,'音色缺失或重复');
    const files = buttons.map(button=>{
      button.click();
      const prev = samples.at(-2), current = samples.at(-1);
      check(current.src==='/voices/'+button.dataset.voice+'.mp3' && !current.paused && (!prev || prev.paused),'切换试听时发生叠音或加载了错误文件');
      return current.src;
    });
    check(!microphone && !posts && !channel && $('voice-selected').textContent==='Bailin','试听启动了通话或覆盖了原音色');
    await Promise.all(files.map(async file=>{
      const response=await original(file);
      const clip=await audio.decodeAudioData(await response.arrayBuffer());
      check(clip.duration>0 && clip.getChannelData(0).some(x=>Math.abs(x)>.01),'音频无声 '+file);
    }));
    const search=$('voice-search');
    search.value='普通话 男声';
    search.dispatchEvent(new Event('input'));
    check(samples.at(-1).paused && picker.querySelectorAll('.voice-row:not([hidden])').length===1,'搜索未过滤列表或未停止隐藏的样音');
    picker.querySelector('input[value=tanyang]').click();
    $('voice-cancel').click();
    await wait(()=>!picker.firstChild,'取消后列表未清理');
    check($('profile-form').elements.voice.value==='' && $('workspace-page').open,'取消改动污染了资料草稿');
    $('choose-voice').click();
    picker.querySelector('input[value=tanyang]').click();
    $('voice-apply').click();
    window.Audio=NativeAudio;
    check($('profile-form').elements.voice.value==='tanyang' && !member(room('direct').member_ids[0]).voice,'未保存就改动了角色');
    $('profile-form').requestSubmit();
    await wait(()=>!$('profile-form'),'保存失败');
    check(member(room('direct').member_ids[0]).voice==='tanyang','音色未保存');

    // 取消授权对话时不能让迟到的麦克风继续工作，也不应启动收费请求。
    $('message-input').value='还没写好的消息';
    $('message-input').dispatchEvent(new Event('input'));
    let grant;
    permission=()=>new Promise(resolve=>{grant=resolve;});
    $('start-call').click();
    await wait(()=>grant,'未申请授权');
    $('hang-up').click();
    grant(stream());
    await wait(()=>microphone.readyState==='ended','迟到的麦克风未停止');
    permission=()=>{throw new DOMException('denied','NotAllowedError');};
    $('start-call').click();
    await wait(()=>!$('voice-call').open,'拒绝授权仍停在通话中');
    check(posts===0 && $('toast').textContent.includes('麦克风'),'未授权时发起计费请求或缺少提示');

    permission=null;
    $('start-call').click();
    await wait(()=>$('voice-status').textContent==='正在听','未接通');
    $('voice-mute').click();
    check(!microphone.enabled,'静音未关闭音轨');
    $('voice-mute').click();
    check(microphone.enabled,'未恢复音轨');
    emit({type:'session.input_transcript.delta',delta:'接着',start_ms:1,end_ms:90});
    emit({type:'session.output_transcript.delta',delta:'嗯',start_ms:80,end_ms:130});
    emit({type:'session.input_transcript.delta',delta:'说',start_ms:120,end_ms:230});
    check($('voice-lines').querySelector('.mine span').textContent==='接着说' &&
          $('voice-lines').querySelector('.theirs span').textContent==='嗯','重叠字幕混淆了说话人');
    $('voice-captions').click();
    check($('voice-lines').hidden,'字幕开关未生效');
    // 收起、静音、切群、重新展开与挂断始终是原来的那通电话。
    $('voice-collapse').click();
    check(!$('voice-island').hidden && !$('voice-call').open && microphone.enabled,'收起时断开音轨');
    $('island-mute').click();
    await openRoom(room('group').id);
    check(!microphone.enabled && $('voice-mute').ariaPressed==='true','悬浮静音未同步');
    $('voice-restore').click();
    check($('voice-call').open && $('voice-lines').hidden && $('voice-lines').textContent.includes('接着说'),'展开丢失通话状态');
    // 在别处收到本次电话的作品，点开回到原私聊并收起电话。选句后只有主动分享才送到语音里。
    shareWork();
    await wait(()=>$('voice-works').firstElementChild,'缺少通话作品入口');
    $('voice-works').firstElementChild.click();
    await wait(()=>activePage?.id==='demo' && reading.length,'通话作品没有打开');
    check(selected===room('direct').id && !$('voice-island').hidden && reading[0].version===1 && !reading[0].text,'未回到原私聊或自动发出了正文');
    document.querySelector('[data-action="pick-artifact-quote"]').click();
    const block=[...document.querySelectorAll('[data-pick-block]')].find(el=>el.textContent.includes('薄荷'));
    block.click();
    check(!$('voice-passage').hidden && reading.length===1,'选择就发送了原文或没有选段入口');
    $('voice-passage').click();
    await wait(()=>!pickedPassage && reading.length===2,'选中的段落没有送入电话');
    check(reading[1].text==='窗边摆了几盆薄荷。' && !artifactQuoteDraft,'选段不准确或泄漏到文字草稿');
    dismissPanel();
    await wait(()=>!activePage && reading.length===3,'关闭阅读器未取消作品关联');
    check(!reading[2].id && !reading[2].text,'关闭阅读器仍在发送内容');
    $('voice-restore').click();
    $('voice-call').dispatchEvent(new Event('cancel',{cancelable:true}));
    check(!$('voice-island').hidden,'Esc 未收起电话');
    $('island-mute').click();
    await openRoom(room('direct').id);
    $('island-end').click();
    check($('voice-island').hidden && !$('voice-call').open && microphone.readyState==='ended' && !$('voice-lines').textContent && posts===1,'挂断未清理或重复拨号');
    check($('message-input').value==='还没写好的消息','打电话把输入框草稿发出或清空了');

    // 两条连接结束的先后都可能发生。上一通较晚到达的错误只能提示，不能关新电话。
    const dial=async()=>{
      $('start-call').click();
      await wait(()=>$('voice-status').textContent==='正在听','未重新接通');
    };
    $('toast').textContent='';
    await dial();
    const delayed=failCall;
    emit({type:'session.closed'});
    check(!$('voice-call').open && microphone.readyState==='ended','挂断没有释放麦克风');
    await dial();
    delayed();
    await wait(()=>$('toast').textContent.includes('剩余额度不足'),'结束后漏掉服务端错误');
    check($('voice-call').open && microphone.enabled,'旧错误挂断了新电话');
    $('toast').textContent='';
    failCall();
    await wait(()=>!$('voice-call').open && $('toast').textContent.includes('剩余额度不足'),'服务端先结束缺少提示');

    const priorPosts=posts;
    gathering=true;
    state.voice_connect_ms=80;
    $('start-call').click();
    await wait(()=>!$('voice-call').open,'本机收集连接信息卡住');
    check($('toast').textContent.includes('没有接通') && posts===priorPosts && microphone.readyState==='ended','本机超时未释放或发出请求');
    gathering=false;
    window.fetch=(path,opts)=>String(path).endsWith('/voice') ? Promise.resolve(new Response('<html>gateway</html>',{status:502})) : fetchVoice(path,opts);
    $('start-call').click();
    await wait(()=>!$('voice-call').open,'非 JSON 接入错误未退出');
    check($('toast').textContent.includes('502') && !$('toast').textContent.includes('JSON'),'代理错误显示了内部解析异常');
    window.fetch=fetchVoice;
  } catch(e) { error=e.stack || String(e); }
  await audio.close();
  await original('/result?error='+encodeURIComponent(error),{method:'POST'});
});
