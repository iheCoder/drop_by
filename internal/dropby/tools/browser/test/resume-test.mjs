// 使用正式入口和真实扩展。临时 Profile 在父进程中存活，Worker 可以正常退出或崩溃。
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { setTimeout as delay } from 'node:timers/promises';
import { createInterface } from 'node:readline';
import { fileURLToPath } from 'node:url';
import { randomUUID } from 'node:crypto';
import assert from 'node:assert/strict';
import { isolatedProfile } from './profile.mjs';
import { startFixture } from './fixture.mjs';

const profile = await isolatedProfile();
const site = await startFixture();
const session = 'Drop By · ' + randomUUID();
const draft = randomUUID();
function open(name = session) {
  const proc = spawn(process.execPath, [fileURLToPath(new URL('../main.mjs', import.meta.url))], {
    stdio: ['pipe', 'pipe', 'inherit'],
    env: { ...process.env, DROPBY_BROWSER_TOKEN: profile.token, DROPBY_BROWSER_ENDPOINT: profile.endpoint, DROPBY_BROWSER_SESSION: name },
  });
  const ended = once(proc, 'exit');
  const lines = createInterface({ input: proc.stdout })[Symbol.asyncIterator]();
  return {
    async call(input, current, expectError = false, work = 'A') {
      proc.stdin.write(JSON.stringify({ input, current, work }) + '\n');
      const reply = JSON.parse((await lines.next()).value);
      if (expectError) {
        assert.ok(reply.error);
        assert.equal(reply.tabs, undefined);
        assert.equal(reply.result.tabs, undefined);
      }
      else assert.equal(reply.error, undefined);
      return reply.result;
    },
    async close(crash = false) {
      if (crash) proc.kill('SIGKILL');
      else proc.stdin.end();
      assert.deepEqual(await ended, crash ? [null, 'SIGKILL'] : [0, null]);
    },
  };
}

let worker;
try {
  // 正式的 resume 入口首次建组。首个导航只有一个页面，超时保留快照、页号和原错误。
  worker = open(session + '-fresh');
  const start = await worker.call({ action: 'goto', url: site.home + '/first' });
  const inventory = await worker.call({ action: 'tabs' }, start.current);
  assert.deepEqual(inventory.tabs.map(t => t.url), [site.home + '/first']);
  assert.equal(inventory.tabs[0].source, 'this_work');
  const slow = await worker.call({ action: 'goto', url: site.home + '/slow', options: '{"timeout":700}' }, start.current, true);
  assert.equal(slow.execution, 'unconfirmed');
  assert.equal(slow.observed_page.tab, start.tab);
  assert.equal(slow.observed_page.url, site.home + '/slow');
  assert.equal(slow.observed_page.title, '部分加载');
  assert.match(slow.observed_page.snapshot, /已经可读/);
  const retry = await worker.call({ action: 'observe', tab: slow.observed_page.tab });
  assert.match(retry.snapshot, /已经可读/);
  const quiet = await worker.call({ action: 'reload', snapshot: false, options: '{"timeout":700}' }, start.current, true);
  assert.equal(quiet.observed_page.snapshot, undefined);
  assert.equal(quiet.observed_page.title, '部分加载');
  await worker.close();
  console.log('fresh group uses one tab; navigation timeout preserves observable page');

  // 重放真实操作顺序。相对地址失败、查看标签、改正地址，不应留下额外的空白页。
  // 另一项工作先访问同一站点，也不能取得第一项工作的空白页。
  worker = open(session + '-retry');
  const invalid = { action: 'goto', url: '/api/artifacts/example/preview?version=7' };
  const failed = await worker.call(invalid, undefined, true);
  assert.equal(failed.current, undefined);
  const pendingTab = (await worker.call({ action: 'tabs' })).tabs[0];
  assert.equal(pendingTab.url, 'about:blank');
  assert.equal(pendingTab.tab, failed.activity.tab);
  const other = await worker.call({ action: 'goto', url: site.home + '/other' }, undefined, false, 'B');
  assert.notEqual(other.tab, pendingTab.tab);
  const corrected = await worker.call({ action: 'goto', url: site.home + '/preview' });
  assert.equal(corrected.tab, pendingTab.tab);
  assert.deepEqual((await worker.call({ action: 'tabs' })).tabs.map(t => t.url),
    [site.home + '/preview', site.home + '/other']);

  // 同一连接后续工作创建的页也能复用。显式 new 仍新建，用户后来写入的内容不能被覆盖。
  const failFor = work => worker.call(invalid, undefined, true, work);
  const another = await failFor('C');
  assert.equal((await failFor('C')).activity.tab, another.activity.tab);
  const revised = await worker.call({ action: 'goto', url: site.home + '/revised' }, undefined, false, 'C');
  assert.equal(revised.tab, another.activity.tab);
  const pagesBefore = new Set(profile.owner.pages());
  const changed = await failFor('D');
  const edited = profile.owner.pages().find(p => !pagesBefore.has(p) && p.url() === 'about:blank');
  await edited.setContent('<textarea>new draft</textarea>');
  const next = await worker.call({ action: 'goto', url: site.home + '/next' }, undefined, false, 'D');
  assert.notEqual(next.tab, changed.activity.tab);
  assert.equal(await edited.getByRole('textbox').inputValue(), 'new draft');
  const previous = await failFor('E');
  const explicit = await worker.call({ action: 'new', url: site.home + '/new' }, undefined, false, 'E');
  assert.notEqual(explicit.tab, previous.activity.tab);
  await worker.close();
  console.log('corrected goto reuses only its own untouched blank; new and drafts preserved');

  worker = open();
  // 真实扩展恢复一个空白地址的动态页面，另一项工作首次 goto 应另外建页。
  const initial = (await worker.call({ action: 'tabs' })).tabs[0];
  const blank = profile.owner.pages().find(page => page.url() === initial.url && page !== profile.control);
  assert.ok(blank);
  await blank.setContent('<textarea>keep this draft</textarea>');
  await worker.close();
  worker = open();
  const origin = await worker.call({ action: 'goto', url: site.home + '/first' });
  assert.equal(origin.tabs, undefined);
  assert.deepEqual(origin.changed_tabs.map(t => t.tab), [origin.tab]);
  assert.equal(await blank.getByRole('textbox').inputValue(), 'keep this draft');
  const ref = origin.snapshot.match(/textbox [^\n]*?\[ref=(\w+)\]/)[1];
  await worker.call({ action: 'fill', ref, text: draft }, origin.current);
  const peer = await worker.call({ action: 'goto', url: site.home + '/second' }, undefined, false, 'B');
  assert.equal(origin.changed_tabs[0].source, 'this_work');
  const owned = await worker.call({ action: 'tabs' }, peer.current, false, 'B');
  assert.deepEqual(owned.tabs.map(t => t.source), ['unknown', 'other_work', 'this_work']);
  assert.notEqual(peer.current, origin.current);
  assert.ok((await worker.call({ action: 'observe' }, origin.current)).snapshot.includes(draft));

  for (const crash of [false, true]) {
    await worker.close(crash);
    worker = open();
    const result = await worker.call({ action: 'tabs' });
    assert.equal(result.tabs.length, 3);
    assert.ok(result.tabs.every(t => t.source === 'unknown'));
    assert.equal(result.current, undefined);
    // 旧页面编号以及未选择页面时的按键都不能误中恢复后的标签页。
    await worker.call({ action: 'press', key: 'Enter', tab: origin.tab }, undefined, true);
    await worker.call({ action: 'press', key: 'Enter' }, undefined, true);
    const first = result.tabs.find(t => t.url === site.home + '/first');
    assert.ok((await worker.call({ action: 'observe', tab: first.tab })).snapshot.includes(draft));
    await worker.call({ action: 'fill', ref, text: 'wrong' }, first.tab, true);
    assert.ok((await worker.call({ action: 'observe' }, first.tab)).snapshot.includes(draft));
    console.log(crash ? 'SIGKILL' : 'disconnect', 'recovered three pages and original drafts, stale selection rejected');
  }
  // 由临时 Chrome 的持有者把已打开页面移入组，模拟用户拖动标签。只在这个实验
  // 里用扩展的 chrome.tabs.group 触发真实分组事件，正式 Worker 只接收扩展分配的页。
  const original = profile.control;
  await original.goto(site.home + '/user');
  await original.getByRole('textbox').fill('original ' + draft);
  const prior = await worker.call({ action: 'tabs' });
  assert.equal(prior.session, session);
  assert.ok(!prior.tabs.some(t => t.url === original.url()));
  const chosen = prior.tabs.find(t => t.url === site.home + '/second').tab;
  await worker.call({ action: 'observe', tab: chosen });
  const extension = profile.owner.serviceWorkers()[0];
  await extension.evaluate(async ({ session, url }) => {
    const tab = (await chrome.tabs.query({})).find(t => t.url === url);
    const group = (await chrome.tabGroups.query({})).find(g => g.title === session);
    await chrome.tabs.group({ groupId: group.id, tabIds: [tab.id] });
  }, { session, url: original.url() });

  let handed;
  for (let i = 0; i < 50 && !handed; i++) {
    const list = await worker.call({ action: 'tabs' }, chosen);
    assert.equal(list.current, chosen);
    handed = list.tabs.find(t => t.url === original.url());
    if (!handed) await delay(100);
  }
  assert.equal(handed?.source, 'unknown');
  const view = await worker.call({ action: 'observe', tab: handed.tab }, chosen);
  assert.ok(view.snapshot.includes('original ' + draft));
  const field = view.snapshot.match(/textbox [^\n]*?\[ref=(\w+)\]/)[1];
  await worker.call({ action: 'fill', ref: field, text: 'updated ' + draft }, handed.tab);
  // 没有默认页的独立工作依次打开新网页。普通回执大小无需随旧页面数量增加，
  // 显式查看时仍必须能找全，错误也不应捎带一份清单。
  const before = await worker.call({ action: 'observe', snapshot: false }, chosen);
  const opened = [];
  for (let i = 0; i < 12; i++) {
    const page = await worker.call({ action: 'goto', url: site.home + '/read/' + i, snapshot: false });
    assert.equal(page.tabs, undefined);
    assert.deepEqual(page.changed_tabs.map(t => t.tab), [page.tab]);
    opened.push(page.tab);
  }
  const after = await worker.call({ action: 'observe', snapshot: false }, chosen);
  assert.deepEqual(after, before);
  const failure = await worker.call({ action: 'click', ref: 'old' }, chosen, true);
  assert.equal(failure.current, chosen);
  const all = await worker.call({ action: 'tabs' }, chosen);
  assert.deepEqual(all.tabs.slice(-12).map(t => t.tab), opened);
  const closed = await worker.call({ action: 'close', tab: opened[0] }, chosen);
  assert.deepEqual(closed.closed_tabs, [opened[0]]);
  assert.equal(closed.current, chosen);
  console.log('12 new pages, unchanged observation, full list on demand', all.tabs.length);
  // 取消等待产生的连接断开不等于关页。即使底层给每一页派发了 close，
  // 失败回执也不能把它们列为已关闭，重连后可见同一组网页。
  const pending = worker.call({ action: 'wait', text: randomUUID(), options: '{"timeout":5000}' }, chosen, true);
  await delay(200);
  const [stopped] = await Promise.all([pending, worker.close()]);
  worker = undefined;
  assert.equal(stopped.execution, 'unconfirmed');
  assert.equal(stopped.closed_tabs, undefined);
  worker = open();
  const recovered = await worker.call({ action: 'tabs' });
  assert.equal(recovered.tabs.length, all.tabs.length - 1);
  await worker.close();
  worker = undefined;
  assert.equal(await original.getByRole('textbox').inputValue(), 'updated ' + draft);
  console.log('existing tab attached, draft continued, page survived client disconnect');
} finally {
  await worker?.close();
  site.close();
  await profile.close();
}
