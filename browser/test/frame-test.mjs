// 普通 Chromium 页即可复现 iframe 文档替换，不连接日常配置或外部网页。
import assert from 'node:assert/strict';
import { chromium } from 'playwright-core';
import { trackTabs } from '../tabs.mjs';

const browser = await chromium.launch({
  executablePath: process.env.DROPBY_TEST_CHROME || chromium.executablePath(),
});
try {
  const page = await browser.newPage();
  const tabs = trackTabs(page.context());
  const snapshot = () => tabs.snapshot(page, page, { mode: 'ai' });
  await page.setContent('<button>outside</button><iframe id="changed" srcdoc="<button>first</button>"></iframe>' +
    '<iframe srcdoc="<button onclick=&quot;this.textContent=456&quot;>sibling</button>"></iframe>');
  const first = await snapshot();
  const outside = first.match(/button "outside" \[ref=(\w+)\]/)[1];
  const oldRef = first.match(/button "first" \[ref=(\w+)\]/)[1];
  const sibling = first.match(/button "sibling" \[ref=(\w+)\]/)[1];

  // Playwright 会在同一个 iframe 的下一份文档里重新分配相同的 f1e2。
  // 必须再次观察才会分配新引用，不能只检查刚导航后未生成快照时的超时。
  await page.locator('#changed').evaluate(el => {
    el.srcdoc = '<button onclick="this.textContent=123">second</button>';
  });
  const button = page.frameLocator('#changed').getByRole('button');
  await page.frameLocator('#changed').getByText('second').waitFor();
  const second = await snapshot();
  const newRef = second.match(/button "second" \[ref=(\w+)\]/)[1];
  await assert.rejects(async () => tabs.locator(page, oldRef).click({ timeout: 1500 }), /不属于当前页面/);
  assert.equal(await button.innerText(), 'second');
  assert.equal(await tabs.locator(page, outside).innerText(), 'outside');
  // 相邻的 iframe 仍是原来的文档。一个广告自动刷新不能让旁边的表单失效。
  await tabs.locator(page, sibling).click();
  assert.equal(await page.frameLocator('iframe').last().getByRole('button').innerText(), '456');
  await tabs.locator(page, newRef).click();
  assert.equal(await button.innerText(), '123');

  // 网页正文、标签和链接本身可以写着 [ref=e2]。只改 Playwright 产生的编号，
  // 包括标题因冒号而由 YAML 整行加引号，以及显示额外属性的场景。
  await page.setContent('<a href="/[ref=e2]">read: "name" [ref=e2]</a><p>see [ref=f1e2]</p>');
  const text = await tabs.snapshot(page, page, { mode: 'ai', boxes: true });
  assert.ok(text.includes('read: \\"name\\" [ref=e2]'));
  assert.ok(text.includes('/url: /[ref=e2]'));
  assert.ok(text.includes('see [ref=f1e2]'));
  const link = text.match(/link .*" \[ref=(\w+)\]/)[1];
  assert.equal(await tabs.locator(page, link).innerText(), 'read: "name" [ref=e2]');
  console.log('iframe document changes, main-page controls and literal reference text OK');
} finally {
  await browser.close();
}
