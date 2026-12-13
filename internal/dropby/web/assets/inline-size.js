// 与作品脚本无关。没有使用存档接口的普通 HTML 也能按内容撑开消息。
(() => {
  if (parent === window) return;
  let last;
  const resize = new ResizeObserver(() => {
    const root = document.documentElement, body = document.body;
    // scrollHeight 至少等于窗口高度。内容缩短时用实际排版尺寸，否则卡片只能增高。
    const height = root.scrollHeight > innerHeight ? root.scrollHeight :
      Math.max(root.offsetHeight, body.offsetHeight + parseFloat(getComputedStyle(body).marginBlockEnd));
    if (height > 0 && last !== height) {
      last = height;
      parent.postMessage({type:'dropby-size',height}, '*');
    }
  });
  resize.observe(document.documentElement);
  resize.observe(document.body);
  // 跨来源 iframe 内移动鼠标时，部分浏览器不会让外层卡片匹配 :hover。
  const enter = () => parent.postMessage({type:'dropby-hover'}, '*');
  function watchEntry() { document.addEventListener('pointermove', enter, {once:true,capture:true}); }
  watchEntry();
  addEventListener('message', event => {
    if (event.source === parent && event.data === 'dropby-leave') watchEntry();
  });
  const used = () => parent.postMessage({type:'dropby-used'}, '*');
  for (const event of ['pointerdown','keydown','input']) addEventListener(event,used,{once:true,capture:true});
})();
