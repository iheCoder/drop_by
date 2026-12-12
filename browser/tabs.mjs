import { randomUUID } from 'node:crypto';

// 扩展分配的页面可能来自弹窗、手工移入或 newPage。登记页面不改变操作对象。
// newPage 和 page 事件的先后顺序不重要，按同一个 Page 对象认领同一编号。
export function trackTabs(context) {
  const pages = new Map();
  const ids = new WeakMap();
  const openers = new WeakMap();
  // 每次重新接管都分配新的编号。即使浏览器重排了同网址的页面，旧页号也不会指向另一页。
  const prefix = randomUUID().slice(0, 12).replace('-', '');
  const scopes = new WeakMap();
  function resetScope(page) {
    scopes.set(page, randomUUID().slice(0, 12).replace('-', '') + '_');
  }
  let next = 0;

  function track(page) {
    if (ids.has(page)) return ids.get(page);
    const id = prefix + '-p' + ++next;
    ids.set(page, id);
    if (!page.isClosed()) {
      pages.set(id, page);
      resetScope(page);
      page.on('framenavigated', (frame) => {
        if (frame === page.mainFrame()) resetScope(page);
      });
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
    // e2 之类的原生编号可在另一页、重连或导航后重复。工具的 ref 附带原页面标识，
    // 同一页多次 observe 仍可使用先前的引用。截图遮罩和局部查找走同一套转换。
    async snapshot(page, target, options) {
      const scope = scopes.get(page);
      const text = await target.ariaSnapshot(options);
      if (options.mode !== 'ai') return text;
      return text.replace(/\[ref=((?:f\d+)?e\d+)\]/g, '[ref=' + scope + '$1]');
    },
    locator(page, ref) {
      const scope = scopes.get(page);
      if (!ref.startsWith(scope)) throw new Error('元素编号不属于当前页面，请重新 observe 获取引用');
      return page.getByRef(ref.slice(scope.length));
    },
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
