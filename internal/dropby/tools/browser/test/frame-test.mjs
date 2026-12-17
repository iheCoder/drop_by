// 普通 Chromium 页即可复现 iframe 文档替换，不连接日常配置或外部网页。
import assert from 'node:assert/strict';
import { chromium } from 'playwright-core';
import { trackTabs } from '../tabs.mjs';
import { observe } from '../observation.mjs';

const browser = await chromium.launch({
  executablePath: process.env.DROPBY_TEST_CHROME || chromium.executablePath(),
});
try {
  const page = await browser.newPage();
  const tabs = trackTabs(page.context());
  const snapshot = () => tabs.snapshot(page, page, { mode: 'ai' });
  await page.setContent('<button>outside</button><iframe id="changed" srcdoc="<button>first</button>"></iframe>' +
    '<iframe srcdoc="<button onclick=&quot;this.textContent=456&quot;>sibling</button><button>nearby</button>"></iframe>');
  const first = await snapshot();
  const outside = first.match(/button "outside" \[ref=(\w+)\]/)[1];
  const oldRef = first.match(/button "first" \[ref=(\w+)\]/)[1];
  const sibling = first.match(/button "sibling" \[ref=(\w+)\]/)[1];
  const nearby = first.match(/button "nearby" \[ref=(\w+)\]/)[1];

  // Playwright 会在同一个 iframe 的下一份文档里重新分配相同的 f1e2。
  // 必须再次观察才会分配新引用，不能只检查刚导航后未生成快照时的超时。
  await page.locator('#changed').evaluate(el => {
    el.srcdoc = '<button onclick="this.textContent=123">second</button>';
  });
  const button = page.frameLocator('#changed').getByRole('button');
  await page.frameLocator('#changed').getByText('second').waitFor();
  const second = await snapshot();
  const newRef = second.match(/button "second" \[ref=(\w+)\]/)[1];
  await assert.rejects(tabs.locator(page, oldRef), /不属于当前页面/);
  assert.equal(await button.innerText(), 'second');
  const mainButton = await tabs.locator(page, outside);
  assert.equal(await mainButton.innerText(), 'outside');
  // 相邻的 iframe 仍是原来的文档。一个广告自动刷新不能让旁边的表单失效。
  // 即使又在该框架内局部读取另一项，同一文档的原有按钮也依然可操作。
  const local = await tabs.snapshot(page, await tabs.locator(page, nearby), { mode: 'ai' });
  assert.ok(local.includes('nearby') && !local.includes('sibling'));
  const sameFrame = await tabs.locator(page, sibling);
  await sameFrame.click({ timeout: 1500 });
  assert.equal(await page.frameLocator('iframe').last().getByRole('button').first().innerText(), '456');
  const replacement = await tabs.locator(page, newRef);
  await replacement.click();
  assert.equal(await button.innerText(), '123');

  // 网页正文、标签和链接本身可以写着 [ref=e2]。只改 Playwright 产生的编号，
  // 包括标题因冒号而由 YAML 整行加引号，以及显示额外属性的场景。
  await page.setContent('<a href="/[ref=e2]">read: "name" [ref=e2]</a><p>see [ref=f1e2]</p>');
  const text = await tabs.snapshot(page, page, { mode: 'ai', boxes: true });
  assert.ok(text.includes('read: \\"name\\" [ref=e2]'));
  assert.ok(text.includes('/url: /[ref=e2]'));
  assert.ok(text.includes('see [ref=f1e2]'));
  const link = text.match(/link .*" \[ref=(\w+)\]/)[1];
  const target = await tabs.locator(page, link);
  assert.equal(await target.innerText(), 'read: "name" [ref=e2]');

  // 两个同名项目只移除一个，另一个移到末尾。替换节点生成新编号，
  // 名称内恰好写着编号的变化则必须作为真实文本变化交付。
  await page.setContent('<button>甲</button><button>甲</button><button>乙</button><button>读 [ref=demo_e1]</button>');
  const tab = tabs.id(page);
  const before = { tab, snapshot: await snapshot() };
  await page.evaluate(() => {
    const [one, two, third, last] = document.querySelectorAll('button');
    one.remove();
    document.body.append(two);
    third.replaceWith(third.cloneNode(true));
    last.textContent = '读 [ref=demo_e2]';
  });
  const diff = await observe(tabs, page, { tab }, { compare_to: 'before' }, { mode: 'ai' }, before);
  const { appeared, absent, references, reordered } = diff.changes.snapshot;
  assert.equal(reordered, true);
  assert.equal(appeared.length, 1);
  assert.match(appeared[0].value, /demo_e2/);
  assert.equal(absent.length, 2);
  assert.ok(absent.some(item => item.value.includes('demo_e1')));
  assert.ok(references.some(item => item.value.includes('乙')));
  assert.equal(diff.archive.snapshot, await snapshot());
  console.log('iframe document changes, main-page controls and literal reference text OK');
} finally {
  await browser.close();
}
