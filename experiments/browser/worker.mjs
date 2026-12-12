// 每项实验工作独占一个进程，浏览器状态随工具往返保留。只有测试入口会启动它。
import { createInterface } from 'node:readline';
import { randomUUID } from 'node:crypto';
import { startVisualFixture } from './visual-fixture.mjs';
import { dailyProfile, isolatedProfile } from './profile.mjs';
import { startFixture } from './fixture.mjs';
import { connect } from './session.mjs';
import { inspectTarget } from './activity.mjs';

const daily = process.argv.includes('--profile');
let profile, browser, context, site;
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
  const tabs = new Map();
  let next = 0,
    current;
  function track(page) {
    const id = 'p' + ++next;
    tabs.set(id, page);
    current = id;
    page.once('close', () => {
      tabs.delete(id);
      if (current === id) current = [...tabs.keys()].at(-1);
    });
  }
  const inventory = () => Array.from(tabs, ([tab, page]) => ({ tab, url: page.url() }));

  async function perform(input, activity) {
    // 同时开放三种工具时，纯搜索任务无需连接 Chrome，也不应留下空白标签页。
    if (!context) {
      profile ??= await (daily ? dailyProfile() : isolatedProfile());
      browser = await connect({ ...profile, name: 'Drop By · ' + randomUUID(), closeTabs: true });
      context = browser.contexts()[0];
      context.pages().forEach(track);
      context.on('page', track);
    }
    const { action, tab = current, ref } = input;
    const opts = JSON.parse(input.options ?? '{}');
    const view = { mode: 'ai', ...JSON.parse(input.snapshot_options ?? '{}') };
    if (action === 'tabs') return { current, tabs: inventory() };
    if (action === 'new') await context.newPage({ background: true, ...opts });
    const id = action === 'new' ? current : tab;
    const page = tabs.get(id);
    if (!page) throw new Error('标签页不存在，可用 tabs 查看当前页面');
    current = id;
    const locator = ref ? page.getByRef(ref) : undefined;
    // 即使 snapshot=false 或调用失败，仍能把交互归到当时的标签页和页面。
    activity.tab = id;
    activity.url = page.url();
    if (opts?.trial && (action === 'click' || action === 'hover')) activity.trial = true;
    activity.title = await page.title().catch(() => undefined);
    const finish = await inspectTarget(page, locator, action, activity).catch(() => undefined);
    let result;
    try {
      result = await operate(input, id, page, locator, opts, view);
      if (result.url) result.title = await page.title().catch(() => undefined);
      return result;
    } finally {
      // 取证失败不改变工具调用结果。Playwright 的 trial 只检查能否操作。
      if (finish) await finish(result && !activity.trial).catch(() => {});
    }
  }

  async function operate(input, id, page, locator, opts, view) {
    const { action, url, text, key, snapshot = action !== 'screenshot' } = input;
    const target = () => {
      if (!locator) throw new Error('此操作需要当前页面的元素 ref');
      return locator;
    };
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
        return { current, tabs: inventory() };
      case 'screenshot': {
        // 本地文件由实验库管理，图片以二进制附件交给 Go，避免在工具文字中重复编码。
        if ('path' in opts) throw new Error('截图由实验库保存，path 是本地文件选项，请省略。');
        if (opts.mask) opts.mask = opts.mask.map((id) => page.getByRef(id));
        image = (await (locator ?? page).screenshot(opts)).toString('base64');
        break;
      }
      case 'find': {
        const matches = page.getByText(text, opts);
        const found = [];
        for (const item of await matches.all()) found.push(await item.ariaSnapshot(view));
        return { tab: id, tabs: inventory(), url: page.url(), matches: found };
      }
      case 'observe':
        Object.assign(view, opts);
        break;
      case 'click':
        await target().click(opts);
        break;
      case 'hover':
        await target().hover(opts);
        break;
      case 'fill':
        await target().fill(text, opts);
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
    const result = { tab: id, tabs: inventory(), url: page.url(), status: response?.status() };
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
    const activity = {};
    try {
      const result = await perform(JSON.parse(line), activity);
      reply({ result: { ...result, activity } });
    } catch (error) {
      const message = profile?.token ? error.message.replaceAll(profile.token, '[hidden]') : error.message;
      reply({ error: message, tabs: inventory(), result: { activity } });
    }
  }
} finally {
  await browser?.close();
  site?.close();
  await profile?.close();
}
