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
    let channel, microphone, permission, posts = 0, onclose;
    const stream = () => {
      const source = audio.createMediaStreamDestination().stream;
      microphone = source.getAudioTracks()[0];
      return source;
    };
    navigator.mediaDevices.getUserMedia = async () => permission ? permission() : stream();
    window.RTCPeerConnection = class {
      iceGatheringState='complete';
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
      if (!String(path).endsWith('/voice')) return original(path,opts);
      posts++;
      const encoder = new TextEncoder();
      return Promise.resolve(new Response(new ReadableStream({start(ctrl) {
        ctrl.enqueue(encoder.encode('{"sdp":"answer","connect_ms":5000}\n'));
        onclose=()=>{ctrl.enqueue(encoder.encode('{"closed":true}\n'));ctrl.close();};
      }})));
    };
    await wait(()=>state.conversations?.length,'没有会话');
    const room = kind => state.conversations.find(c=>c.kind===kind);
    await openRoom(room('group').id);
    check($('start-call').hidden,'群里显示了电话');
    await openRoom(room('direct').id);
    check(!$('start-call').hidden,'私聊没有电话');
    editProfile(room('direct').member_ids[0]);
    $('voice-select').value='tanyang';
    $('profile-form').requestSubmit();
    await wait(()=>!$('profile-form'),'保存失败');
    check(member(room('direct').member_ids[0]).voice==='tanyang','音色未保存');

    // 取消授权对话时不能让迟到的麦克风继续工作，也不应启动收费请求。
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
    $('hang-up').click();
    check(!$('voice-call').open && microphone.readyState==='ended' && !$('voice-lines').textContent && posts===1,'挂断未清理或重复拨号');
  } catch(e) { error=e.stack || String(e); }
  await audio.close();
  await original('/result?error='+encodeURIComponent(error),{method:'POST'});
});
