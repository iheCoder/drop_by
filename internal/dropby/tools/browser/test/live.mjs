import assert from 'node:assert/strict';
import { mkdir, writeFile } from 'node:fs/promises';
import { randomUUID } from 'node:crypto';
import { connect } from '../session.mjs';
import { dailyProfile } from './profile.mjs';
import { focusMonitor } from './focus.mjs';

const profile = await dailyProfile();
const sample = focusMonitor();
const browser = await connect({ ...profile, name: 'Drop By · web ' + randomUUID() });
let page;
try {
  const pages = browser.contexts()[0].pages();
  assert.ok(pages.length === 1 && pages[0].url() === 'about:blank');
  page = pages[0];
  page.setDefaultTimeout(Number(process.env.DROPBY_PROBE_TIMEOUT_MS || 60000));
  sample('new blank tab');
  // 只验证账号入口是否出现。不保存首页、头像、账号信息、历史或推荐。
  await page.goto('https://www.youtube.com/', { waitUntil: 'commit' });
  const avatar = page.locator('ytd-masthead #avatar-btn');
  await avatar.or(page.locator('ytd-masthead a[href*="accounts.google.com"]')).first().waitFor();
  console.log('YouTube account button visible:', await avatar.isVisible());
  sample('YouTube');

  await page.goto('https://news.ycombinator.com/', { waitUntil: 'commit' });
  await page.locator('input[name=q]').fill('Playwright');
  await page.locator('input[name=q]').press('Enter');
  await page.waitForURL('https://hn.algolia.com/**');
  sample('search');
  const link = page.locator('a[href^="https://news.ycombinator.com/item?id="]').first();
  await link.waitFor({ state: 'visible' });
  const target = await link.getAttribute('href');
  await link.click();
  await page.waitForURL(target, { waitUntil: 'commit' });
  const thread = page.locator('tr.comtr');
  const first = thread.first();
  await first.waitFor();
  const content = first.locator('.commtext').first();
  const toggle = first.locator('a.togg');
  await content.waitFor();
  console.log('discussion', target, 'comments', await thread.count());
  // 在公开讨论中折叠并重新展开一条评论，还原原先的显示状态。
  await toggle.click();
  await content.waitFor({ state: 'hidden' });
  await toggle.click();
  await content.waitFor();
  const last = thread.last().locator('.commtext').first();
  await last.scrollIntoViewIfNeeded();
  const bottom = await last.ariaSnapshot();
  assert.ok(bottom.length > 0);
  const png = await page.screenshot({ scale: 'css' });
  assert.equal(png.toString('ascii', 1, 4), 'PNG');
  console.log('comment collapse/expand, scroll, snapshot, screenshot OK', {
    scrollY: await page.evaluate(() => window.scrollY),
    pngBytes: png.length,
    snapshotLength: bottom.length,
  });
  // 只留存公开帖子评论区的正文片段，不包含账号导航和其他标签页。
  const output = new URL('../../../../../test-results/browser-public/', import.meta.url);
  await mkdir(output, { recursive: true });
  const publicText = page.locator('tr.comtr .commtext:visible').first();
  if (page.url() === target) {
    await publicText.screenshot({ path: new URL('comment.png', output).pathname, scale: 'css' });
    await writeFile(new URL('comment.txt', output), await publicText.ariaSnapshot());
  }
  sample('comments');
} catch (error) {
  console.log(error.message.replaceAll(profile.token, '[hidden]').split('Call log')[0].slice(0, 280));
  process.exitCode = 1;
} finally {
  await page?.close().catch(() => {});
  await browser.close();
  sample('closed');
}
