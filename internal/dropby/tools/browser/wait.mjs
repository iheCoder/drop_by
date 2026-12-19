import { difference, observe } from './observation.mjs';

// 保留旧 options 入口。新的直接参数与原生选项共用一份值，矛盾时不替成员猜。
export function waitOptions(input, opts) {
  for (const key of ['state', 'time', 'timeout']) {
    if (input[key] === undefined) continue;
    if (opts[key] !== undefined && input[key] !== opts[key]) throw new Error(key + ' 和 options 里的值不同');
    opts[key] = input[key];
  }
  // 直接参数遵循工具声明。旧 options 中原生的毫秒数仍可为小数，0 的含义不变。
  for (const key of ['time', 'timeout']) {
    const value = opts[key];
    if (value === undefined) continue;
    if (input[key] !== undefined && !Number.isInteger(value)) throw new Error(key + ' 请填写整数毫秒数');
    if (!Number.isFinite(value) || value < 0) throw new Error(key + ' 请填写大于或等于 0 的毫秒数');
  }
  for (const key of ['interval_ms', 'limit']) {
    const value = input[key];
    if (value !== undefined && (!Number.isInteger(value) || value < 1)) throw new Error(key + ' 请填写大于 0 的整数');
  }
  if (input.stable_ms !== undefined && (!Number.isInteger(input.stable_ms) || input.stable_ms < 0))
    throw new Error('stable_ms 请填写大于或等于 0 的整数');
  if (opts.time !== undefined && (input.text !== undefined || input.ref || input.change || input.interest || Object.keys(opts).length !== 1))
    throw new Error('time 单独指定等待毫秒数。要限制其他等待的时长请用 timeout。');
  if (input.interest !== undefined && !input.interest?.trim()) throw new Error('请说明想留意什么');
  if (input.change !== undefined && !['added', 'updated', 'stable'].includes(input.change))
    throw new Error('未知的内容变化条件');
  if ((input.change || input.interest) && (opts.state || input.text !== undefined || (input.change && input.interest)))
    throw new Error('请分别用 change 等内容变化、interest 留意网页，或用 text、state 等指定条件。ref 可以指定区域。');
  if (input.stable_ms !== undefined && input.change !== 'stable') throw new Error('stable_ms 用于 change=stable');
}

// 原生等待保留 Playwright 的完整选项。点击只做可操作性检查，绝不真的提交。
// 等同名文字消失要看最后一个可见匹配，不能被先出现的隐藏副本误导。
async function waitTarget(target, opts, remaining, delay) {
  const { state, ...options } = opts;
  if (state === 'clickable') return target.click({ ...options, trial: true });
  const checks = { editable: 'isEditable', enabled: 'isEnabled', disabled: 'isDisabled', checked: 'isChecked', unchecked: 'isChecked' };
  if (!Object.hasOwn(checks, state)) return target.waitFor(opts);
  for (;;) {
    const check = { ...options, timeout: remaining() };
    const result = await target[checks[state]](check);
    if (result !== (state === 'unchecked') && (state !== 'editable' || await target.isVisible())) return;
    await delay();
  }
}

export async function waitFor(args) {
  const { input, locator, page, opts, state } = args;
  const { text, change, interest } = input;
  const type = interest ? 'interest' : change ? 'change' : text !== undefined ? 'text' :
    locator ? 'element' : opts.time !== undefined ? 'duration' : 'load';
  const start = performance.now();
  const timeout = opts.timeout ?? 30000;
  const elapsed = () => Math.round(performance.now() - start);
  const wait = state.wait = { type, state: opts.state, change };
  // 一次等待共用一个截止时间，重新取样和模型判断都不会重置它。0 沿用不限时语义。
  function remaining() {
    if (timeout === 0) return 0;
    const left = timeout - elapsed();
    if (left <= 0) throw new Error('等待已达 ' + timeout + ' 毫秒，尚未确认满足条件');
    return left;
  }
  const delay = async (ms = 100) => {
    await page.waitForTimeout(Math.min(ms, remaining() || Infinity));
    remaining();
  };
  try {
    if (change || interest) return await watchContent(args, wait, elapsed, remaining, delay);
    if (type === 'duration') return await page.waitForTimeout(opts.time);
    if (type === 'load') return await page.waitForLoadState(opts.state, opts);
    let target = locator;
    if (type === 'text') {
      target = (locator ?? page).getByText(text);
      if (!['attached', 'detached'].includes(opts.state)) target = target.filter({ visible: true });
      target = target.first();
    }
    await waitTarget(target, opts, remaining, delay);
  } finally {
    wait.elapsed_ms = elapsed();
  }
}

// 只补变化行附近的原文，帮助判断数字属于哪个字段、回复接在哪句话后面。
// 长页面留在原件里，判断请求和普通回执不随轮次累积。
function describeChanges(observation, previous) {
  const changes = {};
  for (const field of ['text', 'snapshot', 'links']) {
    if (observation[field] === undefined) continue;
    if (previous[field] === undefined) throw new Error('等待基准没有 ' + field + '，请使用相同的观察视角');
    if (observation[field] === previous[field]) continue;
    const diff = difference(previous[field], observation[field], field);
    if (!diff.appeared.length && !diff.absent.length && !diff.reordered) continue;
    const info = changes[field] = { ...diff };
    delete info.references;
    if (field === 'links') continue;
    for (const [key, source] of [['appeared', observation[field]], ['absent', previous[field]]]) {
      const rows = source.split('\n');
      let preceding;
      const context = rows.map(row => {
        const previous = preceding;
        if (row.trim()) preceding = row;
        return previous;
      });
      info[key] = diff[key].map(({ index, value }) => ({ index, value, preceding: context[index] }));
    }
  }
  return changes;
}

// 两次采样之间闪现又消失的提示无法从前后快照看出。保留对应记录的原文，
// 不把页面脚本、样式或整页网络日志默认发给判断模型。
function betweenSamples(events, oldText, text) {
  const snippets = [];
  for (const e of events) {
    if (e.kind !== 'change') {
      snippets.push(e);
      continue;
    }
    if (['style', 'script', 'head'].includes(e.target.tag)) continue;
    const values = e.type === 'characterData' ? [e.old_value] : e.removed ?? [];
    for (const value of values) {
      if (value?.trim() && !oldText.includes(value) && !text.includes(value))
        snippets.push({ event: e.event, at: e.at, removed: value });
    }
  }
  return snippets;
}

// 只对送入模型的预览计字符，归档不截断。避免从代理对中间截断表情。
function previewBatch(batch, limit = 4000) {
  const body = JSON.stringify(batch);
  if (body.length <= limit) return { ...batch };
  const chars = Array.from(body);
  if (chars.length <= limit) return { ...batch };
  return { excerpt: chars.slice(0, limit).join(''), truncated: true, length: chars.length };
}

async function watchContent(args, wait, elapsed, remaining, delay) {
  const { input, page, tabs, id, state, before, journal, judge } = args;
  const { ref, interest, change, compare_to, stable_ms = 1000, interval_ms = interest ? 500 : 100 } = input;
  const previous = before?.browser?.observed_page ?? before?.browser ?? before;
  let last = compare_to ? { ...previous, ...previous?.archive, ...before?.browser?.archive } : undefined;
  // goto、click 的普通回执往往只有结构。以它作为起点时保持相同的视角。
  const view = input.view ?? (last && last.text === undefined && last.snapshot !== undefined ? 'structure' : 'text');
  let cursor = journal.mark(id);
  const archive = state.archive = { wait_batches: [] };
  let quietSince;
  if (compare_to && (!previous || previous.tab !== id || previous.scope !== ref))
    throw new Error('等待基准不存在、标签页或观察区域不同');
  for (;;) {
    const current = { tab: id };
    await observe(tabs, page, current, { ref, view }, { mode: 'ai', timeout: remaining() });
    if (!last) archive.wait_start = current;
    const changes = last ? describeChanges(current, last) : {};
    const changed = Object.keys(changes).length > 0;
    let signals = [];
    if (interest) {
      const batch = await journal.list({ ref, kind: input.kind ?? ['change'], detail: true }, id, cursor);
      cursor = journal.mark(id);
      if (batch.coverage.incomplete) wait.incomplete = true;
      signals = betweenSamples(batch.events, last?.text ?? '', current.text ?? '');
    }
    remaining();
    last = current;
    archive.wait_end = current;
    if (quietSince === undefined || changed) quietSince = elapsed();
    if (change === 'stable') {
      wait.unchanged_ms = elapsed() - quietSince;
      if (wait.unchanged_ms >= stable_ms) return;
    }
    if (changed || signals.length) {
      const batch = { elapsed_ms: elapsed(), changes, events: signals.length ? signals : undefined };
      archive.wait_batches.push(batch);
      const preview = previewBatch(batch, input.limit);
      if (interest) {
        // 如果判断失败或继续等到超时，成员还可以看到最后一批变化，自行决定下一步。
        wait.last_change = preview;
        // 不在无变化时轮询模型。等待决定期间仍由事件日志收集下一批变化。
        const wake = await judge(preview, remaining() || undefined);
        batch.wake = wake;
        wait.decisions = archive.wait_batches.length;
        remaining();
        if (wake) {
          delete wait.last_change;
          wait.trigger = preview;
          return;
        }
      } else if (change === 'updated' || (change === 'added' && Object.values(changes).some(d => d.appeared.length))) {
        wait.trigger = preview;
        return;
      }
    }
    await delay(change === 'stable' ? Math.min(interval_ms, stable_ms - wait.unchanged_ms) : interval_ms);
  }
}
