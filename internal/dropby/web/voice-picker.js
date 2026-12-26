'use strict';

// 语言表示音色原本的口音。样音统一说同一句普通话，便于直接比较。
// 文件名与 Live 的 voice ID 相同，所有样音都随网页发布，不需要创建通话。
const voiceChoice = (() => {
  const catalog = {
    '普通话': [['bailin','女声'],['tanyang','男声']],
    '英语': [
      ['gleam','北美 · 女声'],['meridian','北美 · 男声'],['willow','爱尔兰 · 女声'],['stone','爱尔兰 · 男声'],
      ['halo','英国 · 女声'],['vesper','英国 · 男声'],['pearl','澳大利亚 · 女声'],['quartz','澳大利亚 · 女声'],
      ['ripple','澳大利亚 · 男声'],['aabha','印度 · 女声'],['beacon','菲律宾 · 男声'],
      ['delta','美国南部 · 女声'],['cinder','美国南部 · 男声'],
    ],
    '日语': [['harema','女声'],['shida','男声']],
    '韩语': [['noeul','女声'],['sandeul','男声']],
    '西班牙语': [
      ['senda','西班牙 · 女声'],['lino','西班牙 · 男声'],['calandria','阿根廷 · 女声'],
      ['compas','阿根廷 · 男声','Compás'],['hornero','阿根廷 · 男声'],
      ['luciernaga','墨西哥 · 女声','Luciérnaga'],['destello','墨西哥 · 男声'],
    ],
    '葡萄牙语': [['bossa','巴西 · 女声'],['tempo','巴西 · 男声']],
    '法语': [['brise','女声'],['sillage','男声']],
    '德语': [['nuri','女声'],['juni','女声'],['flitz','男声']],
    '阿拉伯语': [['yomna','埃及 · 女声'],['nader','埃及 · 男声']],
    '印地语': [['nira','女声']],
    '土耳其语': [['yaz','女声'],['orkun','男声']],
    '其他': [['marin','Live 原生音色']],
  };
  const voices = new Map();
  for (const [language, rows] of Object.entries(catalog)) {
    for (const [id,detail,name] of rows)
      voices.set(id,{id,language,detail,name:name || id[0].toUpperCase()+id.slice(1)});
  }

  const picker = $('voice-picker');
  const playButton = v => `<button type="button" class="voice-sample" data-voice="${v.id}" title="试听 ${v.name}" aria-label="试听 ${v.name}">${icon('play')}</button>`;
  function summary(id) {
    const v = voices.get(id || 'bailin');
    return `${v ? playButton(v) : ''}
      <button type="button" id="choose-voice" aria-haspopup="dialog" aria-controls="voice-picker">
        <span class="voice-copy"><strong>${v?.name || escapeHTML(id)}</strong>${v ? `<small>${v.language} · ${v.detail}</small>` : ''}</span>
        <span class="voice-more">换音色 ${icon('chevron-right')}</span>
      </button>`;
  }

  // 试听与勾选是两个独立动作。快速点下一条时先停止当前音频，忽略旧播放器迟到的回调。
  let playing;
  function stopSample() {
    if (!playing) return;
    const {audio,button} = playing;
    playing = null;
    audio.pause();
    button.removeAttribute('data-playing');
    button.title = '试听 '+voices.get(button.dataset.voice).name;
    button.setAttribute('aria-label',button.title);
    button.innerHTML = icon('play');
    button.parentElement.style.removeProperty('--progress');
  }

  async function listen(button) {
    const same = playing?.button === button;
    stopSample();
    const warning = button.closest('dialog').querySelector('.voice-warning');
    warning.textContent = '';
    if (same) return;
    const v = voices.get(button.dataset.voice);
    const audio = new Audio(`/voices/${v.id}.mp3`);
    playing = {audio,button};
    button.dataset.playing = '';
    button.title = '停止试听 '+v.name;
    button.setAttribute('aria-label',button.title);
    button.innerHTML = icon('square');
    audio.ontimeupdate = () => {
      if (playing?.audio === audio && audio.duration)
        button.parentElement.style.setProperty('--progress',(audio.currentTime/audio.duration*100)+'%');
    };
    audio.onended = () => { if (playing?.audio === audio) stopSample(); };
    try { await audio.play(); }
    catch {
      if (playing?.audio !== audio) return;
      stopSample();
      warning.textContent = '样音播放失败，请重新试听。';
    }
  }

  function openPicker(form) {
    stopSample();
    const friend = member(form.dataset.id);
    const field = form.elements.voice;
    const current = field.value || 'bailin';
    let chosen = current;
    const row = v => `<div class="voice-row">
      ${playButton(v)}
      <label>
        <span class="voice-copy"><strong>${v.name}</strong><small>${v.detail}</small></span>
        <span class="voice-progress" aria-hidden="true"></span>
        <input type="radio" name="voice-choice" value="${v.id}" ${v.id===current?'checked':''}>
        ${icon('check')}
      </label>
    </div>`;
    const groups = Object.entries(catalog).map(([language,rows]) =>
      `<section><h3>${language}</h3>${rows.map(([id])=>row(voices.get(id))).join('')}</section>`);
    picker.innerHTML = `<header>${avatar(friend)}
        <div class="voice-heading">
          <h2 id="voice-picker-title" tabindex="-1" autofocus>${escapeHTML(form.elements.name.value.trim() || friend.name)}的声音</h2>
          <small>免费试听 · 均为中文样音</small>
        </div>
        <button class="icon-button" id="voice-cancel" aria-label="取消选择">${icon('x')}</button>
      </header>
      <label class="voice-filter">${icon('search')}<input type="search" id="voice-search" placeholder="搜索音色、语言或口音" aria-label="搜索音色、语言或口音"></label>
      <div class="voice-list" role="radiogroup" aria-label="通话音色">
        ${groups.join('')}<p id="voice-empty" hidden>没找到匹配的音色</p>
      </div>
      <small class="voice-warning" role="alert"></small>
      <footer><span>已选 <strong id="voice-selected"></strong></span><button class="primary" id="voice-apply">完成</button></footer>`;
    $('voice-selected').textContent = voices.get(current)?.name || current;
    const list = picker.querySelector('.voice-list');
    $('voice-search').oninput = e => {
      const terms = e.target.value.trim().toLowerCase().replaceAll('中文','普通话').split(/\s+/);
      for (const section of list.querySelectorAll('section')) {
        for (const item of section.querySelectorAll('.voice-row')) {
          const v = voices.get(item.querySelector('input').value);
          const text = [v.id,v.name,v.language,v.detail].join(' ').toLowerCase();
          item.hidden = !terms.every(t => text.includes(t));
          if (item.hidden && item.contains(playing?.button || null)) stopSample();
        }
        section.hidden = !section.querySelector('.voice-row:not([hidden])');
      }
      $('voice-empty').hidden = !!list.querySelector('section:not([hidden])');
      list.scrollTop = 0;
    };
    list.onchange = e => {
      chosen = e.target.value;
      $('voice-selected').textContent = voices.get(chosen).name;
    };
    $('voice-cancel').onclick = () => picker.close();
    $('voice-apply').onclick = () => {
      // 这里只更新编辑草稿。最终保存仍走朋友资料的增量提交，取消编辑保留原音色。
      if (chosen !== current) {
        field.value = chosen;
        form.querySelector('.voice-summary').innerHTML = summary(chosen);
      }
      picker.close();
      $('choose-voice').focus({preventScroll:true});
    };
    picker.showModal();
    const checked = list.querySelector('input:checked');
    if (checked) checked.closest('.voice-row').scrollIntoView({block:'nearest'});
  }

  document.addEventListener('click', e => {
    const play = e.target.closest('.voice-sample');
    if (play) return listen(play);
    const choose = e.target.closest('#choose-voice');
    if (choose) openPicker(choose.form);
  });
  picker.addEventListener('close', () => { stopSample(); picker.replaceChildren(); });
  $('workspace-page').addEventListener('close', stopSample);
  window.addEventListener('pagehide', stopSample);

  return m => `<div class="field voice-choice">
    <span>通话音色</span>
    <input type="hidden" name="voice" value="${escapeHTML(m.voice || '')}">
    <div class="voice-summary">${summary(m.voice)}</div>
    <small class="voice-warning" role="alert"></small>
  </div>`;
})();
