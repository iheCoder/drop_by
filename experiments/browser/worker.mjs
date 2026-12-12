// 每项实验工作独占一个进程，浏览器状态随工具往返保留。只有测试入口会启动它。
import { createInterface } from 'node:readline';
import { randomUUID } from 'node:crypto';
import { startVisualFixture } from './visual-fixture.mjs';
import { dailyProfile, isolatedProfile } from './profile.mjs';
import { startFixture } from './fixture.mjs';
import { connect } from './session.mjs';
import { trackTabs } from './tabs.mjs';
import { inspectTarget } from './activity.mjs';

const daily = process.argv.includes('--profile');
let profile, browser, context, site;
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
  if (process.argv.includes('--visual')) {
    site = await startVisualFixture();
    reply({ url: site.url, cards: site.cards });
  } else if (process.argv.includes('--fixture')) {
    const answer = '回信编号 ' + randomUUID();
    site = await startFixture({ reply: answer });
    reply({ url: site.home, answer });
  }
  let tabs, current;
  const inventory = () => tabs?.inventory() ?? [];

  async function perform(input, state) {
    const { activity } = state;
    checkRunning();
    // 同时开放三种工具时，纯搜索任务无需连接 Chrome，也不应留下空白标签页。
    if (!context) {
      profile ??= await (daily ? dailyProfile() : isolatedProfile());
      checkRunning();
      browser = await connect({ ...profile, name: 'Drop By · ' + randomUUID(), closeTabs: true });
      checkRunning();
      context = browser.contexts()[0];
      tabs = trackTabs(context);
      current = tabs.initial;
    }
    const { action, tab = current, ref } = input;
    // 关闭其他页不改变焦点。切换或新建一旦失败（包括选项解析），后续按键不能送回旧页。
    if (action === 'new' || (action !== 'tabs' && action !== 'close' && tab !== current)) current = undefined;
    const opts = JSON.parse(input.options ?? '{}');
    if (action === 'screenshot' && 'path' in opts) throw new Error('截图由本地工具记录保存，请省略 path。');
    const view = { mode: 'ai', ...JSON.parse(input.snapshot_options ?? '{}') };
    if (action === 'tabs') {
      state.execution = 'completed';
      return { current: tabs.get(current) && current };
    }
    if (action === 'new') state.execution = 'unconfirmed';
    const id = action === 'new' ? await tabs.create(opts) : tab;
    const page = tabs.get(id);
    if (!page) throw new Error('标签页已关闭或未选择，请从 tabs 选择目标或 new 新建页面');
    const locator = ref ? page.getByRef(ref) : undefined;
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
      // 从进入 Playwright 到动作返回之间可能包括自动等待、实际输入和导航。
      // 仅凭中断异常无法确定点击是否已经发出。
      state.execution = 'unconfirmed';
      result = await operate(input, id, page, locator, opts, view, state);
      state.execution = 'completed';
      if (action !== 'close') current = id;
      if (result.url) result.title = await page.title().catch(() => undefined);
      return result;
    } finally {
      // 取证失败不改变工具调用结果。Playwright 的 trial 只检查能否操作。
      if (finish) await finish(result && !activity.trial).catch(() => {});
    }
  }

  async function operate(input, id, page, locator, opts, view, state) {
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
        // 本地文件由实验库管理，图片以二进制附件交给 Go，避免在工具文字中重复编码。
        if (opts.mask) opts.mask = opts.mask.map((id) => page.getByRef(id));
        image = (await (locator ?? page).screenshot(opts)).toString('base64');
        break;
      }
      case 'find': {
        const matches = page.getByText(text, opts);
        const found = [];
        for (const item of await matches.all()) found.push(await item.ariaSnapshot(view));
        return { tab: id, url: page.url(), matches: found };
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
      case 'wait':
        if (text !== undefined) await (locator ?? page).getByText(text).first().waitFor(opts);
        else if (locator) await locator.waitFor(opts);
        else await page.waitForLoadState(opts.state, opts);
        break;
      case 'scroll': {
        if (locator) await locator.hover(opts);
        const height = input.dy ?? (await page.evaluate(() => window.innerHeight));
        await page.mouse.wheel(input.dx ?? 0, height);
        break;
      }
      default:
        throw new Error('未知操作 ' + action);
    }
    // 动作和观察分开报告。点击已返回而页面仍在变化时，观察失败不应让成员误以为需要再点一次。
    if (action !== 'observe') state.execution = 'completed';
    const result = { tab: id, url: page.url(), status: response?.status() };
    if (action === 'observe' || snapshot) {
      try {
        result.snapshot = await (action === 'observe' && locator ? locator : page).ariaSnapshot(view);
      } catch (error) {
        if (action === 'observe') throw error;
        result.observation_error = error.message;
      }
    }
    if (image) result.screenshot = { data: image, mime: 'image/' + (opts.type ?? 'png') };
    return result;
  }

  for await (const line of createInterface({ input: process.stdin })) {
    const state = { activity: {}, execution: 'not_executed' };
    try {
      const result = await perform(JSON.parse(line), state);
      reply({ result: { ...result, tabs: inventory(), ...state } });
    } catch (error) {
      const message = profile?.token ? error.message.replaceAll(profile.token, '[hidden]') : error.message;
      reply({ error: message, tabs: inventory(), result: state });
    }
  }
} finally {
  await (disconnect ?? browser?.close());
  site?.close();
  await profile?.close();
}
