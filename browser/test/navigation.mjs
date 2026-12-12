// 仅在隔离配置中测试。以目标服务器是否收到请求为准，区分“看见了跳转”和“阻止了跳转”。
import assert from 'node:assert/strict';
import { isolatedProfile } from './profile.mjs';
import { startFixture } from './fixture.mjs';
import { connect } from '../session.mjs';

const profile = await isolatedProfile();
const site = await startFixture();
let browser;
try {
  browser = await connect({ ...profile, name: 'Drop By · navigation' });
  const context = browser.contexts()[0];

  const seen = [];
  const routed = [];
  context.on('request', (req) => {
    if (req.isNavigationRequest()) seen.push(req.url());
  });
  await context.route('**/*', (route) => {
    const url = new URL(route.request().url());
    if (route.request().isNavigationRequest()) routed.push(url.href);
    return url.origin === site.other ? route.abort() : route.continue();
  });
  for (const [kind, target, path] of [
    ['direct', site.other + '/direct', '/direct'],
    ['iframe', site.home, '/embed'],
    ['redirect', site.home + '/redirect', '/detail'],
  ]) {
    const page = await context.newPage({ background: true });
    await page.goto(target).catch((error) => {
      if (!error.message.includes('net::ERR_FAILED')) throw error;
    });
    const observed = seen.includes(site.other + path);
    const intercepted = routed.includes(site.other + path);
    const delivered = site.received.includes(path);
    console.log(kind, { observed, intercepted, delivered });
    assert.ok(observed);
    if (kind !== 'redirect') assert.ok(intercepted && !delivered);
    else assert.ok(intercepted || delivered);
  }

  // 对照组仅代理本地 302。确认拿到 Location 后能否在目标收到请求前停止，不对真实网站代理或重发。
  await context.unrouteAll({ behavior: 'wait' });
  const before = site.received.filter((p) => p === '/detail').length;
  let restricted = false;
  await context.route(site.home + '/redirect', async (route) => {
    const response = await route.fetch({ maxRedirects: 0 });
    const location = response.headers()['location'];
    restricted = response.status() === 302 && new URL(location, response.url()).origin === site.other;
    if (restricted) await route.abort();
    else await route.fulfill({ response });
    await response.dispose();
  });
  const page = await context.newPage({ background: true });
  await page.goto(site.home + '/redirect').catch((error) => {
    if (!error.message.includes('net::ERR_FAILED')) throw error;
  });
  console.log('local 302 with maxRedirects=0', {
    restricted,
    delivered: site.received.filter((p) => p === '/detail').length > before,
  });
  assert.ok(restricted);
  assert.equal(site.received.filter((p) => p === '/detail').length, before);
  await context.unrouteAll({ behavior: 'wait' });
} finally {
  await browser?.close();
  site.close();
  await profile.close();
}
