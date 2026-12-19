import { inspect } from './inspect.mjs';

// 阅读正文和链接不刷新 Playwright 的编号表。局部读取在同一次 DOM 取样里
// 确认目标仍存在，节点重建不能被解释成“这部分没有内容”。
function readPage(root, views) {
  if (!root?.isConnected) throw new Error('观察区域已不在当前文档');
  const result = {};
  if (views.includes('text')) result.text = root.innerText ?? root.textContent;
  if (views.includes('links')) {
    const selector = 'a[href],area[href]';
    const links = [...root.querySelectorAll(selector)];
    if (root.matches(selector)) links.unshift(root);
    result.links = links.map(a => ({
      text: a.innerText?.trim() || a.getAttribute('aria-label') || a.title || a.textContent.trim(),
      url: a.href?.baseVal !== undefined ? new URL(a.href.baseVal, document.baseURI).href : a.href,
    }));
  }
  return result;
}

// 逐项配对，重复文字按出现次数匹配。只剥离结构快照中的原生引用属性，
// 正文、链接甚至按钮名称里恰好出现的 [ref=...] 都仍是内容。
export function difference(old, current, field) {
  const lines = value => Array.isArray(value) ? value : value === '' ? [] : value.split('\n');
  const before = lines(old), after = lines(current);
  const key = value => {
    if (field === 'links') return JSON.stringify(value);
    if (field !== 'snapshot') return value;
    return value.replace(/^([ \t]*- '?[\w-]+(?: "(?:[^"\\\n]|\\.)*")?(?: \[(?!ref=)[^\]\n]+\])*) \[ref=\w+_(?:f\d+)?e\d+\]/, '$1');
  };
  const remaining = new Map();
  for (let i = before.length - 1; i >= 0; --i) {
    const k = key(before[i]);
    if (!remaining.has(k)) remaining.set(k, []);
    remaining.get(k).push(i);
  }
  const appeared = [], references = [], matched = new Set();
  let last = -1, reordered = false;
  for (const [index, value] of after.entries()) {
    const origin = remaining.get(key(value))?.pop();
    if (origin === undefined) {
      appeared.push({ index, value });
      continue;
    }
    matched.add(origin);
    if (origin < last) reordered = true;
    last = origin;
    if (field === 'snapshot' && before[origin] !== value) references.push({ index, value });
  }
  const absent = [];
  before.forEach((value, index) => { if (!matched.has(index)) absent.push({ index, value }); });
  return { appeared, absent, reordered: reordered || undefined, references: references.length ? references : undefined };
}

// 比较只使用上次实际取得的同范围原件。基准本身也可以是一次差异观察。
// 原件和当前交付的部分分开，让后面的比较或同伴回读无需重新访问网站。
export async function observe(tabs, page, result, request, options, before) {
  const { ref, compare_to, report } = request;
  const views = (request.view ?? 'structure').split(',').map(v => v.trim());
  if (views.some(v => !['structure', 'text', 'links'].includes(v))) throw new Error('未知观察视角 ' + request.view);
  const target = ref ? await tabs.locator(page, ref) : page;
  if (ref) {
    result.scope = ref;
    if (request.context) result.context = await inspect(target, { include: [], context: request.context });
  }
  const current = {};
  if (views.includes('text') || views.includes('links')) {
    // getByRef 在 Playwright 的隔离环境里解析，用返回的同一个节点读取网页，
    // 避免在页面脚本环境再次解析编号或等到另一个节点出现。
    const handles = await (ref ? target : page.locator('html')).elementHandles();
    try {
      if (handles.length !== 1) throw new Error(`观察范围匹配到 ${handles.length} 个元素`);
      Object.assign(current, await handles[0].evaluate(readPage, views));
    } finally {
      await Promise.all(handles.map(handle => handle.dispose()));
    }
  }
  if (views.includes('structure')) current.snapshot = await tabs.snapshot(page, target, options);
  if (!compare_to) return Object.assign(result, current);

  const previous = before?.browser?.observed_page ?? before?.browser ?? before;
  const source = { ...previous, ...previous?.archive, ...before?.browser?.archive };
  result.compare_to = compare_to;
  if (!previous || previous.tab !== result.tab || previous.scope !== ref) {
    result.comparison_error = '基准不存在、标签页或观察区域不同';
  } else {
    const changes = {};
    const missing = [];
    for (const [field, value] of Object.entries(current)) {
      if (source[field] === undefined) missing.push(field);
      else changes[field] = difference(source[field], value, field);
    }
    if (missing.length) result.comparison_error = '基准没有 ' + missing.join(',');
    if (Object.keys(changes).length) result.changes = changes;
  }
  if (report === 'both') Object.assign(result, current);
  else result.archive = current;
  return result;
}
