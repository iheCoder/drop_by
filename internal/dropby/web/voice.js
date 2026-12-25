'use strict';

// 未设音色的旧朋友使用默认普通话音色。试听只用下拉框的草稿，保存后下次拨号才生效。
function voiceChoice(m) {
  const groups = [
    ['普通话', ['', 'Bailin · 女声（默认）'], ['tanyang','Tanyang · 男声']],
    ['英语', ...'gleam meridian willow stone halo vesper pearl quartz ripple aabha beacon delta cinder'.split(' ')],
    ['日语 / 韩语', 'harema','shida','noeul','sandeul'],
    ['西班牙语 / 葡萄牙语', 'calandria','compas','hornero','luciernaga','destello','senda','lino','bossa','tempo'],
    ['法语 / 德语', 'brise','sillage','nuri','juni','flitz'],
    ['其他', 'yomna','nader','nira','yaz','orkun','marin'],
  ];
  const option = value => {
    const [id, label] = Array.isArray(value) ? value : [value,value[0].toUpperCase()+value.slice(1)];
    return `<option value="${escapeHTML(id)}" ${id===m.voice?'selected':''}>${escapeHTML(label)}</option>`;
  };
  const choices = groups.map(([label,...items]) => `<optgroup label="${label}">${items.map(option).join('')}</optgroup>`);
  return `<div class="field voice-choice">
    <label for="voice-select">通话音色</label>
    <div><select id="voice-select" name="voice">${choices.join('')}</select>
    <button type="button" id="preview-voice" class="secondary">${icon('volume-2')}试听</button></div>
    <small class="field-hint">试听不使用麦克风，按语音通话计费。</small>
    <small role="alert" class="voice-warning"></small>
  </div>`;
}

(() => {
  const dialog = $('voice-call');
  let active;
  $('start-call').onclick = () => {
    const room = roomData?.conversation;
    if (room?.kind !== 'direct' || room.id !== selected) return;
    start(member(room.member_ids[0]), room.id);
  };
  dialog.oncancel = e => { e.preventDefault(); active?.hangup(); };
  $('hang-up').onclick = () => active?.hangup();
  $('workspace-page').addEventListener('close', () => { if (active?.preview) active.hangup(); });
  window.addEventListener('pagehide', () => active?.hangup());
  document.addEventListener('click', e => {
    const button = e.target.closest('#preview-voice');
    if (!button) return;
    if (active?.preview) active.hangup();
    else start(member(button.form.dataset.id), '', button);
  });
  document.addEventListener('change', e => {
    if (e.target.id === 'voice-select' && active?.preview) active.hangup();
  });

  // 通话与试听共用一次 WebRTC 协商。界面和麦克风随挂断立即释放，连接保留到
  // session.closed，给服务端收取账单的时间。旧连接的回调不能关闭下一通电话。
  async function start(m, room, previewButton) {
    if (!m || active) return;
    const preview = !!previewButton;
    active = { preview, hangup };
    const controller = new AbortController();
    const sound = new Audio();
    sound.autoplay = true;
    const path = preview ? `/api/members/${m.id}/voice-preview` : `/api/conversations/${room}/voice`;
    const warning = previewButton?.closest('.voice-choice').querySelector('.voice-warning');
    let pc, events, mic, audio, meterFrame, clock, connectTimer, releaseTimer, previewTimer;
    let connected = false, ended = false, released = false, timeout, began;
    let myVolume, theirVolume, lastVoice = 0;
    const status = $('voice-status');
    const mute = $('voice-mute'), captions = $('voice-captions');
    const captionBox = $('voice-lines');
    const speakers = new Map();

    if (preview) {
      warning.textContent = '';
      previewButton.innerHTML = icon('square') + '停止';
    } else {
      dialog.className = m.color || 'jade';
      $('voice-name').textContent = m.name;
      $('voice-portrait').innerHTML = avatar(m);
      $('voice-time').textContent = '00:00';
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
    }
    try {
      if (!window.RTCPeerConnection || (!preview && !navigator.mediaDevices?.getUserMedia))
        throw new Error('当前页面不能使用语音，请用浏览器打开本机 HTTPS 或 localhost 地址。');
      pc = new RTCPeerConnection();
      audio = new AudioContext();
      // 浏览器可能等授权后才恢复音频分析，不能让它挡住麦克风权限请求。
      audio.resume().catch(() => {});
      if (preview) {
        // Live 靠连续的媒体帧推进会话，纯接收模式下试听可能一直无声。
        const silence = audio.createMediaStreamDestination();
        const source = audio.createConstantSource();
        source.offset.value = 0;
        source.connect(silence);
        source.start();
        pc.addTrack(silence.stream.getAudioTracks()[0], silence.stream);
      } else {
        const local = await navigator.mediaDevices.getUserMedia({
          audio:{echoCancellation:true,noiseSuppression:true,autoGainControl:true},
        });
        mic = local.getAudioTracks()[0];
        if (ended) { mic.stop(); return; }
        mic.onended = () => hangup('麦克风已断开');
        pc.addTrack(mic, local);
        myVolume = meter(local);
        mute.disabled = false;
        status.textContent = '正在接通…';
      }

      pc.ontrack = ({track,streams}) => {
        if (ended) return;
        const remote = streams[0] || new MediaStream([track]);
        theirVolume = meter(remote);
        sound.srcObject = remote;
        sound.play().catch(() => {
          if (ended) return;
          if (preview) return hangup('浏览器未允许播放声音');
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
        if (pc.connectionState === 'disconnected' && !preview) status.textContent = '连接中断，正在恢复…';
      };
      events = pc.createDataChannel('oai-events');
      events.onmessage = e => receive(JSON.parse(e.data));
      events.onclose = () => { if (!ended) hangup('通话连接已断开'); };
      await pc.setLocalDescription(await pc.createOffer());
      if (ended) return;
      // 供应商一次接收整个 offer，等所有本地候选地址收集完成再发出。
      if (pc.iceGatheringState !== 'complete') await new Promise((resolve,reject) => {
        pc.onicegatheringstatechange = () => { if (pc.iceGatheringState === 'complete') resolve(); };
        controller.signal.onabort = () => reject(controller.signal.reason);
      });
      if (ended) return;
      const offer = {sdp:pc.localDescription.sdp};
      if (preview) offer.voice = $('voice-select').value;
      const response = await fetch(path, {method:'POST',headers:{'Content-Type':'application/json'},
        signal:controller.signal,body:JSON.stringify(offer)});
      if (!response.ok) throw new Error((await response.json()).error || '未能接通电话');

      // 首行提供 WebRTC 应答。继续读取，直到服务端确认结束或报告控制连接异常。
      const reader = response.body.pipeThrough(new TextDecoderStream()).getReader();
      let buffer = '';
      while (!released) {
        const {done,value} = await reader.read();
        if (done) { if (!ended) hangup('通话服务已断开'); return; }
        const lines = (buffer+value).split('\n');
        buffer = lines.pop();
        for (const line of lines) {
          const event = JSON.parse(line);
          if (event.error) throw new Error(event.error);
          if (event.closed) { finish(); return; }
          if (event.sdp && !ended) {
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
        if (preview) previewTimer = setTimeout(() => hangup(lastVoice ? '' : '没有收到试听声音，请稍后再试。'), 12000);
        else {
          clock = setInterval(() => {
            const s = Math.floor((performance.now()-began)/1000);
            $('voice-time').textContent = [Math.floor(s/60),s%60].map(n=>String(n).padStart(2,'0')).join(':');
          },1000);
        }
        animate();
      }
      if (!preview && ['session.input_transcript.delta','session.output_transcript.delta'].includes(e.type))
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
      if (preview) {
        if (lastVoice && now-lastVoice>950) { hangup(); return; }
      } else if (pc.connectionState !== 'disconnected') {
        dialog.style.setProperty('--speaking',level.toFixed(2));
        dialog.style.setProperty('--listening',mic.enabled ? myVolume().toFixed(2) : 0);
        const label = lastVoice && now-lastVoice<360 ? '正在说话' : mic.enabled ? '正在听' : '麦克风已静音';
        if (status.textContent !== label) status.textContent = label;
      }
      meterFrame = requestAnimationFrame(animate);
    }
    function renderMute(muted) {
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
      clearInterval(clock);
      clearTimeout(connectTimer);
      clearTimeout(previewTimer);
      cancelAnimationFrame(meterFrame);
      mic?.stop();
      speakers.clear();
      sound.pause();
      sound.srcObject = null;
      audio?.close();
      if (!preview) {
        mute.onclick = captions.onclick = $('voice-play').onclick = null;
      }
      if (preview) {
        previewButton.innerHTML = icon('volume-2')+'试听';
        warning.textContent = reason;
      } else {
        dialog.close();
        captionBox.replaceChildren();
        dialog.removeAttribute('style');
        if (reason) toast(reason);
      }
      if (!finalized && connected && events.readyState === 'open') {
        events.send(JSON.stringify({type:'session.close'}));
        releaseTimer = setTimeout(release,timeout);
      } else release(finalized);
    }
  }
})();
