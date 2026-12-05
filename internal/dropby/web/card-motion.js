'use strict';

// 在改变布局之前和之后各测一次。纸面、标题和图片分别过渡，正文按最终行宽绘制。
// 这一层只是短暂的视觉副本，真正的按钮、图片预览和键盘焦点始终留在原有界面中。
let finishCardMotion = null;
function cardGeometry(element) {
  if (!element?.getClientRects().length) return null;
  const r = element.getBoundingClientRect(), style = getComputedStyle(element);
  if (!r.width || !r.height || r.right <= 0 || r.bottom <= 0 || r.left >= innerWidth || r.top >= innerHeight) return null;
  return {left:r.left+'px', top:r.top+'px', width:r.width+'px', height:r.height+'px',
    borderRadius:style.borderTopLeftRadius, backgroundColor:style.backgroundColor, color:style.color,
    fontFamily:style.fontFamily, fontSize:style.fontSize, fontWeight:style.fontWeight,
    lineHeight:style.lineHeight, objectPosition:style.objectPosition};
}
function cardFrame(el) {
  const image = el?.querySelector('[data-shared-cover], img.chat-photo, #viewed-chat-image');
  const title = el?.querySelector('[data-shared-title], #panel-title');
  const box = cardGeometry(el);
  // 列表在滚动容器内，DOM 仍存在不等于原卡还露在屏幕上。
  const clip = el?.closest('#chat-body, #panel-content')?.getBoundingClientRect();
  const visible = !clip || !box || (el.getBoundingClientRect().bottom > clip.top && el.getBoundingClientRect().top < clip.bottom);
  return {box:visible ? box : null, title:cardGeometry(title), label:title?.textContent,
    image:cardGeometry(image), src:image?.currentSrc || image?.src};
}
function transitionCard(from, change, destination) {
  finishCardMotion?.();
  const before = cardFrame(from);
  change();
  const to = destination(), after = cardFrame(to);
  if (!before.box || !after.box || !to.animate || matchMedia('(prefers-reduced-motion: reduce)').matches) return;

  const layer = document.createElement('div');
  layer.className = 'card-flight'; layer.setAttribute('aria-hidden','true');
  // 图片用原生模态框。视觉副本也进入顶层，才能在打开和收起时跨过它的背景。
  layer.setAttribute('popover','manual'); document.body.append(layer);
  if (layer.showPopover) layer.showPopover();
  else if ($('chat-image-viewer').open) $('chat-image-viewer').append(layer);
  const animations = [], duration = 365;
  function travel(tag, a, b, value) {
    if (!a || !b) return;
    const node = document.createElement(tag);
    if (tag === 'span') { node.textContent = value; node.style.overflowWrap = 'anywhere'; }
    if (tag === 'img') { node.src = value; node.alt = ''; }
    layer.append(node);
    animations.push(node.animate([a,b],{duration,easing:'cubic-bezier(.2,.78,.22,1)',fill:'both'}));
  }
  travel('div',before.box,after.box);
  if (before.src && before.src === after.src) travel('img',before.image,after.image,before.src);
  if (before.label && before.label === after.label) travel('span',before.title,after.title,before.label);
  if (from.isConnected && !from.contains(to) && !to.contains(from)) from.classList.add('card-flight-source');
  animations.push(to.animate([{opacity:0},{opacity:0,offset:.55},{opacity:1}],{duration}));
  const handoff = layer.animate([{opacity:1},{opacity:1,offset:.72},{opacity:0}],{duration});
  animations.push(handoff);
  const finish = () => {
    if (finishCardMotion !== finish) return;
    finishCardMotion = null; animations.forEach(a => a.cancel()); layer.remove(); from.classList.remove('card-flight-source');
  };
  finishCardMotion = finish;
  handoff.finished.then(finish,()=>{});
}
