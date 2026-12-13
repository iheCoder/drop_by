'use strict';

// 只有聊天和作品正文挂载媒体。侧栏摘要、引用、代码块和 HTML 作品预览仍走原来的路径。
const media = (() => {
  const esc = escapeHTML;
  const external = 'target="_blank" rel="noopener noreferrer"';
  const playIcon = '<span class="play-mark" aria-hidden="true"></span>';
  const room = $('messages');
  const renderer = new marked.Renderer();
  // 不让 Markdown 直接加载资源。用无 src 的占位符通过现有清洗，再检查协议和展示位置。
  renderer.image = ({ href, text }) => `<img href="${esc(href)}" title="${esc(text)}">`;
  function markdown(text) {
    return renderProse(marked.parse(text, { renderer, gfm: true, breaks: true }), ['img']);
  }
  function httpURL(s) {
    if (s?.startsWith('/') && attachmentKind(s.split(/[?#]/)[0])) return new URL(s, location.origin);
    if (!/^https?:\/\//i.test(s)) return null;
    try {
      const u = new URL(s);
      if (['http:', 'https:'].includes(u.protocol) && !u.username && !u.password) return u;
    } catch {}
    return null;
  }
  // 选句按原稿里的 UTF-16 位置定位。只读文本节点，避免克隆播放器时再次请求资源。
  function sourceText(root, range) {
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    let result = '';
    for (let node = walker.nextNode(); node; node = walker.nextNode()) {
      if (node.parentElement?.closest('.media-ui') || (range && !range.intersectsNode(node))) continue;
      const start = node === range?.startContainer ? range.startOffset : 0;
      const end = node === range?.endContainer ? range.endOffset : node.length;
      result += node.data.slice(start, end);
    }
    return result;
  }
  const rangeText = (range) =>
    sourceText(
      range.commonAncestorContainer.nodeType === 3
        ? range.commonAncestorContainer.parentElement
        : range.commonAncestorContainer,
      range
    );
  function youtube(u) {
    const host = u.hostname.replace(/^(www|m|music)\./, '');
    const parts = u.pathname.split('/');
    let id;
    if (host === 'youtu.be') id = parts[1];
    if (host === 'youtube.com' || host === 'youtube-nocookie.com') {
      if (parts[1] === 'watch') id = u.searchParams.get('v');
      else if (['embed', 'shorts', 'live'].includes(parts[1])) id = parts[2];
    }
    if (!/^[\w-]{11}$/.test(id || '')) return null;
    const t =
      u.searchParams.get('t') || u.searchParams.get('start') || new URLSearchParams(u.hash.slice(1)).get('t') || '';
    const m = t.match(/^(?:(\d+)h)?(?:(\d+)m)?(?:(\d+)s?)?$/);
    const start = m ? Number(m[1] || 0) * 3600 + Number(m[2] || 0) * 60 + Number(m[3] || 0) : 0;
    return { id, start };
  }
  function kind(u) {
    const local = u.origin === location.origin && attachmentKind(u.pathname);
    if (local) return local;
    if (youtube(u)) return 'youtube';
    const file = u.pathname;
    if (/\.(jpg|jpe?g|gif|png|webp|avif|bmp|svg)$/i.test(file)) return 'image';
    if (/\.(mp3|wav|m4a|aac|oga|ogg|flac|opus)$/i.test(file)) return 'audio';
    if (/\.(mp4|webm|m4v|ogv|mov)$/i.test(file)) return 'video';
    return '';
  }
  function label(u, title) {
    if (title && title !== u.href && title !== u.pathname && title !== u.href.replace(/\/$/, '')) return title;
    if (u.origin === location.origin && attachmentKind(u.pathname)) {
      return { image: '图片', audio: '音频', video: '视频' }[attachmentKind(u.pathname)];
    }
    let name = u.pathname.split('/').pop();
    try {
      name = decodeURIComponent(name);
    } catch {}
    return name || u.hostname;
  }

  // 缓存同一页面内的并发读取；失败时仍可以打开原站，下次主动预览可以重试。
  const previews = new Map();
  function lookup(url) {
    if (!previews.has(url)) {
      const request = post('/api/link-preview', { url })
        .catch(() => ({}))
        .then((data) => {
          if (!Object.keys(data).length) previews.delete(url);
          return data;
        });
      previews.set(url, request);
    }
    return previews.get(url);
  }
  function previewContent(u, title, data = {}) {
    const yt = youtube(u);
    const image =
      httpURL(data.image)?.href ||
      (yt ? `https://i.ytimg.com/vi/${yt.id}/hqdefault.jpg` : kind(u) === 'image' ? u.href : '');
    return `<a class="peek-body" ${external} href="${esc(u.href)}">${image ? `<img loading="lazy" alt="" src="${esc(image)}">` : ''}<span><small>${esc(u.hostname)} ${icon('external-link')}</small><strong>${esc(data.title || title || u.href)}</strong>${data.description ? `<span>${esc(data.description)}</span>` : ''}</span></a>`;
  }
  // 作品仍以原段落为阅读锚点，链接原文保留在原位，生成的控件不参与选句。
  function insert(el, cls, html) {
    const box = document.createElement('span');
    box.className = 'media-ui ' + cls;
    box.innerHTML = html;
    el.hidden = true;
    el.after(box);
    return box;
  }
  function showMedia(el, u, title, type, cover) {
    const url = esc(u.href),
      name = esc(label(u, title));
    if (type === 'audio') {
      const art = cover ? `<img src="${esc(cover)}" alt="">` : '';
      const box = insert(
        el,
        'song',
        `<button class="album" aria-label="播放 ${name}">${art}<span>${playIcon}</span></button>
    <span class="mix"><span class="songtitle"><strong>${name}</strong><time></time></span>
    <a class="credit" href="${url}" ${external}>${esc(u.hostname)} ${icon('external-link')}</a>
    <span class="wave"><span class="bars"></span><span class="bars ink"></span><input type="range" min="0" max="1" step="any" value="0" disabled aria-label="音频进度"><output hidden></output></span></span>`
      );
      box.dataset.url = u.href;
      if (player?.url === u.href) syncAudio();
    } else if (type === 'video' || type === 'youtube') {
      const yt = youtube(u);
      const poster = cover || (yt ? `https://i.ytimg.com/vi/${yt.id}/hqdefault.jpg` : '');
      const screen = yt
        ? `<button data-watch aria-label="播放 YouTube 视频"><img loading="lazy" src="${esc(poster)}" alt=""><b>${playIcon}</b><small>YouTube</small></button>`
        : `<video controls playsinline preload="none" ${poster ? `poster="${esc(poster)}"` : ''} src="${url}"></video>`;
      const caption = yt && (!title || title === u.href) ? 'YouTube' : name;
      const box = insert(
        el,
        'film',
        `<span class="screen">${screen}</span><span class="film-row"><a href="${url}" ${external}>${caption} ${icon('external-link')}</a><small>${yt?.start ? fmt(yt.start) : esc(u.hostname)}</small></span>`
      );
      if (!yt) visible.observe(box.querySelector('video'));
      else if (caption === 'YouTube') visible.observe(box);
    } else if (type === 'image') {
      const shot = `<button data-photo aria-label="查看大图 · ${name}"><img loading="lazy" src="${url}" alt="${name}"></button>`;
      // 同一段落里相邻的图片自然组成图集；遇到说明文字就另起一组。
      let prev = el.previousSibling;
      const gap = [];
      while (prev && (prev.nodeName === 'BR' || (prev.nodeType === 3 && !prev.textContent.trim()))) {
        gap.push(prev);
        prev = prev.previousSibling;
      }
      const group = prev?.classList?.contains('frames') ? prev : null;
      const box = insert(el, 'frames', shot);
      if (el.matches('a') && httpURL(el.href) && el.querySelector('img'))
        box.firstElementChild.dataset.source = el.href;
      if (group) {
        for (const node of gap) if (node.nodeName === 'BR') node.hidden = true;
        group.append(box.firstElementChild);
        group.classList.toggle('three', group.childElementCount === 3);
        group.classList.toggle('grid', group.childElementCount !== 3);
        box.replaceWith(group);
      }
    } else {
      const box = insert(el, 'whole-page', previewContent(u, title));
      visible.observe(box);
    }
  }
  // 离屏的历史网页不会全部发请求；识别没有扩展名的原始媒体地址时复用同一套展示。
  const visible = new IntersectionObserver((entries) => {
    for (const { target: box, isIntersecting } of entries) {
      if (!isIntersecting) continue;
      visible.unobserve(box);
      if (!box.isConnected) continue;
      if (box.tagName === 'VIDEO') {
        box.preload = 'metadata';
        continue;
      }
      const a = box.querySelector('a'),
        u = new URL(a.href);
      lookup(u.href).then((data) => {
        if (!box.isConnected) return;
        if (box.matches('.film')) {
          if (data.title) a.innerHTML = esc(data.title) + ' ' + icon('external-link');
          return;
        }
        const original = box.previousElementSibling;
        const title = original?.textContent.trim();
        if (data.kind && original) {
          box.remove();
          showMedia(original, u, title, data.kind);
        } else if (data.title || data.description || data.image) {
          box.innerHTML = previewContent(u, title, data);
        }
      });
    }
  });
  function mount(body) {
    if (!body || body.dataset.mounted) return;
    body.dataset.mounted = 'true';
    // Markdown 自动识别完整网址，站内相对地址需要在解析后补上同样的链接节点。
    // 仅处理独立文本行，保留代码、普通段落里的路径及作者已经写好的链接。
    for (const parent of body.querySelectorAll('p,li')) {
      for (const node of [...parent.childNodes]) {
        if (node.nodeType !== Node.TEXT_NODE) continue;
        const path = node.data.trim();
        const u = path.startsWith('/') && httpURL(path);
        if (!u) continue;
        const link = document.createElement('a');
        link.href = u.href;
        link.textContent = path;
        node.replaceWith(link);
      }
    }
    for (const el of body.querySelectorAll('a[href],img')) {
      if (el.closest('.media-ui,pre,code')) continue;
      const u = httpURL(el.getAttribute('href'));
      // 工作区导出的下载链接不参与网页预览或媒体嗅探，也不预取大文件。
      if (u?.origin === location.origin && attachmentKind(u.pathname) === 'file') {
        if (el.tagName === 'IMG') {
          const link = document.createElement('a');
          link.href = u.href;
          link.textContent = el.title || '下载文件';
          el.replaceWith(link);
          link.download = '';
        } else {
          el.removeAttribute('target');
          el.download = '';
        }
        continue;
      }
      if (el.tagName === 'IMG') {
        if (el.closest('a[hidden]')) continue;
        if (!u) {
          el.replaceWith(el.title);
          continue;
        }
        const a = el.closest('a');
        showMedia(a || el, u, el.title, (u.origin === location.origin && attachmentKind(u.pathname)) || 'image');
        continue;
      }
      if (!u) continue;
      const title = el.textContent.trim() || el.querySelector('img')?.title || '';
      const cover = httpURL(el.querySelector('img')?.getAttribute('href'))?.href;
      const type = kind(u);
      // 一行中的引用维持阅读流。独占段落的网页才会展开整张卡，独占一行的媒体可前后接说明。
      const alone = el.parentElement.matches('p,li') && el.parentElement.childNodes.length === 1;
      function lineEnd(node, side) {
        while (node?.nodeType === 3 && !node.textContent.trim()) node = node[side];
        return !node || node.nodeName === 'BR';
      }
      const line =
        el.parentElement.matches('p,li') &&
        lineEnd(el.previousSibling, 'previousSibling') &&
        lineEnd(el.nextSibling, 'nextSibling');
      if (cover && !type) continue;
      const seek = youtube(u)?.start || Number(u.hash.match(/^#t=(\d+(?:\.\d+)?)$/)?.[1]);
      if (seek >= 0 && /^\d+(?::\d+){1,2}$/.test(title)) {
        el.dataset.seek = String(seek);
        continue;
      }
      if (alone || (type && line)) showMedia(el, u, title, type, cover);
      else el.dataset.peek = u.href;
    }
    scheduleSync();
  }
  // 新消息不能重挂正在播放的 iframe。比较未增强的原始标记，消息变化、卡片更新和翻页
  // 仍采用本次渲染结果；只在旧位置保留完全相同的媒体消息，其他兄弟节点照常替换。
  const originals = new WeakMap();
  function renderThread(html) {
    const template = document.createElement('template');
    template.innerHTML = html;
    const keep = new Set(),
      existing = [...room.children];
    let pending = document.createDocumentFragment();
    for (const next of [...template.content.children]) {
      const old = next.id ? $(next.id) : null;
      if (next.querySelector('.markdown :is(img,a[href]),.inline-artifact')) {
        const key = next.innerHTML;
        if (old && old.parentElement === room && originals.get(old) === key && old.querySelector('.media-ui,.inline-artifact')) {
          old.className = next.className;
          keep.add(old);
          old.before(pending);
          continue;
        }
        // 头像、引用、时间标签等有变化时，更新周围的消息内容。iframe 必须一直
        // 挂在文档里，移走再放回也会丢失输入中的草稿和焦点。
        const live = old?.querySelector('.message-artifacts:has(.inline-artifact)');
        const fresh = next.querySelector('.message-artifacts:has(.inline-artifact)');
        if (live && fresh && old.parentElement === room) {
          old.className = next.className;
          old.firstElementChild.replaceWith(next.firstElementChild);
          while (live.previousSibling) live.previousSibling.remove();
          while (fresh.parentElement.firstChild !== fresh) live.before(fresh.parentElement.firstChild);
          originals.set(old, key);
          keep.add(old);
          old.before(pending);
          continue;
        }
        originals.set(next, key);
      }
      pending.append(next);
    }
    // 新增和旧节点按顺序合并，用原节点快照标记需要清除的内容。
    for (const node of existing)
      if (!keep.has(node)) {
        node.querySelectorAll('.whole-page,.film,video').forEach((el) => visible.unobserve(el));
        node.remove();
      }
    room.append(pending);
    for (const body of room.querySelectorAll('.markdown:not([data-mounted])')) mount(body);
    hidePeek();
    scheduleSync();
  }

  document.body.insertAdjacentHTML(
    'beforeend',
    `
 <section id="dock" hidden><button data-toggle aria-label="暂停音乐">${playIcon}</button><button id="locate" title="回到音频出处"><strong></strong><small></small></button><button id="stop-song" aria-label="关闭播放">${icon('x')}</button></section>
 <div id="linkpeek" hidden></div>
 <dialog id="loupe" aria-label="浏览图片"><button id="exit-photo" aria-label="关闭大图">${icon('x')}</button>
 <div id="frame"><img alt=""></div>
 <button id="back-photo" aria-label="上一张">${icon('chevron-right')}</button><button id="next-photo" aria-label="下一张">${icon('chevron-right')}</button>
 <footer><span></span><button id="zoom"></button><a target="_blank" rel="noopener">来源 ${icon('external-link')}</a></footer></dialog>`
  );
  const dock = $('dock'),
    peek = $('linkpeek'),
    loupe = $('loupe');

  // 播放器属于页面。聊天切换、页内阅读与消息追加只更新控制器，不复制音源。
  const sound = new Audio();
  let player, frameRequest;
  function fmt(t) {
    return Math.floor(t / 60) + ':' + String(Math.floor(t % 60)).padStart(2, '0');
  }
  function scheduleSync() {
    if (!frameRequest)
      frameRequest = requestAnimationFrame(() => {
        frameRequest = null;
        syncAudio();
      });
  }
  function syncAudio() {
    let shown = false;
    const duration = Number.isFinite(sound.duration) ? sound.duration : 0;
    const at = sound.currentTime || 0;
    for (const el of document.querySelectorAll('.song')) {
      const current = el.dataset.url === player?.url;
      const playing = current && !sound.paused;
      const input = el.querySelector('input');
      el.classList.toggle('playing', playing);
      el.querySelector('button').setAttribute(
        'aria-label',
        (playing ? '暂停 ' : '播放 ') + el.querySelector('strong').textContent
      );
      input.disabled = !current || !duration;
      input.value = current && duration ? at / duration : 0;
      el.querySelector('time').textContent = current ? fmt(at) + (duration ? ' / ' + fmt(duration) : '') : '';
      el.querySelector('.ink').style.clipPath = 'inset(0 ' + (100 - 100 * input.value) + '% 0 0)';
      if (!current) continue;
      if (player.bars && !el.classList.contains('decoded')) {
        for (const bar of el.querySelectorAll('.bars')) bar.innerHTML = player.bars;
        el.classList.add('decoded');
      }
      const port = el.closest('#chat-body,#panel-content');
      if (!port || el.closest('[inert]')) continue;
      const rect = el.getBoundingClientRect(),
        bounds = port.getBoundingClientRect();
      if (rect.height && Math.min(bounds.bottom, rect.bottom) - Math.max(bounds.top, rect.top) > rect.height * 0.55)
        shown = true;
    }
    dock.hidden = !player || shown;
    if (!player) return;
    dock.querySelector('strong').textContent = player.title;
    dock.querySelector('small').textContent = (sound.paused ? '已暂停 · ' : '') + fmt(at);
    dock.querySelector('[data-toggle]').classList.toggle('playing', !sound.paused);
    dock.querySelector('[data-toggle]').setAttribute('aria-label', sound.paused ? '播放' : '暂停');
    dock.style.setProperty('--p', (duration ? (100 * at) / duration : 0) + '%');
  }
  for (const ev of ['play', 'pause', 'timeupdate', 'loadedmetadata', 'seeked', 'ended'])
    sound.addEventListener(ev, () => {
      if (ev === 'ended') player = null;
      scheduleSync();
    });
  sound.addEventListener('error', () => {
    if (!player) return;
    player = null;
    toast('这段音频无法直接播放，可以点来源链接打开。');
    syncAudio();
  });
  // 解码只用于绘制波形。跨域不允许读取、直播或大文件继续使用可拖动的普通进度条。
  sound.addEventListener('loadedmetadata', async () => {
    const track = player;
    if (!track || !Number.isFinite(sound.duration) || sound.duration > 600 || !window.OfflineAudioContext) return;
    const signal = track.controller.signal;
    try {
      const response = await fetch(track.url, { signal, credentials: 'omit', referrerPolicy: 'no-referrer' });
      const size = Number(response.headers.get('content-length'));
      if (!response.ok || !size || size > 16 * 1024 * 1024) {
        await response.body?.cancel();
        return;
      }
      const ctx = new OfflineAudioContext(1, 1, 11025);
      const audio = await ctx.decodeAudioData(await response.arrayBuffer());
      if (player !== track) return;
      const samples = audio.getChannelData(0),
        levels = [];
      const step = Math.ceil(samples.length / 96);
      for (let i = 0; i < samples.length; i += step) {
        let sum = 0;
        for (let j = i; j < Math.min(samples.length, i + step); j++) sum += samples[j] ** 2;
        levels.push(Math.sqrt(sum / step));
      }
      const max = Math.max(...levels, 0.001);
      track.bars = levels.map((v) => `<i style="height:${Math.max(8, (100 * v) / max)}%"></i>`).join('');
      scheduleSync();
    } catch {
      /* 浏览器可以播放却不一定允许读取音频内容。 */
    }
  });
  function pauseYouTube() {
    for (const frame of document.querySelectorAll('.film iframe')) {
      frame.contentWindow?.postMessage(
        JSON.stringify({ event: 'command', func: 'pauseVideo', args: [] }),
        'https://www.youtube.com'
      );
    }
  }
  function toggleSong(el) {
    if (el && el.dataset.url !== player?.url) {
      player?.controller.abort();
      const msg = el.closest('.message');
      player = {
        url: el.dataset.url,
        title: el.querySelector('strong').textContent,
        room: selected,
        message: msg?.dataset.messageId,
        artifact: msg ? null : { id: activePage.id, version: activePage.version },
        controller: new AbortController(),
      };
      sound.src = player.url;
    } else if (!sound.paused) {
      sound.pause();
      return;
    }
    pauseYouTube();
    sound.play().catch((e) => {
      if (e.name !== 'AbortError' && player) toast('音频暂时不能播放，可以点来源链接打开。');
    });
  }
  $('stop-song').onclick = () => {
    player?.controller.abort();
    player = null;
    sound.pause();
    sound.removeAttribute('src');
    sound.load();
    syncAudio();
  };
  $('locate').onclick = async () => {
    const origin = player;
    if (!origin) return;
    if (panelView) closePanel();
    // 等待来源群时可能已经从搜索跳到别处。只有这次切换成功才继续定位。
    if (selected !== origin.room && !await openRoom(origin.room)) return;
    if (origin.message) await jumpToMessage(origin.message);
    else {
      await openArtifact(origin.artifact.id, origin.artifact.version, $('show-artifacts'));
      await move?.finished;
      if (activePage?.id !== origin.artifact.id) return;
      if (activePage.format === 'html') selectArtifactTab('reading');
      const target = [...$('panel-content').querySelectorAll('.song')].find((el) => el.dataset.url === origin.url);
      target?.scrollIntoView({ block: 'center' });
    }
  };
  document.addEventListener('input', (e) => {
    if (e.target.matches('.wave input') && Number.isFinite(sound.duration))
      sound.currentTime = Number(e.target.value) * sound.duration;
  });
  document.addEventListener('pointermove', (e) => {
    if (!e.target.matches('.wave input:enabled')) return;
    const r = e.target.getBoundingClientRect(),
      out = e.target.nextElementSibling;
    const f = Math.max(0, Math.min(1, (e.clientX - r.left) / r.width));
    out.hidden = false;
    out.style.left = 100 * f + '%';
    out.textContent = fmt(f * sound.duration);
  });
  document.addEventListener('pointerout', (e) => {
    if (e.target.matches('.wave input')) e.target.nextElementSibling.hidden = true;
  });
  for (const port of [$('chat-body'), $('panel-content')])
    port.addEventListener(
      'scroll',
      () => {
        hidePeek();
        scheduleSync();
      },
      { passive: true }
    );
  new ResizeObserver(scheduleSync).observe($('inspector'));
  window.addEventListener('resize', scheduleSync);

  function watch(box, url = new URL(box.querySelector('a').href)) {
    const { id, start } = youtube(url);
    sound.pause();
    pauseYouTube();
    const iframe = document.createElement('iframe');
    iframe.allow = 'autoplay; encrypted-media; picture-in-picture; fullscreen';
    iframe.allowFullscreen = true;
    iframe.referrerPolicy = 'strict-origin-when-cross-origin';
    iframe.title = 'YouTube';
    iframe.src = `https://www.youtube.com/embed/${id}?autoplay=1&playsinline=1&enablejsapi=1&origin=${encodeURIComponent(location.origin)}&start=${start}`;
    box.querySelector('.screen').replaceChildren(iframe);
    box.querySelector('.film-row small').textContent = 'YouTube';
    box.querySelector('.film-row a').title = '在 YouTube 打开原视频';
  }
  // 悬停与触屏预览使用同一份摘要。鼠标已经移到别处时，不让旧请求重新铺开浮卡。
  let previewTimer, anchor;
  function hidePeek() {
    clearTimeout(previewTimer);
    peek.hidden = true;
    anchor = null;
  }
  function scheduleHide() {
    clearTimeout(previewTimer);
    previewTimer = setTimeout(hidePeek, 220);
  }
  function showPeek(a) {
    hidePeek();
    anchor = a;
    const u = new URL(a.href);
    function paint(data) {
      if (anchor !== a || !a.isConnected) return;
      peek.innerHTML = previewContent(u, a.textContent.trim(), data);
      peek.hidden = false;
      const r = a.getBoundingClientRect(),
        h = peek.offsetHeight;
      peek.style.left =
        Math.max(10, Math.min(innerWidth - peek.offsetWidth - 10, r.left + r.width / 2 - peek.offsetWidth / 2)) + 'px';
      peek.style.top =
        Math.max(10, r.top > h + 18 ? r.top - h - 9 : Math.min(innerHeight - h - 10, r.bottom + 9)) + 'px';
    }
    paint({});
    if (u.origin !== location.origin || !attachmentKind(u.pathname)) lookup(u.href).then(paint);
  }

  peek.onpointerenter = () => clearTimeout(previewTimer);
  peek.onpointerleave = scheduleHide;
  document.addEventListener('pointerover', (e) => {
    const a = e.target.closest('[data-peek]');
    if (!a || e.pointerType === 'touch' || a.contains(e.relatedTarget)) return;
    clearTimeout(previewTimer);
    previewTimer = setTimeout(() => showPeek(a), 320);
  });
  document.addEventListener('pointerout', (e) => {
    const a = e.target.closest('[data-peek]');
    if (a && !a.contains(e.relatedTarget)) scheduleHide();
  });
  document.addEventListener('focusin', (e) => {
    if (e.target.matches('[data-peek]:focus-visible')) showPeek(e.target);
    else if (!peek.contains(e.target)) hidePeek();
  });
  document.addEventListener('pointerdown', (e) => {
    if (!peek.contains(e.target) && !e.target.closest('[data-peek]')) hidePeek();
  });
  window.addEventListener('resize', hidePeek);
  let batch, index, swipeX;
  function zoom(on) {
    $('frame').classList.toggle('large', on);
    $('zoom').textContent = on ? '适应窗口' : '放大';
    if (on) {
      $('frame').scrollLeft = ($('frame').scrollWidth - $('frame').clientWidth) / 2;
      $('frame').scrollTop = ($('frame').scrollHeight - $('frame').clientHeight) / 2;
    }
  }
  function slide(dir) {
    index = (index + dir + batch.length) % batch.length;
    const n = batch[index],
      img = $('frame').firstElementChild;
    img.src = n.src;
    img.alt = n.alt;
    loupe.querySelector('footer span').textContent =
      (batch.length > 1 ? index + 1 + ' / ' + batch.length + '　' : '') + img.alt;
    loupe.querySelector('a').href = n.parentElement.dataset.source || n.src;
    $('back-photo').hidden = $('next-photo').hidden = batch.length === 1;
    zoom(false);
  }
  $('next-photo').onclick = () => slide(1);
  $('back-photo').onclick = () => slide(-1);
  $('exit-photo').onclick = () => loupe.close();
  $('frame').onclick = $('zoom').onclick = () => zoom(!$('frame').classList.contains('large'));
  $('frame').ontouchstart = (e) => (swipeX = e.touches[0].clientX);
  $('frame').ontouchend = (e) => {
    const shift = swipeX - e.changedTouches[0].clientX;
    if (Math.abs(shift) > 50 && !$('frame').classList.contains('large')) slide(Math.sign(shift));
  };
  window.addEventListener(
    'keydown',
    (e) => {
      if (e.key === 'Escape' && !peek.hidden) {
        hidePeek();
        e.stopImmediatePropagation();
      }
      if (!loupe.open) return;
      e.stopImmediatePropagation();
      if (e.key === 'ArrowLeft') slide(-1);
      if (e.key === 'ArrowRight') slide(1);
    },
    true
  );
  document.addEventListener('click', (e) => {
    const b = e.target.closest('button,a');
    if (!b) return;
    if (b.matches('[data-toggle],.album,[data-photo],[data-watch]')) e.preventDefault();
    if (b.dataset.peek && matchMedia('(hover:none)').matches) {
      e.preventDefault();
      showPeek(b);
    }
    if (b.matches('[data-toggle],.album')) toggleSong(b.closest('.song'));
    if (b.matches('[data-photo]')) {
      batch = [...b.closest('.frames').querySelectorAll('img')];
      index = batch.indexOf(b.querySelector('img'));
      slide(0);
      loupe.showModal();
    }
    if (b.matches('[data-watch]')) watch(b.closest('.film'));
    if (b.matches('a[data-seek]')) {
      const u = new URL(b.href);
      const box = [...b.closest('.markdown').querySelectorAll('.film')].find((el) => {
        const target = new URL(el.querySelector('a').href);
        return youtube(u) ? youtube(target)?.id === youtube(u).id : target.href.split('#')[0] === u.href.split('#')[0];
      });
      if (!box) return;
      e.preventDefault();
      if (youtube(u)) watch(box, u);
      else {
        const v = box.querySelector('video');
        v.currentTime = Number(b.dataset.seek);
        v.play().catch(() => toast('无法播放这段视频，可点来源链接打开。'));
      }
      box.scrollIntoView({
        block: 'center',
        behavior: matchMedia('(prefers-reduced-motion:reduce)').matches ? 'auto' : 'smooth',
      });
    }
  });
  // 图片失效时保留文字和访问原文件的入口，播放器失败时也不替换原始地址。
  document.addEventListener(
    'error',
    (e) => {
      const el = e.target;
      if (!(el instanceof Element)) return;
      if (el.matches('.media-ui img,#linkpeek img')) {
        if (el.closest('.frames')) {
          const a = document.createElement('a');
          a.href = el.src;
          a.target = '_blank';
          a.rel = 'noopener noreferrer';
          a.textContent = el.alt + ' · 打开原图';
          el.parentElement.replaceWith(a);
        } else el.remove();
      }
      if (el.matches('.film video')) el.closest('.film').querySelector('small').textContent = '无法播放，可打开原站';
    },
    true
  );
  return { markdown, renderThread, mount, sourceText, rangeText };
})();
