import { createHash } from 'node:crypto';
import { createInterface } from 'node:readline';
import { connect } from './session.mjs';
import { trackTabs } from './tabs.mjs';
import { eventJournal } from './events.mjs';
import { inspect } from './inspect.mjs';
import { observe } from './observation.mjs';
import { inspectTarget } from './activity.mjs';

// 滚轮可以指向列表，也可以指向其中一条评论。取最近能纵向滚动的容器，
// 只计算悬停后它在当前视口内的一屏，不用整页高度跨过中间的内容。
function scrollStep(target) {
  if (!target.isConnected) throw new Error('测量滚动距离时目标已不在文档中，未发送滚轮事件');
  const doc = target.ownerDocument;
  const win = doc.defaultView;
  let top = 0, bottom = win.innerHeight, found = false;
  for (let el = target; el && el !== doc.scrollingElement; el = el.parentElement ?? el.getRootNode().host) {
    const overflow = win.getComputedStyle(el).overflowY;
    if (!found) {
      if (el.scrollHeight <= el.clientHeight || !['auto', 'scroll'].includes(overflow)) continue;
      found = true;
    }
    // 外层面板仍可能裁掉列表的一部分。只计入与各层可见范围的交集。
    if (overflow === 'visible') continue;
    const start = el.getBoundingClientRect().top + el.clientTop;
    top = Math.max(top, start);
    bottom = Math.min(bottom, start + el.clientHeight);
  }
  return Math.max(0, bottom - top);
}

async function defaultScrollDistance(page, locator) {
  if (!locator) return page.evaluate(() => window.innerHeight);
  // 悬停可能触发重绘。只量当前引用，不再启动一轮定位等待或改用窗口高度。
  const handles = await locator.elementHandles();
  try {
    if (handles.length !== 1) throw new Error(`测量滚动距离时匹配到 ${handles.length} 个元素，未发送滚轮事件`);
    return await handles[0].evaluate(scrollStep);
  } finally {
    await Promise.all(handles.map(handle => handle.dispose()));
  }
}

// Playwright 会静默跳过匹配不到的遮罩。按原文档和节点编号逐项核对，
// 截图期间如果发生重绘或导航，也要丢弃这份无法确认遮罩的图片。
async function screenshotMasks(tabs, page, refs) {
  const masks = [];
  for (const ref of refs) {
    const target = await tabs.locator(page, ref);
    if (await target.count() !== 1) throw new Error('截图遮罩目标已失效，请重新 observe 获取引用');
    masks.push(target);
  }
  return masks;
}

// 每个 Worker 只接管一个成员的标签组。请求中的 current 由 Go 按工作保存，
// 和成员自己传的 input.tab 分开，避免切换工作时互相覆盖默认页面。
export async function runWorker({ profileForConnection, name, resume, closeTabs }) {
  let profile, browser, context;
  // readline 仍在等待 perform 时，标准输入也能独立收到 EOF。停止等待中的操作，
  // 保留已经发生的事实，不能等到下一条命令才检查取消。
  let stopping = false;
  let disconnect;
  process.stdin.once('end', () => {
    stopping = true;
    disconnect = browser?.close({ reason: '浏览器工作已停止' }).catch(() => {});
  });
  function checkRunning() {
    if (stopping) throw new Error('浏览器工作已停止');
  }
  const reply = (data) => process.stdout.write(JSON.stringify(data) + '\n');
  try {
    let tabs, current, work, initialSince, journal;
    // 只记最后一次完整结构的指纹。工作或文档变化、显式要求原文时，
    // 即使页面看起来相同也重新交付。工具原件保留当时的完整快照。
    const delivered = new WeakMap();
    function rememberStructure(page, result, input, run) {
      if (!run || result.scope || result.snapshot === undefined) return;
      const hash = createHash('sha256').update(result.snapshot).digest('hex');
      const last = delivered.get(page);
      const doc = tabs.document(page);
      if (last?.work === work && last?.doc === doc && last?.hash === hash &&
          ['click', 'hover', 'press', 'fill', 'scroll'].includes(input.action) && input.snapshot === undefined &&
          !input.snapshot_options && !input.observe_after) {
        result.snapshot_same_as = last.run;
        result.archive = { snapshot: result.snapshot };
        delete result.snapshot;
      } else {
        delivered.set(page, { work, hash, doc, run });
      }
    }
    // 断开连接时 Playwright 也会给所有 Page 发送 close。此时只能确认失去
    // 连接，无法声称 Chrome 里的网页被关闭，交给下一次连接重新观察。
    const changes = () => !stopping && browser?.isConnected() ? tabs?.changes(work) : undefined;

    async function perform({input, before, run_id}, state) {
      const { activity } = state;
      checkRunning();
      // 同时开放三种工具时，纯搜索任务无需连接 Chrome，也不应留下空白标签页。
      if (!browser?.isConnected()) {
        profile ??= await profileForConnection();
        checkRunning();
        initialSince = Date.now();
        browser = await connect({ ...profile, name, resume, closeTabs });
        checkRunning();
        context = browser.contexts()[0];
        tabs = trackTabs(context);
        journal = eventJournal(tabs);
        // 只有明确新建的一次性实验组可预选。恢复组即使只有 about:blank 也可能有网页草稿。
        if (!resume && !current) current = tabs.initial;
      }
      const { action, tab = current, ref } = input;
      // 查询过去的事件不切换操作页。导航超时后即使没有默认页也能用 since 查看。
      if (action === 'events' || (action === 'inspect' && input.event)) {
        const result = action === 'events' ? await journal.list(input, current) : await journal.inspectEvent(input);
        state.execution = 'completed';
        return result;
      }
      // 列表查询不占用页面。首次实际操作后不再隐式接管初始页，显式 new 始终新建。
      const since = initialSince;
      if (action !== 'tabs') initialSince = undefined;
      // 关闭其他页不改变焦点。切换或新建一旦失败（包括选项解析），后续按键不能送回旧页。
      if (action === 'new' || (action !== 'tabs' && action !== 'close' && tab !== current)) current = undefined;
      const opts = JSON.parse(input.options ?? '{}');
      if (action === 'screenshot' && 'path' in opts) throw new Error('截图由本地工具记录保存，请省略 path。');
      // time 是本工具独立的定时等待。若混进原生条件，Playwright 会忽略它并报告成功。
      if (action === 'wait' && opts.time !== undefined && (input.text !== undefined || ref || Object.keys(opts).length !== 1))
        throw new Error('time 单独指定等待毫秒数。等待文字、元素或页面加载时请用 timeout 指定上限。');
      const view = { mode: 'ai', ...JSON.parse(input.snapshot_options ?? '{}') };
      if (action === 'tabs') {
        state.execution = 'completed';
        // 使用者可将已打开的网页拖入这个组。这里只枚举扩展实际分配的标签页。
        const inventory = tabs.inventory(work);
        await Promise.all(inventory.map(async item => {
          item.title = await tabs.get(item.tab)?.title().catch(() => undefined);
        }));
        return { session: name, tabs: inventory };
      }
      // 另一项工作首次访问网址时新建页，已有工作中的草稿和滚动位置保持不变。
      let id = tab;
      if (action === 'new') {
        state.execution = 'unconfirmed';
        id = await tabs.create(opts, work);
      } else if (action === 'goto' && tab === undefined) {
        state.execution = 'unconfirmed';
        id = await tabs.takeBlank(since, work);
        if (!id) id = await tabs.create({}, work);
      }
      const page = tabs.get(id);
      if (!page) throw new Error('标签页已关闭或未选择，请从 tabs 选择目标或 new 新建页面');
      await journal.begin(page, id, run_id);
      const locator = ref ? await tabs.locator(page, ref) : undefined;
      const maskRefs = action === 'screenshot' && opts.mask;
      if (maskRefs) opts.mask = await screenshotMasks(tabs, page, maskRefs);
      if (!locator && ['click', 'hover', 'fill'].includes(action)) throw new Error('此操作需要当前页面的元素 ref');
      // 即使 snapshot=false 或调用失败，仍能把交互归到当时的标签页和页面。
      activity.tab = id;
      activity.url = page.url();
      if (opts?.trial && (action === 'click' || action === 'hover')) activity.trial = true;
      activity.title = await page.title().catch(() => undefined);
      const finish = await inspectTarget(page, locator, action, activity).catch(() => undefined);
      let result;
      try {
        checkRunning();
        // 限定区域的文本查找默认会把“区域没定位到”也算成零条。先确认查询范围，
        // 只报告这次定位的结果，不猜测元素消失的原因，也不改变其他动作的等待行为。
        if (action === 'find' && locator && await locator.count() === 0)
          throw new Error(`本次定位查找区域 ${ref} 匹配到 0 个元素，未执行区域内文字查找`);
        // 从进入 Playwright 到动作返回之间可能包括自动等待、实际输入和导航。
        // 仅凭中断异常无法确定点击是否已经发出。
        state.execution = 'unconfirmed';
        result = await operate(input, id, page, locator, opts, view, state, before);
        if (maskRefs) await screenshotMasks(tabs, page, maskRefs);
        rememberStructure(page, result, input, run_id);
        state.execution = 'completed';
        if (action !== 'close') current = id;
        if (result.url) result.title = await page.title().catch(() => undefined);
        return result;
      } catch (error) {
        // 只供本工作下一次无指定页面的 goto 使用。失败本身不触发重试或改变焦点。
        if (action === 'goto' && tab === undefined) tabs.rememberFailedGoto(id, work);
        // 导航超时只说明等待条件没满足。保留原错误和未确认状态，另附现场，
        // 不重发动作、不切换默认页。观察到的可能仍是旧文档，以实际 URL 为准。
        if (error.name === 'TimeoutError' && state.execution === 'unconfirmed' &&
            ['new', 'goto', 'back', 'forward', 'reload'].includes(action) &&
            !stopping && browser.isConnected() && !page.isClosed()) {
          const observed = state.observed_page = { tab: id, url: page.url() };
          try {
            observed.title = await page.title();
            if (input.observe_after || input.snapshot !== false) {
              await observe(tabs, page, observed, input.observe_after ?? {}, view, before);
              // 失败证据同样只在原件里存档，把档案提到回执统一处理的位置。
              if (observed.archive) {
                state.archive = observed.archive;
                delete observed.archive;
              }
            }
          } catch (observation) {
            observed.observation_error = observation.message;
          }
        }
        throw error;
      } finally {
        // 取证失败不改变工具调用结果。Playwright 的 trial 只检查能否操作。
        if (finish) await finish(result && !activity.trial).catch(() => {});
      }
    }

    async function operate(input, id, page, locator, opts, view, state, before) {
      const { action, url, text, key, snapshot = action !== 'screenshot' } = input;
      let response, image;
      switch (action) {
        case 'new':
          if (url) response = await page.goto(url);
          break;
        case 'goto':
          response = await page.goto(url, opts);
          break;
        case 'reload':
          response = await page.reload(opts);
          break;
        case 'back':
          response = await page.goBack(opts);
          break;
        case 'forward':
          response = await page.goForward(opts);
          break;
        case 'close':
          await page.close(opts);
          return { current: tabs.get(current) && current };
        case 'screenshot': {
          // 本地文件由工具记录管理，图片以二进制附件交给 Go，避免在工具文字中重复编码。
          image = (await (locator ?? page).screenshot(opts)).toString('base64');
          break;
        }
        case 'inspect':
          return { tab: id, url: page.url(), ref: input.ref,
            ...await inspect(locator ?? page.locator('html'), input) };
        case 'find': {
          let matches = (locator ?? page).getByText(text, opts);
          const count = await matches.count();
          // 定位与查找之间页面仍可能重绘，空结果只有在能确认范围时才交付。
          if (!count && locator && await locator.count() === 0)
            throw new Error(`查找后再次定位区域 ${input.ref} 匹配到 0 个元素，无法确认区域内的查找结果`);
          const found = [], contexts = [];
          for (let i = 0; i < count; i++) {
            // nth 在取快照时才定位。上一项的快照已覆盖父区域的原生编号，
            // 再读取同一区域的下一项前，重新解析原引用，不能退回全页查找。
            if (locator && i > 0) matches = (await tabs.locator(page, input.ref)).getByText(text, opts);
            const item = matches.nth(i);
            if (input.context) contexts.push(await inspect(item, { include: [], context: input.context }));
            found.push(await tabs.snapshot(page, item, view));
          }
          return { tab: id, url: page.url(), matches: found, contexts: input.context ? contexts : undefined };
        }
        case 'observe':
          Object.assign(view, opts);
          break;
        case 'click':
          await locator.click(opts);
          break;
        case 'hover':
          await locator.hover(opts);
          break;
        case 'fill':
          await locator.fill(text, opts);
          break;
        case 'press':
          await (locator ?? page.keyboard).press(key, opts);
          break;
        case 'wait': {
          // 文字和元素等待按实际条件结束。页面已经加载后，再等 load 会立刻返回。
          // 只有单独给出 time 才等待指定的毫秒数，它不能证明动态内容已经完成。
          const started = performance.now();
          const type = text !== undefined ? 'text' : locator ? 'element' : opts.time !== undefined ? 'duration' : 'load';
          try {
            if (type === 'text') {
              // 同名控件可以同时有隐藏版和可见版。等待显示只需有一项可见，
              // 等待隐藏则要到最后一项不可见。挂载和移除仍按文档中的全部匹配判断。
              let matches = (locator ?? page).getByText(text);
              if (!opts.state || opts.state === 'visible' || opts.state === 'hidden')
                matches = matches.filter({ visible: true });
              await matches.first().waitFor(opts);
            } else if (type === 'element') await locator.waitFor(opts);
            else if (type === 'duration') await page.waitForTimeout(opts.time);
            else await page.waitForLoadState(opts.state, opts);
          } finally {
            state.wait = { type, elapsed_ms: Math.round(performance.now() - started) };
          }
          break;
        }
        case 'scroll': {
          if (locator) await locator.hover(opts);
          const dy = input.dy ?? await defaultScrollDistance(page, locator);
          await page.mouse.wheel(input.dx ?? 0, dy);
          break;
        }
        default:
          throw new Error('未知操作 ' + action);
      }
      // 动作和观察分开报告。点击已返回而页面仍在变化时，观察失败不应让成员误以为需要再点一次。
      if (action !== 'observe') state.execution = 'completed';
      const result = { tab: id, url: page.url(), status: response?.status() };
      if (action === 'observe' || snapshot || input.observe_after) {
        try {
          await observe(tabs, page, result, action === 'observe' ? input : input.observe_after ?? {}, view, before);
        } catch (error) {
          if (action === 'observe') throw error;
          result.observation_error = error.message;
        }
      }
      if (image) result.screenshot = { data: image, mime: 'image/' + (opts.type ?? 'png') };
      return result;
    }

    for await (const line of createInterface({ input: process.stdin })) {
      current = undefined;
      work = undefined;
      const state = { activity: {}, execution: 'not_executed' };
      try {
        const request = JSON.parse(line);
        current = request.current;
        work = request.work;
        const result = await perform(request, state);
        reply({ result: { ...result, current: tabs.get(current) && current, ...changes(), ...state } });
      } catch (error) {
        const message = profile?.token ? error.message.replaceAll(profile.token, '[hidden]') : error.message;
        reply({ error: message, result: { ...state, current: tabs?.get(current) && current, ...changes() } });
      }
    }
  } finally {
    await (disconnect ?? browser?.close());
    await profile?.close();
  }
}
