'use strict';

// 透明画布留在阅读器这一侧，命中检测交给实际网页。只在引用时生成带编号的静态图。
function elementPath(el) {
  const path = [];
  while (el && el.localName !== 'html') {
    if (el.id) {
      path.unshift('#' + CSS.escape(el.id));
      break;
    }
    let n = 1;
    for (let p = el.previousElementSibling; p; p = p.previousElementSibling) if (p.localName === el.localName) n++;
    path.unshift(el.localName + ':nth-of-type(' + n + ')');
    el = el.parentElement;
  }
  return path.join(' > ') || 'html';
}
function inkBounds(points) {
  let left = Infinity,
    top = Infinity,
    right = -Infinity,
    bottom = -Infinity;
  for (const [x, y] of points) {
    left = Math.min(left, x);
    top = Math.min(top, y);
    right = Math.max(right, x);
    bottom = Math.max(bottom, y);
  }
  return { x: left, y: top, w: right - left, h: bottom - top };
}
function markShape(note, doc) {
  const el = doc.querySelector(note.selector);
  if (!el) return null;
  const r = el.getBoundingClientRect();
  if (!r.width || !r.height) return null;
  if (!note.path) return { x: r.x, y: r.y, w: r.width, h: r.height };
  const points = note.path.map(([x, y]) => [r.left + x * r.width, r.top + y * r.height]);
  return { ...inkBounds(points), points };
}
function markLine(ctx, shape) {
  ctx.beginPath();
  if (shape.points) {
    for (const [x, y] of shape.points) ctx.lineTo(x, y);
  } else ctx.roundRect(shape.x - 3, shape.y - 3, shape.w + 6, shape.h + 6, 9);
  ctx.lineJoin = 'round';
  ctx.lineCap = 'round';
  ctx.lineWidth = 5;
  ctx.strokeStyle = '#fffaf3';
  ctx.stroke();
  ctx.lineWidth = 2.7;
  ctx.strokeStyle = '#df462b';
  ctx.stroke();
}
function startMarking() {
  if (webMarks) return;
  const viewport = $('artifact-preview-pane'),
    frame = viewport.querySelector('iframe');
  const doc = frame.contentDocument,
    win = frame.contentWindow;
  if (!doc?.body) return toast('当前页面无法定位元素，请回到作品原页。');
  const page = activePage,
    ref = artifactQuoteDraft;
  clearPickedPassage();
  const notes =
    ref?.artifact_id === page.id && ref.version === page.version && ref.snapshot ? [...ref.snapshot.notes] : [];
  let stroke,
    hover,
    busy = false;
  shell.classList.add('marking');
  viewport.insertAdjacentHTML(
    'beforeend',
    `<div id="web-ink"><canvas></canvas></div>
    <div id="mark-dock"><button aria-label="退出标注">${readerIcon('x')}</button><span></span>
    <button aria-label="撤销标注">${readerIcon('arrow-bend-up-left')}</button><button>引用到聊天</button></div>`
  );
  const ink = $('web-ink'),
    canvas = ink.querySelector('canvas'),
    dock = $('mark-dock');
  const [cancel, undo, carry] = dock.querySelectorAll('button');
  const observer = new ResizeObserver(draw);
  const task = (webMarks = {
    stop() {
      observer.disconnect();
      win.removeEventListener('scroll', draw, true);
      ink.remove();
      dock.remove();
      webMarks = null;
      shell.classList.remove('marking');
      if (editSession) syncArtifact();
    },
  });
  observer.observe(viewport);
  observer.observe(doc.body);
  win.addEventListener('scroll', draw, true);
  cancel.onclick = task.stop;
  undo.onclick = () => {
    notes.pop();
    draw();
  };
  function draw() {
    const w = ink.clientWidth,
      h = ink.clientHeight;
    if (!w || !h) return;
    if (canvas.width !== w * 2 || canvas.height !== h * 2) {
      canvas.width = w * 2;
      canvas.height = h * 2;
    }
    const ctx = canvas.getContext('2d');
    ctx.setTransform(2, 0, 0, 2, 0, 0);
    ctx.clearRect(0, 0, w, h);
    if (hover && !stroke) {
      const r = hover.getBoundingClientRect();
      ctx.fillStyle = '#58ccca26';
      ctx.fillRect(r.x, r.y, r.width, r.height);
      ctx.strokeStyle = '#39aba8';
      ctx.strokeRect(r.x, r.y, r.width, r.height);
    }
    ink.querySelectorAll('button').forEach((b) => b.remove());
    notes.forEach((note, i) => {
      const b = markShape(note, doc);
      if (!b) return;
      markLine(ctx, b);
      const pin = document.createElement('button');
      pin.textContent = i + 1;
      pin.title = pin.ariaLabel = '移除标注 ' + (i + 1);
      pin.style.left = Math.min(w - 16, b.x + b.w) + 'px';
      pin.style.top = Math.max(b.y, 16 - win.scrollY) + 'px';
      pin.disabled = busy;
      pin.onclick = () => {
        notes.splice(i, 1);
        draw();
      };
      ink.append(pin);
    });
    if (stroke) markLine(ctx, { points: stroke });
    dock.querySelector('span').textContent = notes.length
      ? '已标注 ' + notes.length + ' 处'
      : matchMedia('(hover:none)').matches
        ? '单指画 · 双指滑'
        : '点选或画圈';
    carry.disabled = undo.disabled = busy || !notes.length;
  }
  function target(x, y) {
    const el = doc.elementFromPoint(x, y);
    return el?.closest('button,a,figure img,video,iframe,svg,h1,h2,h3,h4,h5,h6,p,li,label') || el;
  }
  function coords(e) {
    const r = ink.getBoundingClientRect();
    return [e.clientX - r.x, e.clientY - r.y];
  }
  // 单指或鼠标画圈，双指及滚轮滚动。标注以元素为锚，重新排版时随元素移动。
  const pointers = new Map();
  ink.onwheel = (e) => {
    e.preventDefault();
    if (!busy) win.scrollBy(e.deltaX, e.deltaY);
  };
  canvas.onpointerdown = (e) => {
    if (busy || e.button !== 0) return;
    canvas.setPointerCapture(e.pointerId);
    const p = coords(e);
    pointers.set(e.pointerId, p);
    stroke = pointers.size === 1 ? [p] : null;
    hover = null;
    draw();
  };
  canvas.onpointermove = (e) => {
    if (busy) return;
    const p = coords(e),
      old = pointers.get(e.pointerId);
    if (old) {
      pointers.set(e.pointerId, p);
      if (pointers.size > 1) win.scrollBy((old[0] - p[0]) / 2, (old[1] - p[1]) / 2);
      else stroke?.push(p);
    } else hover = target(...p);
    draw();
  };
  canvas.onpointerleave = () => {
    hover = null;
    draw();
  };
  canvas.onpointercancel = (e) => {
    pointers.delete(e.pointerId);
    stroke = null;
    draw();
  };
  canvas.onpointerup = (e) => {
    pointers.delete(e.pointerId);
    if (!stroke) return;
    stroke.push(coords(e));
    const b = inkBounds(stroke),
      el = target(b.x + b.w / 2, b.y + b.h / 2),
      r = el?.getBoundingClientRect();
    if (r?.width && r.height) {
      const label =
        el.getAttribute('aria-label') ||
        el.getAttribute('alt') ||
        el.getAttribute('title') ||
        [...el.childNodes]
          .filter((n) => n.nodeType === 3)
          .map((n) => n.textContent)
          .join(' ')
          .trim();
      const note = { selector: elementPath(el), label };
      if (Math.hypot(b.w, b.h) > 7) note.path = stroke.map(([x, y]) => [(x - r.x) / r.width, (y - r.y) / r.height]);
      notes.push(note);
    }
    stroke = null;
    draw();
  };
  carry.onclick = async () => {
    busy = true;
    carry.textContent = '生成中…';
    draw();
    try {
      const q = await captureMarks(doc, page, notes);
      if (webMarks !== task) return;
      artifactQuoteDraft = q;
      task.stop();
      quoteInPlace();
    } catch (e) {
      toast(e.message);
    } finally {
      busy = false;
      carry.textContent = '引用到聊天';
      draw();
    }
  };
  draw();
}

async function captureMarks(doc, page, notes) {
  await readerLibrary('html2canvas-pro');
  const win = doc.defaultView,
    root = doc.documentElement;
  const shapes = notes.map((n) => markShape(n, doc));
  if (shapes.some((b) => !b)) throw new Error('页面内容已变化，请重新标注消失的元素。');
  const width = root.scrollWidth,
    height = root.scrollHeight,
    x = win.scrollX,
    y = win.scrollY;
  const marks = shapes.map((b, i) => ({
    number: i + 1,
    selector: notes[i].selector,
    label: notes[i].label,
    freehand: !!notes[i].path,
    rect_xywh: [x + b.x, y + b.y, b.w, b.h].map(Math.round),
  }));
  // 长页只截取覆盖所有标注的上下文。坐标仍然相对原页面，方便成员对照源文件。
  const top = Math.max(0, Math.floor(Math.min(...shapes.map((b) => b.y)) + y - 140));
  const bottom = Math.min(height, Math.ceil(Math.max(...shapes.map((b) => b.y + b.h)) + y + 140));
  // 控制整页位图的内存和长边，防止手机浏览器在超长网页上分配失败。
  const scale = Math.min(1.5, Math.sqrt(14000000 / (width * (bottom - top))), 16000 / (bottom - top), 16000 / width);
  const bitmap = await html2canvas(root, {
    logging: false,
    useCORS: true,
    scale,
    y: top,
    width,
    height: bottom - top,
    backgroundColor: '#ffffff',
    onclone(copy) {
      // 跨域播放器内部不可读，保留播放器的位置及标题，不能让它变成一片空白。
      for (const el of copy.querySelectorAll('iframe')) {
        const r = el.getBoundingClientRect(),
          p = copy.createElement('div');
        p.style.cssText = `display:grid;place-items:center;background:#24313a;color:white;width:${r.width}px;height:${r.height}px`;
        p.textContent = el.title || '嵌入内容';
        el.replaceWith(p);
      }
    },
  });
  const ctx = bitmap.getContext('2d');
  ctx.setTransform(scale, 0, 0, scale, x * scale, (y - top) * scale);
  shapes.forEach((b, i) => {
    markLine(ctx, b);
    const px = Math.min(width - 16 - x, b.x + b.w),
      py = Math.max(top + 16 - y, b.y);
    ctx.beginPath();
    ctx.arc(px, py, 13, 0, Math.PI * 2);
    ctx.fillStyle = '#df462b';
    ctx.fill();
    ctx.strokeStyle = 'white';
    ctx.lineWidth = 2;
    ctx.stroke();
    ctx.fillStyle = 'white';
    ctx.textBaseline = 'middle';
    ctx.textAlign = 'center';
    ctx.font = 'bold 14px system-ui';
    ctx.fillText(i + 1, px, py);
  });
  let blob;
  for (const quality of [0.91, 0.76, 0.55]) {
    blob = await new Promise((resolve) => bitmap.toBlob(resolve, 'image/jpeg', quality));
    if (blob && blob.size <= 8 * 1024 * 1024) break;
  }
  if (!blob || blob.size > 8 * 1024 * 1024) throw new Error('画面太大，请分段引用。');
  const file = new File([blob], '网页标注.jpg', { type: blob.type });
  const quote = {
    artifact_id: page.id,
    version: page.version,
    title: page.title,
    annotation: { width, height, marks },
  };
  if (isAppPage(page)) quote.instance = chosenSlot(selected,page.id);
  // 画面通过现有附件通道保存。临时笔迹留在本地，方便发送前继续画。
  const url = await new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => resolve(reader.result);
    reader.onerror = reject;
    reader.readAsDataURL(file);
  });
  Object.defineProperty(quote, 'snapshot', { value: { file, url, notes } });
  return quote;
}
$('artifact-quote-draft').addEventListener('click', (e) => {
  if (!e.target.closest('.mark-thumb')) return;
  const full = $('viewed-chat-image');
  full.src = artifactQuoteDraft.snapshot.url;
  full.alt = '网页标注';
  full.removeAttribute('width');
  full.removeAttribute('height');
  lightbox.showModal();
});
