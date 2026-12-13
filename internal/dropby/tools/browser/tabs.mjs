import { randomUUID } from 'node:crypto';

// 仅转换 AI 快照的节点属性。页面名称、正文和 URL 内的同形文字要原样保留。
// 名称可能包含转义引号，含冒号等字符的节点还会由 YAML 加一层单引号。
const snapshotRef = /^([ \t]*- '?[\w-]+(?: "(?:[^"\\\n]|\\.)*")?(?: \[[^\]\n]+\])*) \[ref=((f\d+)?e\d+)\]/gm;

// 扩展分配的页面可能来自弹窗、手工移入或 newPage。登记页面不改变操作对象。
// newPage 和 page 事件的先后顺序不重要，按同一个 Page 对象认领同一编号。
export function trackTabs(context) {
  const pages = new Map();
  const ids = new WeakMap();
  const openers = new WeakMap();
  // 只积累上次回执以后的变化。初次接管时已有的页面留给显式 tabs 查看。
  const changed = new Set();
  const closed = new Set();
  // 只认领这条连接实际 newPage 返回的对象。手动移入的页面和重连后的
  // 旧页面都可能有用户草稿，不能从网址或组内顺序推断是谁创建的。
  const creators = new WeakMap();
  const describe = (tab, page, work) => {
    const creator = creators.get(page);
    const opener = openers.get(page);
    const source = creator ? (creator === work ? 'this_work' : 'other_work') : opener ? 'popup' : 'unknown';
    return { tab, url: page.url(), opener, source };
  };
  // 每次重新接管都分配新的编号。即使浏览器重排了同网址的页面，旧页号也不会指向另一页。
  const key = () => randomUUID().slice(0, 12).replace('-', '');
  const prefix = key();
  const scopes = new WeakMap();
  const partial = new WeakSet();

  // 在新子框架首次产生引用时，用一条真实元素引用把 fN 与 Frame 关联。
  // 页面可能在观察中变化。已消失的节点不等待、不登记，旧编号也就无法再次定位。
  async function bindFrame(page, frameID, ref, prefix) {
    const [handle] = await page.getByRef(ref).elementHandles().catch(() => []);
    if (!handle) return;
    try {
      const frame = await handle.ownerFrame().catch(() => null);
      if (frame && !frame.isDetached()) scopes.get(page).set(frameID, { frame, prefix });
    } finally {
      await handle.dispose();
    }
  }
  let next = 0;

  function track(page, existing = false) {
    if (ids.has(page)) return ids.get(page);
    const id = prefix + '-p' + ++next;
    ids.set(page, id);
    if (!page.isClosed()) {
      pages.set(id, page);
      if (!existing) changed.add(id);
      const documents = new Map([['', { prefix: key() }]]);
      scopes.set(page, documents);
      // 框架换文档后原生编号可能从头复用。只移除实际离开的文档，
      // 避免一个广告刷新导致主页面和旁边的表单都不能再操作。
      const forget = (frame) => {
        if (frame === page.mainFrame()) {
          documents.clear();
          documents.set('', { prefix: key() });
        } else {
          for (const [id, doc] of documents) {
            if (doc.frame === frame) documents.delete(id);
          }
        }
      };
      page.on('framenavigated', forget);
      page.on('framedetached', forget);
      page.once('close', () => {
        pages.delete(id);
        changed.delete(id);
        closed.add(id);
      });
      page.on('popup', (popup) => {
        openers.set(popup, id);
        // 有时 page 事件和 popup 分属两次回执，后一次要补发来源。
        const child = ids.get(popup);
        if (pages.has(child)) changed.add(child);
      });
    }
    return id;
  }
  context.on('page', page => track(page));
  context.pages().forEach(page => track(page, true));

  return {
    initial: pages.size === 1 ? pages.keys().next().value : undefined,
    get: (id) => pages.get(id),
    // e2 之类的原生编号可在另一页、重连或导航后重复。工具的 ref 附带原页面标识，
    // 同一页多次 observe 仍可使用先前的引用。截图遮罩和局部查找走同一套转换。
    async snapshot(page, target, options) {
      const seen = new Map(scopes.get(page));
      // Playwright 的 getByRef 只查该帧最近一次快照。局部快照会覆盖其他
      // 区域的引用，普通文本快照也会清空编号。失败时不能假定旧表仍完整。
      partial.add(page);
      const text = await target.ariaSnapshot(options);
      if (options.mode !== 'ai') return text;
      if (target === page && options.depth === undefined) partial.delete(page);
      const pending = [];
      const result = text.replace(snapshotRef, (_, node, ref, frameID = '') => {
        if (!seen.has(frameID)) {
          const prefix = key();
          seen.set(frameID, { prefix });
          pending.push(bindFrame(page, frameID, ref, prefix));
        }
        return node + ' [ref=' + seen.get(frameID).prefix + '_' + ref + ']';
      });
      await Promise.all(pending);
      return result;
    },
    async locator(page, ref) {
      // 只在接下来确实要按编号操作时重建原生定位表。全页查找有多个
      // 匹配时不用逐个重建，额外的整页内容不进入回执或模型上下文。
      if (partial.has(page)) {
        await page.ariaSnapshot({ mode: 'ai' });
        partial.delete(page);
      }
      const match = /^(\w+)_((f\d+)?e\d+)$/.exec(ref);
      if (!match || match[1] !== scopes.get(page).get(match[3] ?? '')?.prefix)
        throw new Error('元素编号不属于当前页面，请重新 observe 获取引用');
      return page.getByRef(match[2]);
    },
    // 扩展在首次建组时会附送一个空白文档。重连时页面编号会重排，
    // 只在本次连接期间诞生、仍是空文档的独页上接续首次导航。
    async takeInitial(started, work) {
      const id = this.initial;
      const page = pages.get(id);
      if (!page || pages.size !== 1 || page.url() !== 'about:blank') return;
      const fresh = await page.evaluate(since =>
        performance.timeOrigin >= since && location.href === 'about:blank' &&
        !window.opener && !window.name && document.head?.childNodes.length === 0 &&
        document.body?.childNodes.length === 0, started).catch(() => false);
      if (!fresh || pages.size !== 1 || pages.get(id) !== page || page.url() !== 'about:blank') return;
      creators.set(page, work);
      changed.add(id);
      return id;
    },
    async create(options, work) {
      const page = await context.newPage({ background: true, ...options });
      creators.set(page, work);
      return track(page);
    },
    inventory: work => Array.from(pages, ([tab, page]) => describe(tab, page, work)),
    changes(work) {
      const changes = {};
      if (changed.size) changes.changed_tabs = Array.from(changed, tab => describe(tab, pages.get(tab), work));
      if (closed.size) changes.closed_tabs = Array.from(closed);
      changed.clear();
      closed.clear();
      return changes;
    },
  };
}
