import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { writeFile, mkdir } from 'node:fs/promises';
import { connect } from '../session.mjs';
import { dailyProfile, isolatedProfile } from './profile.mjs';
import { startFixture } from './fixture.mjs';
import { focusMonitor } from './focus.mjs';

const daily = process.argv.includes('--profile');
const sample = daily ? focusMonitor() : () => {};
const profile = await (daily ? dailyProfile() : isolatedProfile());
const site = await startFixture();
const run = randomUUID();
const clients = new Set();
const timeout = Number(process.env.DROPBY_PROBE_TIMEOUT_MS || 30000);
const output = new URL('../../../../../test-results/browser-' + (daily ? 'profile' : 'isolated') + '/', import.meta.url);

async function open(name, resume = false) {
  const browser = await connect({ ...profile, name: 'Drop By · ' + name + ' ' + run, resume, timeout });
  clients.add(browser);
  const context = browser.contexts()[0];
  const pages = context.pages();
  assert.equal(pages.length, 1);
  const page = pages[0];
  if (!resume) assert.ok(page.url() === 'about:blank');
  page.setDefaultTimeout(timeout);
  return { browser, context, page };
}

async function search({ page }, query) {
  await page.goto(site.home);
  if (!daily) assert.equal(await page.locator('output').innerText(), '已登录');
  await page.getByRole('textbox').fill(query);
  await page.getByRole('button', { name: '搜索' }).click();
  await page.getByText('查看结果 ' + query).click();
  const list = page.locator('#comments');
  await list.hover();
  await page.mouse.wheel(0, 400);
  await page.getByText('展开回复').click();
  await page.getByText('回复原文 ' + query).waitFor();
  const snapshot = await page.locator('main').ariaSnapshot();
  assert.ok(snapshot.includes('回复原文 ' + query));
  await writeFile(new URL(query + '.txt', output), snapshot);
  await page.screenshot({ path: new URL(query + '.png', output).pathname });
}

try {
  await mkdir(output, { recursive: true });
  if (!daily) await profile.control.goto(site.login);
  const a = await open('A');
  const b = await open('B');
  sample('connected');
  console.log('two fresh extension clients connected');
  await Promise.all([search(a, 'Alpha'), search(b, 'Bravo')]);
  assert.equal(a.context.pages().length, 1);
  assert.equal(b.context.pages().length, 1);
  console.log('concurrent search, nested scroll, replies, snapshot, screenshot OK');
  if (!daily) {
    assert.equal(profile.control.url(), site.login);
    console.log('shared test login, original page unchanged');
  }
  sample('parallel actions');

  const frame = await a.page.frameLocator('iframe').getByRole('button').elementHandle();
  assert.equal(new URL((await frame.ownerFrame()).url()).origin, site.other);
  const extra = await b.context.newPage({ background: true });
  const navigationRequests = [];
  extra.on('request', (request) => {
    if (request.isNavigationRequest()) navigationRequests.push(request.url());
  });
  await extra.goto(site.home);
  await extra.getByText('跨来源跳转').click();
  await extra.waitForURL(site.other + '/detail');
  assert.equal(a.context.pages().length, 1);
  assert.equal(b.context.pages().length, 2);
  console.log(
    'observed navigation events',
    navigationRequests.map((url) => new URL(url).hostname + new URL(url).pathname),
  );
  await extra.close();
  sample('new tab and redirect');
  console.log('frame origin, new tab ownership, redirect target OK');

  // 断开客户端保留页面。重新连接后必须找回动态加载的回复，仅重新打开原 URL 无法通过。
  const previous = a.page.url();
  await a.browser.close();
  clients.delete(a.browser);
  const restored = await open('A', true);
  assert.ok(restored.page.url() === previous, '原页面未恢复');
  assert.ok(await restored.page.getByText('回复原文 Alpha').isVisible(), '动态内容未恢复');
  assert.ok(await b.page.getByText('回复原文 Bravo').isVisible());
  sample('resume');
  console.log('reconnected to live DOM, peer still intact');
} catch (error) {
  console.error(error.stack.replaceAll(profile.token, '[hidden]').slice(0, 1200));
  process.exitCode = 1;
} finally {
  // 不按窗口或标题批量关页，只清理本轮新建的测试页。
  for (const browser of clients) {
    for (const page of browser.contexts()[0]?.pages() || []) {
      if (
        [site.home, site.other].some((origin) => page.url().startsWith(origin + '/')) ||
        page.url() === 'about:blank'
      )
        await page.close().catch(() => {});
    }
    await browser.close();
  }
  site.close();
  await profile.close();
  sample('cleanup');
}
