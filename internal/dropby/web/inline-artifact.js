'use strict';

// 消息只带原有作品的标识。直到接近聊天视口才请求 HTML，普通卡片永远不走这条路径。
function inlineArtifact(a) {
  return `<div class="inline-artifact" data-room="${escapeHTML(selected)}" data-id="${escapeHTML(a.id)}" data-version="${a.version}">
    <button type="button" class="inline-open" data-action="artifact" data-id="${escapeHTML(a.id)}" data-version="${a.version}"
      aria-label="打开完整作品 · ${escapeHTML(a.title)}" title="打开完整作品">${readerIcon('arrows-out-simple')}</button>
    <span class="inline-title" aria-hidden="true">${escapeHTML(a.title)}</span>
  </div>`;
}

const inlineFrames = new Map();
function mountInline(box) {
  const {id,version} = box.dataset, room = selected, instance = chosenSlot(room,id);
  const frame = document.createElement('iframe');
  frame.title = box.querySelector('.inline-title').textContent;
  // 保留原生表单及其 submit 事件（例如按回车添加一项），页面仍以独立来源运行。
  frame.setAttribute('sandbox','allow-scripts allow-forms');
  frame.src = appPreviewURL({id,version}) + '&inline=1';
  inlineFrames.set(frame, {room,id,version:Number(version),instance});
  box.append(frame);
}
function releaseInline(frame) {
  inlineFrames.delete(frame);
  if (hoveredInline === frame) leaveInline();
  frame.remove();
}

const inlineVisibility = new IntersectionObserver(entries => {
  for (const {target:box, isIntersecting} of entries) {
    if (!box.isConnected || box.dataset.room !== selected) continue;
    const frame = box.querySelector('iframe');
    if (!frame && isIntersecting) mountInline(box);
    // 屏幕外仅释放路过的网页。用户已在操作的页面可能有尚未提交的输入或游戏进度。
    if (frame && !isIntersecting && !frame.hasAttribute('data-used') && document.activeElement !== frame) {
      releaseInline(frame);
    }
  }
}, {root:$('chat-body'), rootMargin:'50% 0px'});

// 新消息、版本更新和存档切换都从这里对齐。只有实际换版或换局才重建已有的网页。
function refreshInlineApps(latest = new Map(roomData.artifacts.map(a => [a.id,a]))) {
  inlineVisibility.disconnect();
  for (const [frame,key] of inlineFrames) {
    if (!frame.isConnected || key.room !== selected || key.instance !== chosenSlot(key.room,key.id)) releaseInline(frame);
  }
  for (const box of $('messages').querySelectorAll('.inline-artifact')) {
    if (box.dataset.room !== selected) continue;
    const a = latest.get(box.dataset.id);
    if (a && a.version !== Number(box.dataset.version)) {
      const frame = box.querySelector('iframe');
      if (frame) releaseInline(frame);
      if (a.format !== 'html') {
        box.outerHTML = artifactCard(a);
        continue;
      }
      box.dataset.version = a.version;
      const open = box.querySelector('.inline-open');
      open.dataset.version = a.version;
      open.ariaLabel = '打开完整作品 · ' + a.title;
      box.querySelector('.inline-title').textContent = a.title;
    }
    inlineVisibility.observe(box);
  }
}
function syncInlineApps(key) {
  for (const [frame,app] of inlineFrames) {
    if (key?.id && (key.id !== app.id || key.room !== app.room || key.instance !== app.instance)) continue;
    frame.contentWindow?.postMessage('dropby-sync','*');
  }
}

// 只代理这条消息所指作品的存档接口，不能由网页传入网址、聊天或身份。
// 保留 HTTP 状态码，因并发写入产生的冲突与完整阅读器走相同的重读流程。
async function inlineRequest(app, payload, port) {
  try {
    // 地址在最后写入，避免网页传入大小写不同的同名 JSON 字段覆盖它。
    const args = {...payload};
    for (const k of Object.keys(args)) if (Object.hasOwn(app,k.toLowerCase())) delete args[k];
    const body = JSON.stringify({...args, ...app});
    const reply = await fetch(appEndpoint(app.id), {
      method:'POST', headers:{'Content-Type':'application/json'}, body,
      keepalive:new Blob([body]).size < 64000
    });
    port.postMessage({status:reply.status,data:await reply.json()});
  } catch (error) {
    port.postMessage({status:503,data:{error:error.message}});
  } finally { port.close(); }
}

// 跨窗口移动时浏览器可能只派发目标窗口的移动事件。鼠标回到聊天时恢复
// CSS 悬停，移向展开按钮时由按钮所在的容器接续，避免逐帧传递鼠标位置。
let hoveredInline;
function leaveInline() {
  if (!hoveredInline) return;
  hoveredInline.parentElement?.classList.remove('inline-hover');
  hoveredInline.contentWindow?.postMessage('dropby-leave','*');
  hoveredInline = null;
}
document.addEventListener('pointermove',leaveInline,true);
window.addEventListener('blur',leaveInline);

window.addEventListener('message', event => {
  const {type,height,payload} = event.data || {};
  if (!['dropby-size','dropby-used','dropby-request','dropby-hover'].includes(type)) return;
  for (const [frame,app] of inlineFrames) {
    if (!frame.isConnected || event.source !== frame.contentWindow) continue;
    if (type === 'dropby-request' && event.ports[0]) void inlineRequest(app,payload,event.ports[0]);
    if (type === 'dropby-used') frame.setAttribute('data-used','');
    if (type === 'dropby-hover') {
      leaveInline();
      hoveredInline = frame;
      frame.parentElement.classList.add('inline-hover');
    }
    if (type === 'dropby-size' && Number.isFinite(height) && height > 0) {
      const chat = $('chat-body'), box = frame.parentElement;
      const bottom = chat.scrollHeight - chat.clientHeight - chat.scrollTop < 2;
      box.style.setProperty('--inline-height',Math.ceil(height)+'px');
      box.classList.add('inline-ready');
      if (bottom) chat.scrollTop = chat.scrollHeight;
    }
    return;
  }
});
