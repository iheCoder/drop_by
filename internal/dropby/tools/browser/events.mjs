import { randomUUID } from 'node:crypto';

// 在浏览器里只记录变更节点本身和所属节点编号，不在每次变动时重新观察整页。
// 同一个文档内用 WeakMap 识别节点。即使列表复用相同 id，重建的节点也不是原节点。
function observeChanges(binding) {
  const key = binding + '_node';
  if (window[key]) return;
  const ids = new WeakMap();
  let sequence = 0;
  const identify = node => {
    if (!ids.has(node)) ids.set(node, ++sequence);
    return ids.get(node);
  };
  const doc = performance.timeOrigin;
  window[key] = node => ({ doc, id: identify(node) });
  const describe = node => ({ tag: node.localName, id: node.id || undefined,
    role: node.getAttribute('role') ?? undefined });
  const texts = nodes => Array.from(nodes, n => n.textContent);
  const observer = new MutationObserver(records => {
    if (typeof window[binding] !== 'function') return observer.disconnect();
    const batch = [];
    for (const record of records) {
      const node = record.target;
      const target = node.nodeType === Node.ELEMENT_NODE ? node : node.parentElement;
      if (!target) continue;
      const path = [];
      for (let el = target; el; el = el.parentElement) path.push(identify(el));
      const detail = { type: record.type, target: describe(target) };
      if (record.type === 'childList') {
        detail.added = texts(record.addedNodes);
        detail.removed = texts(record.removedNodes);
      } else {
        detail.attribute = record.attributeName ?? undefined;
        detail.old_value = record.oldValue;
        // 每个 MutationRecord 有独立的旧值，新值只能描述本批回调时的现场。
        detail.at_delivery = record.attributeName ? node.getAttribute(record.attributeName) : node.data;
      }
      batch.push({ path, detail });
    }
    if (batch.length) window[binding](doc, batch).catch(() => observer.disconnect());
  });
  observer.observe(document, { subtree: true, childList: true, characterDataOldValue: true, attributeOldValue: true });
}

function responseFields(text, fields) {
  const parsed = JSON.parse(text);
  const values = Object.create(null), missing = [];
  for (const field of fields) {
    const parts = field.startsWith('/') ? field.slice(1).split('/').map(p => p.replaceAll('~1', '/').replaceAll('~0', '~')) : [field];
    let value = parsed;
    for (const part of parts) {
      value = value && typeof value === 'object' && Object.hasOwn(value, part) ? value[part] : undefined;
    }
    if (value === undefined) missing.push(field);
    else values[field] = value;
  }
  return { fields: values, missing: missing.length ? missing : undefined };
}

// 每个成员的连接独立记录，重连后无法用旧号指向新事件。这里只留近期现场，
// 已经显式读取的内容走正常工具回执落库，历史回读不依赖连接、不重放网页请求。
export function eventJournal(tabs, capacity = Number(process.env.DROPBY_BROWSER_EVENT_CAPACITY) || 4096) {
  const binding = '__dropby_' + randomUUID().replaceAll('-', '');
  const entries = new Map(), calls = new Map(), pages = new WeakMap(), requests = new WeakMap();
  const prefix = binding.slice(-10);
  let sequence = 0;

  function dropped(item) {
    const state = pages.get(tabs.get(item.data.tab));
    if (state) state.dropped = Math.max(state.dropped, item.seq);
  }

  function append(tab, kind, data, extra = {}) {
    const seq = ++sequence, event = prefix + '_' + seq;
    const entry = { seq, data: { ...data, event, tab, kind, at: Date.now() }, ...extra };
    entries.set(event, entry);
    if (entries.size > capacity) {
      const [id, oldest] = entries.entries().next().value;
      dropped(oldest);
      entries.delete(id);
    }
    return entry;
  }

  // 慢请求可能在旧记录移出后才完成。此时新操作也错过了它的响应，
  // 查询这段时间时要报告缺口，不能把空列表当成观察完整。
  function updateRequest(request) {
    const item = requests.get(request);
    if (!item) return;
    item.seq = ++sequence;
    if (!entries.has(item.data.event)) return dropped(item);
    // 判断和历史批次仍持有当时的 data。后续响应沿用事件号，只更新日志里的新副本。
    item.data = { ...item.data };
    return item;
  }

  // 在导航/点击之前接上监听。请求开始时即有记录，后续响应、结束或失败更新
  // 同一行。HTTP 错误和传输失败不同，收到响应头时也不必已经拿到正文。
  async function watch(page, tab) {
    if (pages.has(page)) return;
    const state = { since: Date.now(), dropped: 0, gaps: [] };
    pages.set(page, state);
    page.on('request', request => {
      const data = { method: request.method(), url: request.url(), resource: request.resourceType(), state: 'pending' };
      try { data.frame_url = request.frame().url(); } catch { /* 新文档尚无可定位的框架 */ }
      requests.set(request, append(tab, 'network', data));
    });
    page.on('response', response => {
      const item = updateRequest(response.request());
      if (!item) return;
      item.response = response;
      Object.assign(item.data, { state: 'response', status: response.status(), responded_at: Date.now(),
        content_type: response.headers()['content-type'] });
    });
    function finish(request, failed) {
      const item = updateRequest(request);
      if (!item) return;
      item.data.state = failed ? 'failed' : 'finished';
      item.data.finished_at = Date.now();
      if (failed) item.data.error = request.failure()?.errorText;
    }
    page.on('requestfinished', request => finish(request, false));
    page.on('requestfailed', request => finish(request, true));
    page.on('console', msg => append(tab, 'console', {
      level: msg.type(), message: msg.text(), location: msg.location(),
    }));
    page.on('pageerror', error => append(tab, 'pageerror', {
      message: error.message, name: error.name, stack: error.stack,
    }));
    page.on('popup', popup => append(tab, 'popup', { url: popup.url(), opened_tab: tabs.id(popup) }));

    // 现有各框架与后续新文档都要覆盖。观察脚本不可用时保留其他通道和实际错误，
    // 不能让观察失败阻止原本可以完成的导航、点击或输入。
    try {
      await page.exposeBinding(binding, ({ frame }, doc, batch) => {
        for (const { path, detail } of batch) {
          append(tab, 'change', { frame_url: frame.url(), ...detail }, { frame, doc, path });
        }
      });
      await page.addInitScript(observeChanges, binding);
    } catch (error) {
      // 标签页监听没有建立，换文档也无法自动恢复。
      state.gaps.push({ error: error.message, end: Infinity });
      return;
    }
    const frames = page.frames();
    const results = await Promise.allSettled(frames.map(frame => frame.evaluate(observeChanges, binding)));
    for (const [index, result] of results.entries()) {
      if (result.status === 'rejected')
        state.gaps.push({ frame: frames[index], error: result.reason.message, end: Infinity });
    }
    if (state.gaps.length) await checkGaps(state.gaps);
  }

  // 框架可以换文档。只有实际看到观察脚本缺失时才记下文档身份，
  // 与局部事件使用同一份 timeOrigin。无法确认归属的错误仍可从整页历史查到。
  async function checkGaps(gaps) {
    await Promise.all(gaps.map(async gap => {
      const frame = gap.frame;
      if (!frame) return;
      if (frame.isDetached()) {
        delete gap.frame;
        if (gap.end === Infinity) gap.end = ++sequence;
        return;
      }
      if (gap.end !== Infinity) return;
      const status = await frame.evaluate(key => ({
        ready: typeof window[key] === 'function', doc: performance.timeOrigin,
      }), binding + '_node').catch(() => undefined);
      if (!status) return;
      if (status.ready) gap.end = ++sequence;
      else gap.doc = status.doc;
    }));
  }

  async function begin(page, tab, run) {
    const gaps = pages.get(page)?.gaps;
    if (gaps?.length) await checkGaps(gaps);
    if (run) {
      calls.set(run, { tab, seq: sequence, at: Date.now() });
      if (calls.size > capacity) calls.delete(calls.keys().next().value);
    }
    await watch(page, tab);
  }

  async function list(input, current, cursor) {
    // 等待按游标一次取完当批事件，不能套用成员翻页的默认条数而漏掉后半批。
    const { since, ref, query, offset = 0, limit = cursor ? Infinity : 30 } = input;
    if (!Number.isInteger(offset) || offset < 0) throw new Error('offset 请填写大于或等于 0 的整数');
    if (input.limit !== undefined && (!Number.isInteger(limit) || limit < 1)) throw new Error('limit 请填写大于 0 的整数');
    // 只选区域时维持原有的局部查询。显式选择的其他事件来自整个标签页。
    const kind = input.kind ?? (ref ? ['change'] : undefined);
    const anchor = cursor ?? calls.get(since);
    if (since && !anchor) throw new Error('该操作的起点已不在本次连接的记录中');
    const tab = input.tab ?? anchor?.tab ?? current;
    const page = tabs.get(tab);
    const coverage = pages.get(page);
    if (!coverage && !anchor) throw new Error('该标签没有本次连接的观察记录');
    if (anchor && tab !== anchor.tab) throw new Error('操作起点与所选标签页不同');
    let scope, frame;
    if (ref && kind.includes('change')) {
      if (!page) throw new Error('无法在已关闭的标签页定位区域');
      const target = await tabs.locator(page, ref);
      const handles = await target.elementHandles();
      try {
        if (handles.length !== 1) throw new Error(`观察区域 ${ref} 匹配到 ${handles.length} 个元素`);
        frame = await handles[0].ownerFrame();
        scope = await handles[0].evaluate((node, key) => window[key]?.(node), binding + '_node');
        if (!scope) throw new Error('当前文档的变化记录不可用');
      } finally {
        await Promise.all(handles.map(h => h.dispose()));
      }
    }
    const selected = [];
    for (const item of entries.values()) {
      const data = item.data;
      if (data.tab !== tab || item.seq <= (anchor?.seq ?? 0)) continue;
      if (kind && !kind.includes(data.kind)) continue;
      // 区域只适用于能确认节点归属的 DOM 变化，不按时间把网络请求归给某个按钮。
      if (scope && data.kind === 'change' && (frame !== item.frame || scope.doc !== item.doc || !item.path.includes(scope.id))) continue;
      if (query && !JSON.stringify(data).includes(query)) continue;
      selected.push(data);
    }
    const pageItems = selected.slice(offset, offset + limit);
    const events = input.detail ? pageItems : pageItems.map(({ stack, added, removed, old_value, at_delivery, ...summary }) => summary);
    // 初次接入的缺口都从本页开始记录时算起。保留旧起点能查到的错误，
    // 只查网络等独立通道时不受 DOM 监听失败影响。
    const start = anchor?.seq ?? 0;
    const errors = !kind || kind.includes('change')
      ? coverage?.gaps.filter(gap => gap.end > start && (!frame || (gap.frame === frame && gap.doc === scope.doc))) : [];
    const change_error = errors?.map(gap => gap.error).join('\n') || undefined;
    return { tab, since, coverage: { since: coverage?.since, change_error, start: anchor?.at, end: Date.now(),
      incomplete: !coverage || coverage.dropped > start || !!change_error },
      events, total: selected.length, next_offset: offset + events.length, has_more: offset + events.length < selected.length,
      archive: input.detail ? undefined : { events: pageItems } };
  }

  async function inspectEvent({ event, fields, body }) {
    const record = entries.get(event);
    if (!record) throw new Error('事件已不在本次连接的记录中，可按历史工具记录回读已取得的内容');
    const { data, response } = record;
    const result = { ...data };
    if (!fields && !body) return result;
    if (data.state !== 'finished' || !response) {
      result.body_error = '尚未观察到可读取的完整响应';
      return result;
    }
    try {
      // 只在请求已经结束且成员主动要求时读取浏览器保存的响应。失败不重发请求。
      const bytes = await response.body();
      const text = bytes.toString();
      if (Buffer.from(text).equals(bytes)) {
        if (body) result.body = text;
        else result.archive = { body: text };
        if (fields) Object.assign(result, responseFields(text, fields));
      } else {
        if (body) result.base64 = bytes.toString('base64');
        else result.archive = { base64: bytes.toString('base64') };
        if (fields) result.body_error = '响应不是 UTF-8 文本';
      }
    } catch (error) {
      result.body_error = error.message;
    }
    return result;
  }
  // 用递增序号交接批次，判断在途时发生的变化留给下一批。独立游标不占用工具记录号。
  const mark = tab => ({ tab, seq: sequence, at: Date.now() });
  return { begin, list, inspectEvent, mark };
}
