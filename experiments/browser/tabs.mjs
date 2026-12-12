// 扩展分配的页面可能来自弹窗、手工移入或 newPage。登记页面不改变操作对象。
// newPage 和 page 事件的先后顺序不重要，按同一个 Page 对象认领同一编号。
export function trackTabs(context) {
  const pages = new Map();
  const ids = new WeakMap();
  const openers = new WeakMap();
  let next = 0;

  function track(page) {
    if (ids.has(page)) return ids.get(page);
    const id = 'p' + ++next;
    ids.set(page, id);
    if (!page.isClosed()) {
      pages.set(id, page);
      page.once('close', () => pages.delete(id));
      page.on('popup', (popup) => openers.set(popup, id));
    }
    return id;
  }
  context.on('page', track);
  context.pages().forEach(track);

  return {
    initial: pages.size === 1 ? pages.keys().next().value : undefined,
    get: (id) => pages.get(id),
    async create(options) {
      const page = await context.newPage({ background: true, ...options });
      return track(page);
    },
    // 这里只列出扩展实际分配的页面。异步弹窗即使晚于点击回执，也能在下次看到来源。
    inventory: () => Array.from(pages, ([tab, page]) => ({
      tab, url: page.url(), opener: openers.get(page),
    })),
  };
}
