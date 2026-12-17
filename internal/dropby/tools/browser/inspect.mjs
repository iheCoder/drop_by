// 读取当次命中的节点，不等待它变得可操作。几何、焦点和命中测试都属于
// 元素所在的文档；中心点的命中对象不能代表整个元素，更不能证明点击成功。
function elementDetails(el, { include, context }) {
  const doc = el.ownerDocument;
  const win = doc.defaultView;
  const describe = node => node && ({
    tag: node.localName, id: node.id || undefined, role: node.getAttribute('role') ?? undefined,
    label: node.getAttribute('aria-label') ?? undefined,
  });
  const parent = node => node.parentElement ?? node.getRootNode().host;
  const details = { element: describe(el), connected: el.isConnected, frame_url: doc.URL };
  if (include.includes('attributes')) {
    details.attributes = Object.fromEntries(Array.from(el.attributes, a => [a.name, a.value]));
  }
  if (include.includes('state')) {
    details.focused = el.matches(':focus');
    details.active_element = describe(doc.activeElement);
  }
  if (include.includes('geometry')) {
    const { x, y, width, height } = el.getBoundingClientRect();
    const center = { x: x + width / 2, y: y + height / 2 };
    const hit = doc.elementFromPoint(center.x, center.y);
    details.rect = { x, y, width, height };
    details.viewport = { width: win.innerWidth, height: win.innerHeight };
    details.center = { ...center, hit: describe(hit), inside_target: hit ? el.contains(hit) : undefined };
  }
  if (include.includes('scroll')) {
    // 给出实际尺寸和滚动位置，不从滚动条外观推断还能否加载下一页。
    const position = node => ({
      ...describe(node), x: node.scrollLeft, y: node.scrollTop,
      width: node.scrollWidth, height: node.scrollHeight,
      client_width: node.clientWidth, client_height: node.clientHeight,
      overflow: win.getComputedStyle(node).overflow,
    });
    const scroll = details.scroll = { target: position(el), ancestors: [] };
    for (let node = parent(el); node; node = parent(node)) {
      if (node.scrollHeight > node.clientHeight || node.scrollWidth > node.clientWidth) {
        scroll.ancestors.push(position(node));
      }
    }
    if (doc.scrollingElement) scroll.page = position(doc.scrollingElement);
  }
  if (context?.ancestors) {
    details.ancestors = [];
    for (let node = parent(el); node && details.ancestors.length < context.ancestors; node = parent(node)) {
      details.ancestors.push(describe(node));
    }
  }
  if (context?.siblings) {
    const sibling = node => node && ({ ...describe(node), text: node.innerText ?? node.textContent });
    details.previous = sibling(el.previousElementSibling);
    details.next = sibling(el.nextElementSibling);
  }
  return details;
}

export async function inspect(locator, { include = ['attributes', 'state', 'geometry', 'scroll'], context } = {}) {
  const handles = await locator.elementHandles();
  try {
    if (handles.length !== 1) return { count: handles.length };
    const [handle] = handles;
    const details = await handle.evaluate(elementDetails, { include, context });
    if (include.includes('state')) {
      details.visible = await handle.isVisible();
      details.enabled = await handle.isEnabled();
    }
    return { count: 1, ...details };
  } finally {
    await Promise.all(handles.map(handle => handle.dispose()));
  }
}
