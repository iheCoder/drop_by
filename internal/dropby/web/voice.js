'use strict';

const voiceUI = (() => {
  const dialog = $('voice-call');
  const island = $('voice-island'), restore = $('voice-restore'), works=$('voice-works');
  const smallMute=$('island-mute'), bars=[...island.querySelectorAll('i')];
  let active;
  // 两种显示方式共用同一条音轨、字幕、计时器和挂断动作。关闭模态层只解除遮挡。
  function minimize() {
    if (!active || !dialog.open) return;
    dialog.close();
    island.hidden=false;
    document.body.classList.add('voice-docked');
    restore.focus({preventScroll:true});
  }
  function expand() {
    if (!active || dialog.open) return;
    island.hidden=true;
    document.body.classList.remove('voice-docked');
    dialog.showModal();
    $('voice-lines').scrollTop=$('voice-lines').scrollHeight;
  }
  $('voice-collapse').onclick=minimize;
  restore.onclick=expand;
  smallMute.onclick=()=>$('voice-mute').click();
  $('island-end').onclick=()=>active?.hangup();
  // 打开本次电话实际分享的作品时只告知版本。拖选、翻页、切到其他私聊都不发正文。
  function canDiscuss() {
    return !!(active && active.room===selected && activePage && active.shared.has(activePage.id));
  }
  function refreshSelection() {
    const shared=canDiscuss();
    $('artifact-reading-actions').classList.toggle('in-call',shared);
    $('voice-quote').hidden=$('voice-passage').hidden=!(shared && pickedPassage);
  }
  function readingChanged() {
    refreshSelection();
    if (!active?.call) return;
    const tab=canDiscuss()?activePage:null;
    const key=tab ? tab.id+':'+tab.version : '';
    if (active.reading===key) return;
    const session=active;
    session.reading=key;
    session.share(tab ? {id:tab.id,version:tab.version} : {}).catch(e=>{
      if (session===active && key===session.reading) {
        session.reading='';
        toast(e.message);
      }
    });
  }
  async function shareSelection() {
    if (!canDiscuss() || !pickedPassage) return;
    const session=active, selection=pickedPassage;
    const {id,version}=activePage;
    try {
      await session.share({id,version,text:selection.text});
      if (active!==session || pickedPassage!==selection) return;
      clearPickedPassage();
      getSelection()?.removeAllRanges();
      toast('已带入和'+session.name+'的通话');
    } catch(e) { if(active===session)toast(e.message); }
  }
  $('voice-quote').onclick=$('voice-passage').onclick=shareSelection;
  function addWork(a) {
    const session=active;
    if(session.shared.get(a.id)?.version===a.version)return;
    session.shared.set(a.id,a);
    works.hidden=false;
    works.replaceChildren();
    for (const report of session.shared.values()) {
      const btn=document.createElement('button');
      btn.type='button';
      btn.innerHTML=icon('notebook')+'<span>'+escapeHTML(report.title)+'</span>'+icon('chevron-right');
      btn.onclick=async()=>{
        minimize();
        try {
          if(selected!==session.room && !await openRoom(session.room))return;
          if(active===session)await openArtifact(report.id,report.version,btn,{});
        } catch(e) {toast(e.message);}
      };
      works.prepend(btn);
    }
    readingChanged();
  }
  $('start-call').onclick = () => {
    if (active) { expand(); return; }
    const room = roomData?.conversation;
    if (room?.kind !== 'direct' || room.id !== selected) return;
    start(member(room.member_ids[0]), room.id);
  };
  dialog.oncancel = e => { e.preventDefault(); minimize(); };
  $('hang-up').onclick = () => active?.hangup();
  window.addEventListener('pagehide', () => active?.hangup());

  // 挂断立即释放界面和麦克风。保留连接到 session.closed，让服务端收取账单。
  // 旧连接的回调不能关闭下一通电话。
  async function start(m, room) {
    if (!m || active) return;
    // 按操作顺序送出打开、换版、选句，避免网络慢时把旧版本写回刚选择的段落。
    let previous=Promise.resolve();
    const session=active={hangup,room,name:m.name,reading:'',shared:new Map(),
      share:payload=>previous=previous.catch(()=>{}).then(()=>{
        if(active===session)return post(`${path}/${session.call}/reading`,payload);
      })
    };
    const controller = new AbortController();
    const sound = new Audio();
    sound.autoplay = true;
    const path = `/api/conversations/${room}/voice`;
    let pc, events, mic, audio, meterFrame, clock, connectTimer, releaseTimer;
    let connected = false, ended = false, released = false, timeout, began, notice='';
    let myVolume, theirVolume, lastVoice = 0;
    const status = $('voice-status');
    const mute = $('voice-mute'), captions = $('voice-captions');
    const captionBox = $('voice-lines');
    const speakers = new Map(), levels=Array(12).fill(0);

    dialog.className = m.color || 'jade';
    $('voice-name').textContent = m.name;
    $('voice-portrait').innerHTML = avatar(m);
    $('voice-time').textContent = '00:00';
    $('island-time').textContent = '接通中';
    $('island-name').textContent = m.name;
    $('island-person').innerHTML = avatar(m);
    restore.setAttribute('aria-label','展开和'+m.name+'的通话');
    smallMute.disabled=true;
    works.hidden=true;
    works.replaceChildren();
    $('start-call').ariaLabel=$('start-call').title='展开和'+m.name+'的通话';
    status.textContent = '正在打开麦克风…';
    $('voice-play').hidden = true;
    mute.disabled = true;
    renderMute(false);
    captionBox.replaceChildren();
    captions.setAttribute('aria-pressed', String(!captionBox.hidden));
    captions.onclick = () => {
      captionBox.hidden = !captionBox.hidden;
      captions.setAttribute('aria-pressed', String(!captionBox.hidden));
      captionBox.scrollTop = captionBox.scrollHeight;
    };
    mute.onclick = () => {
      mic.enabled = !mic.enabled;
      renderMute(!mic.enabled);
    };
    dialog.showModal();
    try {
      if (!window.RTCPeerConnection || !navigator.mediaDevices?.getUserMedia)
        throw new Error('当前页面不能使用语音，请用浏览器打开本机 HTTPS 或 localhost 地址。');
      pc = new RTCPeerConnection();
      audio = new AudioContext();
      // 浏览器可能等授权后才恢复音频分析，不能让它挡住麦克风权限请求。
      audio.resume().catch(() => {});
      const local = await navigator.mediaDevices.getUserMedia({
        audio:{echoCancellation:true,noiseSuppression:true,autoGainControl:true},
      });
      mic = local.getAudioTracks()[0];
      if (ended) { mic.stop(); return; }
      mic.onended = () => hangup('麦克风已断开');
      pc.addTrack(mic, local);
      myVolume = meter(local);
      mute.disabled = smallMute.disabled = false;
      status.textContent = '正在接通…';

      pc.ontrack = ({track,streams}) => {
        if (ended) return;
        const remote = streams[0] || new MediaStream([track]);
        theirVolume = meter(remote);
        sound.srcObject = remote;
        sound.play().catch(() => {
          if (ended) return;
          $('voice-play').hidden = false;
          $('voice-play').onclick = async () => {
            try { await sound.play(); $('voice-play').hidden = true; }
            catch { hangup('浏览器未允许播放声音'); }
          };
        });
      };
      pc.onconnectionstatechange = () => {
        if (ended) return;
        if (pc.connectionState === 'failed') hangup('通话连接失败，请检查网络后重拨');
        if (pc.connectionState === 'disconnected') status.textContent = '连接中断，正在恢复…';
      };
      events = pc.createDataChannel('oai-events');
      events.onmessage = e => receive(JSON.parse(e.data));
      events.onclose = () => { if (!ended) hangup('通话连接已断开'); };
      await pc.setLocalDescription(await pc.createOffer());
      if (ended) return;
      // 供应商一次接收整个 offer，等所有本地候选地址收集完成再发出。
      if (pc.iceGatheringState !== 'complete') {
        // 建连信息尚未发送，沿用服务端配置的等待时间。超时退出会释放麦克风。
        connectTimer=setTimeout(()=>hangup('电话没有接通，请检查网络后重拨'),state.voice_connect_ms);
        await new Promise((resolve,reject) => {
          pc.onicegatheringstatechange = () => { if (pc.iceGatheringState === 'complete') resolve(); };
          controller.signal.onabort = () => reject(controller.signal.reason);
        });
        clearTimeout(connectTimer);
        pc.onicegatheringstatechange = controller.signal.onabort = null;
      }
      if (ended) return;
      const offer = {sdp:pc.localDescription.sdp};
      const response = await fetch(path, {method:'POST',headers:{'Content-Type':'application/json'},
        signal:controller.signal,body:JSON.stringify(offer)});
      if (!response.ok) {
        const problem = await response.json().catch(()=>null);
        throw new Error(problem?.error || `未能接通电话（HTTP ${response.status}）`);
      }

      // 首行提供 WebRTC 应答。继续读取，直到服务端确认结束或报告控制连接异常。
      const reader = response.body.pipeThrough(new TextDecoderStream()).getReader();
      let buffer = '';
      // WebRTC 的结束事件会先释放麦克风和界面。HTTP 仍需接收这通电话
      // 最终的结算或保存错误，不能借此结束用户刚拨出的下一通。
      while (true) {
        const {done,value} = await reader.read();
        if (done) { if (!ended) hangup('通话服务已断开'); return; }
        const lines = (buffer+value).split('\n');
        buffer = lines.pop();
        for (const line of lines) {
          const event = JSON.parse(line);
          if (event.error) {
            if (event.error!==notice) toast(event.error);
            finish();
            return;
          }
          if (event.closed) { finish(); return; }
          if (event.artifact && !ended) addWork(event.artifact);
          if (event.sdp && !ended) {
            session.call=event.call_id;
            timeout = event.connect_ms;
            connectTimer = setTimeout(() => hangup('电话没有接通，请检查网络后重拨'), timeout);
            await pc.setRemoteDescription({type:'answer',sdp:event.sdp});
          }
        }
      }
    } catch (err) {
      if (ended) return;
      const hint = {NotAllowedError:'请在浏览器或系统设置里允许访问麦克风，再重新拨打。',
        NotFoundError:'没有找到麦克风',NotReadableError:'无法使用麦克风，请检查输入设备。'};
      hangup(hint[err.name] || err.message || '未能接通电话');
    }

    function receive(e) {
      if (e.type === 'session.closed') {
        // 网页先收到结束事件时保留 HTTP 连接，让服务端收到自己的最终回执。
        if (!ended && e.reason === 'connection_lost') hangup('通话连接已断开',true);
        finish();
        return;
      }
      if (ended) return;
      if (e.type === 'error') { hangup(e.error?.message || '语音服务异常'); return; }
      if (e.type === 'session.started') {
        clearTimeout(connectTimer);
        connected = true;
        began = performance.now();
        $('island-time').textContent='00:00';
        clock = setInterval(() => {
          const s = Math.floor((performance.now()-began)/1000);
          $('island-time').textContent=$('voice-time').textContent=callClock(s*1000);
        },1000);
        animate();
      }
      if (['session.input_transcript.delta','session.output_transcript.delta'].includes(e.type))
        caption(e, e.type === 'session.input_transcript.delta');
    }

    // 两个人可以同时说话。各自按时间追加片段，短暂的插话不切断对方仍在继续的字幕。
    function caption(e, mine) {
      let line = speakers.get(mine);
      if (!line || e.start_ms - line.end > 950) {
        const row = document.createElement('p');
        row.className = mine ? 'mine' : 'theirs';
        const who = document.createElement('b');
        who.textContent = mine ? '你' : m.name;
        const text = document.createElement('span');
        row.append(who,text);
        captionBox.append(row);
        line = {text};
        speakers.set(mine,line);
      }
      line.end = e.end_ms;
      line.text.textContent += e.delta;
      captionBox.scrollTop = captionBox.scrollHeight;
    }

    function meter(stream) {
      const node = audio.createAnalyser();
      node.fftSize = 1024;
      audio.createMediaStreamSource(stream).connect(node);
      const samples = new Float32Array(node.fftSize);
      return () => {
        node.getFloatTimeDomainData(samples);
        let sum = 0;
        for (const x of samples) sum += x*x;
        return Math.min(1,Math.sqrt(sum/samples.length)*8);
      };
    }
    function animate() {
      const level = theirVolume?.() || 0;
      const now = performance.now();
      if (level > .06) lastVoice = now;
      if (pc.connectionState !== 'disconnected') {
        if (!island.hidden) {
          // 留下一小段真实响度变化，安静时收成一行小点。
          levels.unshift(level);levels.pop();
          bars.forEach((bar,i)=>bar.style.transform=`scaleY(${(.16+.84*levels[i*2]).toFixed(2)})`);
        }
        dialog.style.setProperty('--speaking',level.toFixed(2));
        dialog.style.setProperty('--listening',mic.enabled ? myVolume().toFixed(2) : 0);
        const label = lastVoice && now-lastVoice<360 ? '正在说话' : mic.enabled ? '正在听' : '麦克风已静音';
        if (status.textContent !== label) status.textContent = label;
      }
      meterFrame = requestAnimationFrame(animate);
    }
    function renderMute(muted) {
      smallMute.setAttribute('aria-pressed',String(muted));
      smallMute.setAttribute('aria-label',smallMute.title=muted?'取消静音':'静音');
      smallMute.innerHTML=icon(muted?'mic-off':'mic');
      mute.setAttribute('aria-pressed',String(muted));
      mute.innerHTML = icon(muted?'mic-off':'mic')+`<span>${muted?'取消静音':'静音'}</span>`;
    }
    function finish() {
      if (!ended) hangup('',true);
      release(true);
    }
    function release(finalized=false) {
      if (released) return;
      released = true;
      clearTimeout(releaseTimer);
      if (!finalized) controller.abort();
      pc?.close();
    }
    function hangup(reason='', finalized=false) {
      if (ended) return;
      ended = true;
      active = null;
      island.hidden=true;
      document.body.classList.remove('voice-docked');
      refreshSelection();
      $('start-call').ariaLabel=$('start-call').title='语音通话';
      works.replaceChildren();
      clearInterval(clock);
      clearTimeout(connectTimer);
      cancelAnimationFrame(meterFrame);
      mic?.stop();
      speakers.clear();
      sound.pause();
      sound.srcObject = null;
      audio?.close();
      mute.onclick = captions.onclick = $('voice-play').onclick = null;
      dialog.close();
      captionBox.replaceChildren();
      dialog.removeAttribute('style');
      if (reason) { notice=reason; toast(reason); }
      if (!finalized && connected && events.readyState === 'open') {
        events.send(JSON.stringify({type:'session.close'}));
        releaseTimer = setTimeout(release,timeout);
      } else release(finalized);
    }
  }
  return {readingChanged,refreshSelection};
})();
